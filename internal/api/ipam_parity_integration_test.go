// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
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

// TestIPAMParity covers what iTop's IP functions need: subnet fields,
// ranges inside a prefix, usage as a percentage and free child subnets.
func TestIPAMParity(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "host", AttributeSchema: json.RawMessage(`{"type":"object","properties":{
		"mgmt_ip": {"type": "string", "format": "ipv4"}}}`)}, false)
	require.NoError(t, err)
	_, err = st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "app01", Intended: map[string]json.RawMessage{"mgmt_ip": json.RawMessage(`"198.51.100.3"`)}})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	// Subnet fields; the gateway must be a usable address of the prefix.
	var p24 store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{
		"prefix": "198.51.100.0/24", "name": "servers", "owner": "team-infra", "gateway": "198.51.100.1", "site": "dc1",
	}, &p24)
	assert.Equal(t, "servers", p24.Name)
	assert.Equal(t, "team-infra", p24.Owner)
	require.NotNil(t, p24.Gateway)
	assert.Equal(t, "198.51.100.1", *p24.Gateway)
	for _, gw := range []string{"203.0.113.1", "198.51.100.0", "198.51.100.255", "nope"} {
		code, body := c.do("PATCH", "/api/prefixes/"+p24.ID, map[string]any{"gateway": gw})
		assert.Equal(t, http.StatusUnprocessableEntity, code, "%s: %s", gw, body)
	}
	code, body := c.do("PATCH", "/api/prefixes/"+p24.ID, map[string]any{"prefix": "203.0.113.0/24"})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "moving the prefix away from its gateway: %s", body)

	// Ranges: never overlapping, same family, start <= end.
	var pool, block store.IPRange
	c.ok(http.StatusCreated, "POST", "/api/ip-ranges", map[string]any{
		"start_address": "198.51.100.100", "end_address": "198.51.100.159", "status": "dhcp", "name": "pool",
	}, &pool)
	assert.Equal(t, "60", pool.Size)
	c.ok(http.StatusCreated, "POST", "/api/ip-ranges", map[string]any{"start_address": "198.51.100.2", "end_address": "198.51.100.9"}, &block)
	assert.Equal(t, "reserved", block.Status)
	code, _ = c.do("POST", "/api/ip-ranges", map[string]any{"start_address": "198.51.100.159", "end_address": "198.51.100.170"})
	assert.Equal(t, http.StatusConflict, code, "overlaps the pool")
	code, _ = c.do("POST", "/api/ip-ranges", map[string]any{"start_address": "198.51.100.20", "end_address": "198.51.100.10"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("POST", "/api/ip-ranges", map[string]any{"start_address": "198.51.100.20", "end_address": "2001:db8::1"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("PATCH", "/api/ip-ranges/"+block.ID, map[string]any{"end_address": "198.51.100.100"})
	assert.Equal(t, http.StatusConflict, code, "grown into the pool")
	c.ok(http.StatusOK, "PATCH", "/api/ip-ranges/"+block.ID, map[string]any{"description": "printers"}, &block)
	var ranges []store.IPRange
	c.ok(http.StatusOK, "GET", "/api/ip-ranges?contains=198.51.100.120", nil, &ranges)
	require.Len(t, ranges, 1)
	assert.Equal(t, pool.ID, ranges[0].ID)
	c.ok(http.StatusOK, "GET", "/api/ip-ranges?overlaps=198.51.100.0/28", nil, &ranges)
	require.Len(t, ranges, 1)
	assert.Equal(t, block.ID, ranges[0].ID)

	// Allocation skips the gateway, the reserved block and app01's address.
	var rec store.IPAddress
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p24.ID+"/allocate", map[string]any{"description": "x"}, &rec)
	assert.Equal(t, "198.51.100.10", rec.Address)

	// Free child subnets avoid every used address, range and child.
	var free store.FreePrefixes
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/free-prefixes?bits=26&limit=4", nil, &free)
	assert.Equal(t, []string{"198.51.100.192/26"}, free.Prefixes, "the pool spans .100-.159")
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/free-prefixes?bits=28&limit=3", nil, &free)
	assert.Equal(t, []string{"198.51.100.16/28", "198.51.100.32/28", "198.51.100.48/28"}, free.Prefixes)
	code, _ = c.do("GET", "/api/prefixes/"+p24.ID+"/free-prefixes?bits=24", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	var child store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p24.ID+"/allocate-prefix", map[string]any{"bits": 28, "name": "mgmt"}, &child)
	assert.Equal(t, "198.51.100.16/28", child.Prefix)
	assert.Equal(t, "mgmt", child.Name)

	// A parent's gateway inside a child is never handed out by the child
	// either, nor counted free in it.
	c.ok(http.StatusOK, "PATCH", "/api/prefixes/"+p24.ID, map[string]any{"gateway": "198.51.100.13"}, nil)
	var lowChild store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.51.100.12/30"}, &lowChild)
	var lowFree store.FreeAddresses
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+lowChild.ID+"/free?limit=2", nil, &lowFree)
	assert.Equal(t, []string{"198.51.100.14"}, lowFree.Addresses, ".13 is the parent's gateway, .15 the broadcast address")
	c.ok(http.StatusNoContent, "DELETE", "/api/prefixes/"+lowChild.ID, nil, nil)
	c.ok(http.StatusOK, "PATCH", "/api/prefixes/"+p24.ID, map[string]any{"gateway": "198.51.100.1"}, nil)
	code, _ = c.do("POST", "/api/prefixes/"+p24.ID+"/allocate-prefix", map[string]any{"bits": 28, "prefix": "198.51.100.32/28"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	c.ok(http.StatusCreated, "POST", "/api/prefixes/"+p24.ID+"/allocate-prefix", map[string]any{"bits": 26}, &child)
	assert.Equal(t, "198.51.100.192/26", child.Prefix)
	code, _ = c.do("POST", "/api/prefixes/"+p24.ID+"/allocate-prefix", map[string]any{"bits": 26})
	assert.Equal(t, http.StatusConflict, code, "no free /26 left")

	// Usage: the gateway is listed, the ranges too, and the percentage
	// counts children, ranges and used addresses once each.
	var usage store.PrefixUsage
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/usage", nil, &usage)
	require.NotEmpty(t, usage.Addresses)
	assert.Equal(t, "198.51.100.1", usage.Addresses[0].Address)
	assert.True(t, usage.Addresses[0].Gateway)
	assert.Len(t, usage.Ranges, 2)
	// .1 gateway, .2-.9 block (app01's .3 inside it), .10 record, .16/28,
	// .100-.159 pool, .192/26.
	want := 100 * float64(1+8+1+16+60+64) / 256
	assert.InDelta(t, want, usage.UsedPercent, 1e-9)
	var list []store.Prefix
	c.ok(http.StatusOK, "GET", "/api/prefixes?within=198.51.100.0/24", nil, &list)
	require.Len(t, list, 3)
	require.NotNil(t, list[0].UsedPercent)
	assert.InDelta(t, want, *list[0].UsedPercent, 1e-9)

	// Sightings in the DHCP pool are not unknown machines.
	c.ok(http.StatusOK, "PATCH", "/api/prefixes/"+p24.ID, map[string]any{"scan": true}, nil)
	c.ok(http.StatusOK, "POST", "/api/seen-addresses/ping", map[string]any{"prefix": "198.51.100.0/24", "addresses": []map[string]any{
		{"address": "198.51.100.120", "methods": []string{"icmp"}},
		{"address": "198.51.100.60", "methods": []string{"icmp"}},
	}}, nil)
	var unknown []store.UnknownAddress
	c.ok(http.StatusOK, "GET", "/api/unknown-addresses", nil, &unknown)
	require.Len(t, unknown, 1)
	assert.Equal(t, "198.51.100.60", unknown[0].Address)
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+p24.ID+"/usage", nil, &usage)
	assert.Equal(t, 2, usage.Seen)
	assert.Equal(t, 1, usage.Unknown)

	// Every range write is in the audit log, and the delete keeps its state.
	c.ok(http.StatusNoContent, "DELETE", "/api/ip-ranges/"+block.ID, nil, nil)
	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/ip-ranges/"+block.ID+"/history", nil, &hist)
	require.Len(t, hist, 3)
	var audit store.AuditPage
	c.ok(http.StatusOK, "GET", "/api/audit-log?entity=ip_range", nil, &audit)
	assert.Len(t, audit.Changes, 4, "two creates, an update and a delete")
}
