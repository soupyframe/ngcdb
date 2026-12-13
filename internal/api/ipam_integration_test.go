// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

type client struct {
	t   *testing.T
	url string
}

func (c client) do(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(c.t, err)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.url+path, rd)
	require.NoError(c.t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(c.t, err)
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	require.NoError(c.t, err)
	return resp.StatusCode, out
}

// ok sends a request that must answer want and decodes the body into out.
func (c client) ok(want int, method, path string, body, out any) {
	c.t.Helper()
	code, b := c.do(method, path, body)
	require.Equal(c.t, want, code, "%s %s: %s", method, path, b)
	if out != nil {
		require.NoError(c.t, json.Unmarshal(b, out))
	}
}

func TestIPAM(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "host", AttributeSchema: json.RawMessage(`{"type":"object","properties":{
		"ip_addresses": {"type": "array", "items": {"type": "string", "anyOf": [{"format": "ipv4"}, {"format": "ipv6"}]}},
		"mgmt_ip": {"type": "string", "format": "ipv4"}}}`)}, false)
	require.NoError(t, err)
	app01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "app01", Owner: "team-web"})
	require.NoError(t, err)
	proxmox := store.Actor{Name: "token:proxmox", Source: "proxmox"}
	_, err = st.SetAttributes(ctx, proxmox, app01.ID, schema.Observed, map[string]json.RawMessage{"ip_addresses": json.RawMessage(`["192.0.2.11","2001:db8::11"]`)})
	require.NoError(t, err)
	db01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "db01", Intended: map[string]json.RawMessage{"mgmt_ip": json.RawMessage(`"192.0.2.12"`)}})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	// VLANs.
	var vlan store.VLAN
	c.ok(http.StatusCreated, "POST", "/api/vlans", map[string]any{"vid": 100, "name": "servers", "site": "dc1"}, &vlan)
	code, _ := c.do("POST", "/api/vlans", map[string]any{"vid": 100, "name": "again", "site": "dc1"})
	assert.Equal(t, http.StatusConflict, code, "(site, vid) is unique")
	code, _ = c.do("POST", "/api/vlans", map[string]any{"vid": 5000, "name": "x"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("POST", "/api/vlans", map[string]any{"vid": 101, "name": "x", "colour": "red"})
	assert.Equal(t, http.StatusBadRequest, code, "unknown fields are rejected")

	// Prefixes nest; only canonical prefixes are stored.
	var p24, p26 store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "192.0.2.0/24", "vlan_id": vlan.ID, "site": "dc1", "source": "ipam-import"}, &p24)
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "192.0.2.0/26", "description": "web"}, &p26)
	code, body := c.do("POST", "/api/prefixes", map[string]any{"prefix": "192.0.2.5/24"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(body), "did you mean 192.0.2.0/24")
	code, _ = c.do("POST", "/api/prefixes", map[string]any{"prefix": "192.0.2.0/24"})
	assert.Equal(t, http.StatusConflict, code)
	code, _ = c.do("POST", "/api/prefixes", map[string]any{"prefix": "198.51.100.0/24", "vlan_id": "00000000-0000-4000-8000-000000000000"})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "unknown VLAN")
	var list []store.Prefix
	c.ok(http.StatusOK, "GET", "/api/prefixes?within=192.0.2.0/24", nil, &list)
	assert.Equal(t, []string{"192.0.2.0/24", "192.0.2.0/26"}, []string{list[0].Prefix, list[1].Prefix})
	c.ok(http.StatusOK, "GET", "/api/prefixes?contains=192.0.2.100", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, "192.0.2.0/24", list[0].Prefix)

	// Address records.
	var rec, reserved, v6 store.IPAddress
	c.ok(http.StatusCreated, "POST", "/api/ip-addresses", map[string]any{"address": "192.0.2.11", "ci_id": app01.ID, "dns_name": "app01.example.local"}, &rec)
	c.ok(http.StatusCreated, "POST", "/api/ip-addresses", map[string]any{"address": "192.0.2.50", "status": "reserved", "description": "gateway VIP"}, &reserved)
	c.ok(http.StatusCreated, "POST", "/api/ip-addresses", map[string]any{"address": "2001:DB8::1"}, &v6)
	assert.Equal(t, "2001:db8::1", v6.Address, "stored canonical")
	code, _ = c.do("POST", "/api/ip-addresses", map[string]any{"address": "192.0.2.11"})
	assert.Equal(t, http.StatusConflict, code)
	code, _ = c.do("POST", "/api/ip-addresses", map[string]any{"address": "192.0.2.0/24"})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "a prefix is not an address")
	code, _ = c.do("POST", "/api/ip-addresses", map[string]any{"address": "192.0.2.60", "status": "taken"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Resolve: prefixes most specific first, the VLAN, the record and the
	// CIs (from the record and from an observed attribute).
	var res store.Resolution
	c.ok(http.StatusOK, "GET", "/api/resolve?ip=192.0.2.11", nil, &res)
	require.Len(t, res.Prefixes, 2)
	assert.Equal(t, "192.0.2.0/26", res.Prefixes[0].Prefix)
	require.NotNil(t, res.VLAN)
	assert.Equal(t, 100, res.VLAN.VID)
	require.NotNil(t, res.Address)
	assert.Equal(t, "app01.example.local", res.Address.DNSName)
	require.Len(t, res.CIs, 1)
	assert.Equal(t, "app01", res.CIs[0].Name)
	assert.Equal(t, "team-web", res.CIs[0].Owner)
	assert.Equal(t, []store.IPVia{{From: "ip_address"}, {From: "attribute", Key: "ip_addresses", Kind: "observed", Source: "proxmox"}}, res.CIs[0].Via)

	c.ok(http.StatusOK, "GET", "/api/resolve?ip=2001:db8:0:0::11", nil, &res)
	require.Len(t, res.CIs, 1, "IPv6 compares as addresses, not strings")
	assert.Equal(t, "2001:db8::11", res.IP)
	var unknown store.Resolution
	c.ok(http.StatusOK, "GET", "/api/resolve?ip=203.0.113.9", nil, &unknown)
	assert.Empty(t, unknown.Prefixes)
	assert.Nil(t, unknown.Address)
	assert.Nil(t, unknown.VLAN)
	assert.NotNil(t, unknown.CIs, "an empty list, not null")
	assert.Empty(t, unknown.CIs)
	code, _ = c.do("GET", "/api/resolve?ip=app01", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Usage of the /24: records and CI attributes, in address order.
	var usage store.PrefixUsage
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/usage", nil, &usage)
	assert.Equal(t, "256", usage.Size.String())
	assert.Equal(t, 3, usage.Used)
	require.Len(t, usage.Addresses, 3)
	assert.Equal(t, "192.0.2.11", usage.Addresses[0].Address)
	assert.Equal(t, "192.0.2.12", usage.Addresses[1].Address)
	assert.Equal(t, "db01", usage.Addresses[1].CIs[0].Name, "an intended attribute counts too")
	assert.Nil(t, usage.Addresses[1].Record)
	assert.Equal(t, "reserved", usage.Addresses[2].Record.Status)
	assert.Empty(t, usage.Addresses[2].CIs)

	// Retired CIs are left out.
	retired := store.StatusRetired
	_, err = st.UpdateCI(ctx, admin, db01.ID, store.CIPatch{Status: &retired})
	require.NoError(t, err)
	c.ok(http.StatusOK, "GET", "/api/resolve?ip=192.0.2.12", nil, &res)
	assert.Empty(t, res.CIs)

	// Patch and history; the CI's own history shows its address record.
	var patched store.IPAddress
	c.ok(http.StatusOK, "PATCH", "/api/ip-addresses/"+rec.ID, map[string]any{"ci_id": "", "source": "ui"}, &patched)
	assert.Nil(t, patched.CIID)
	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/ip-addresses/"+rec.ID+"/history", nil, &hist)
	require.Len(t, hist, 2)
	assert.Equal(t, "update", hist[0].Op)
	assert.Equal(t, "ui", hist[0].Source)
	require.Len(t, hist[0].Diff, 1)
	assert.Equal(t, "ci_id", hist[0].Diff[0].Field)
	ciHist, err := st.History(ctx, app01.ID, 100)
	require.NoError(t, err)
	assert.Equal(t, store.EntityIPAddress, ciHist[0].Entity)
	c.ok(http.StatusOK, "PATCH", "/api/ip-addresses/"+rec.ID, map[string]any{"dns_name": "app01.example.local"}, &patched)
	c.ok(http.StatusOK, "GET", "/api/ip-addresses/"+rec.ID+"/history", nil, &hist)
	assert.Len(t, hist, 2, "a no-op patch logs nothing")

	// A VLAN in use can't be deleted; deletes leave the last state in change_log.
	code, _ = c.do("DELETE", "/api/vlans/"+vlan.ID, nil)
	assert.Equal(t, http.StatusConflict, code)
	c.ok(http.StatusOK, "PATCH", "/api/prefixes/"+p24.ID, map[string]any{"vlan_id": ""}, nil)
	c.ok(http.StatusNoContent, "DELETE", "/api/vlans/"+vlan.ID, nil, nil)
	c.ok(http.StatusNotFound, "GET", "/api/vlans/"+vlan.ID, nil, nil)
	c.ok(http.StatusOK, "GET", "/api/vlans/"+vlan.ID+"/history", nil, &hist)
	assert.Equal(t, "delete", hist[0].Op)
	c.ok(http.StatusNoContent, "DELETE", "/api/prefixes/"+p26.ID, nil, nil)
	c.ok(http.StatusOK, "GET", "/api/prefixes", nil, &list)
	assert.Len(t, list, 1)
}

func TestIPAMFreeAndAllocate(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "host", AttributeSchema: json.RawMessage(`{"type":"object","properties":{
		"mgmt_ip": {"type": "string", "format": "ipv4"}}}`)}, false)
	require.NoError(t, err)
	app01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "app01", Intended: map[string]json.RawMessage{"mgmt_ip": json.RawMessage(`"198.51.100.2"`)}})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	var p24, p30 store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.51.100.0/24"}, &p24)
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.51.100.4/30", "description": "point to point"}, &p30)
	c.ok(http.StatusCreated, "POST", "/api/ip-addresses", map[string]any{"address": "198.51.100.1", "status": "reserved", "description": "gateway"}, nil)

	// .1 has a record, .2 is a CI's attribute, .4-.7 are a child prefix.
	var free store.FreeAddresses
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/free?limit=3", nil, &free)
	assert.Equal(t, p24.ID, free.Prefix.ID)
	assert.Equal(t, []string{"198.51.100.3", "198.51.100.8", "198.51.100.9"}, free.Addresses)
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/free", nil, &free)
	assert.Equal(t, []string{"198.51.100.3"}, free.Addresses, "limit defaults to 1")
	code, _ := c.do("GET", "/api/prefixes/"+p24.ID+"/free?limit=0", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/prefixes/"+p24.ID+"/free?limit=100000", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/prefixes/00000000-0000-4000-8000-000000000000/free", nil)
	assert.Equal(t, http.StatusNotFound, code)

	// Allocating creates the record on the first free address.
	var rec store.IPAddress
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p24.ID+"/allocate", map[string]any{"ci_id": app01.ID, "dns_name": "app01.example.local", "source": "ui"}, &rec)
	assert.Equal(t, "198.51.100.3", rec.Address)
	assert.Equal(t, "active", rec.Status)
	require.NotNil(t, rec.CIID)
	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/ip-addresses/"+rec.ID+"/history", nil, &hist)
	require.Len(t, hist, 1)
	assert.Equal(t, "ui", hist[0].Source)

	// A free address picked on the map is allocated as asked; one in use,
	// in a child prefix, the broadcast address or outside is not.
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p24.ID+"/allocate", map[string]any{"address": "198.51.100.200"}, &rec)
	assert.Equal(t, "198.51.100.200", rec.Address)
	for addr, want := range map[string]int{
		"198.51.100.200": http.StatusConflict,
		"198.51.100.2":   http.StatusConflict,
		"198.51.100.5":   http.StatusConflict,
		"198.51.100.255": http.StatusConflict,
		"192.0.2.10":     http.StatusUnprocessableEntity,
		"not-an-ip":      http.StatusUnprocessableEntity,
	} {
		code, body := c.do("POST", "/api/prefixes/"+p24.ID+"/allocate", map[string]any{"address": addr})
		assert.Equal(t, want, code, "%s: %s", addr, body)
	}

	// Parallel allocations get distinct addresses.
	const n = 8
	got := make(chan string, n)
	for range n {
		go func() {
			var r store.IPAddress
			code, b := c.do("POST", "/api/prefixes/"+p24.ID+"/allocate", map[string]any{})
			if code == http.StatusCreated && json.Unmarshal(b, &r) == nil {
				got <- r.Address
			} else {
				got <- "error: " + string(b)
			}
		}()
	}
	seen := map[string]bool{}
	for range n {
		a := <-got
		assert.NotContains(t, a, "error")
		assert.False(t, seen[a], "address %s handed out twice", a)
		seen[a] = true
	}

	// The /30 fills up: two usable addresses, then a conflict.
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p30.ID+"/allocate", map[string]any{}, &rec)
	assert.Equal(t, "198.51.100.5", rec.Address)
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p30.ID+"/allocate", map[string]any{}, &rec)
	assert.Equal(t, "198.51.100.6", rec.Address)
	code, body := c.do("POST", "/api/prefixes/"+p30.ID+"/allocate", map[string]any{})
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, string(body), "no free address")
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p30.ID+"/free", nil, &free)
	assert.NotNil(t, free.Addresses)
	assert.Empty(t, free.Addresses)

	// Only active prefixes hand out addresses.
	c.ok(http.StatusOK, "PATCH", "/api/prefixes/"+p24.ID, map[string]any{"status": "reserved"}, nil)
	code, body = c.do("POST", "/api/prefixes/"+p24.ID+"/allocate", map[string]any{})
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, string(body), "reserved")
}

func TestIPAMMap(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "host", AttributeSchema: json.RawMessage(`{"type":"object","properties":{
		"mgmt_ip": {"type": "string", "format": "ipv4"}}}`)}, false)
	require.NoError(t, err)
	app01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "app01", Intended: map[string]json.RawMessage{"mgmt_ip": json.RawMessage(`"198.18.0.2"`)}})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	var p24, p23, child store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.18.0.0/24", "gateway": "198.18.0.1"}, &p24)
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.18.0.64/28"}, &child)
	c.ok(http.StatusCreated, "POST", "/api/ip-addresses", map[string]any{"address": "198.18.0.3", "status": "reserved"}, nil)
	var rng store.IPRange
	c.ok(http.StatusCreated, "POST", "/api/ip-ranges", map[string]any{"start_address": "198.18.0.100", "end_address": "198.18.0.109", "status": "dhcp"}, &rng)

	var m store.PrefixMap
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/map", nil, &m)
	assert.Equal(t, "198.18.0.0/24", m.Block)
	assert.Nil(t, m.Prev)
	assert.Nil(t, m.Next)
	assert.Empty(t, m.Blocks, "one block: no overview")
	require.Len(t, m.Cells, 256)
	use := func(i int) string { return m.Cells[i].Use }
	assert.Equal(t, store.UseNetwork, use(0))
	assert.Equal(t, store.UseGateway, use(1))
	assert.Equal(t, store.UseCI, use(2))
	require.Len(t, m.Cells[2].CIs, 1)
	assert.Equal(t, app01.ID, m.Cells[2].CIs[0].ID)
	assert.Equal(t, store.UseRecord, use(3))
	assert.Equal(t, "reserved", m.Cells[3].Record.Status)
	assert.Equal(t, store.UseFree, use(4))
	assert.Equal(t, store.UseChild, use(64))
	assert.Equal(t, child.ID, m.Cells[64].ChildID)
	assert.Equal(t, store.UseFree, use(80))
	assert.Equal(t, store.UseRange, use(100))
	assert.Equal(t, rng.ID, m.Cells[100].RangeID)
	assert.Equal(t, store.UseBroadcast, use(255))
	require.Len(t, m.Children, 1)
	require.Len(t, m.Ranges, 1)

	// Every cell the map calls free is one allocate hands out, and back.
	var free store.FreeAddresses
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/free?limit=1000", nil, &free)
	var mapFree []string
	for _, cell := range m.Cells {
		if cell.Use == store.UseFree {
			mapFree = append(mapFree, cell.Address)
		}
	}
	assert.Equal(t, free.Addresses, mapFree)

	// A larger prefix is shown a /24 at a time, with an overview.
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.18.0.0/23"}, &p23)
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p23.ID+"/map?block=198.18.1.7", nil, &m)
	assert.Equal(t, "198.18.1.0/24", m.Block)
	require.NotNil(t, m.Prev)
	assert.Equal(t, "198.18.0.0/24", *m.Prev)
	assert.Nil(t, m.Next)
	require.Len(t, m.Blocks, 2)
	assert.Equal(t, 100.0, m.Blocks[0].UsedPercent, "the /24 child fills its block")
	assert.Equal(t, 0.0, m.Blocks[1].UsedPercent)
	assert.Equal(t, store.UseFree, m.Cells[0].Use, "inside a /23 a .0 is usable")
	assert.Equal(t, store.UseBroadcast, m.Cells[255].Use)
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p23.ID+"/map", nil, &m)
	assert.Equal(t, store.UseChild, m.Cells[0].Use, "a child's addresses are its own, the parent's network address too")
	assert.Equal(t, store.UseChild, m.Cells[1].Use)
	assert.Equal(t, p24.ID, m.Cells[1].ChildID, "the direct child, not the /28 inside it")
	require.Len(t, m.Children, 1)

	code, _ := c.do("GET", "/api/prefixes/"+p24.ID+"/map?block=192.0.2.1", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/prefixes/"+p24.ID+"/map?block=nope", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
}
