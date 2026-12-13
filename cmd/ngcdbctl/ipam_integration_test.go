// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
)

// TestIPAMApplyDiffExport applies the example VLANs and prefixes, edits one
// on the server, and checks diff, export and apply -prune.
func TestIPAMApplyDiffExport(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	dir := filepath.Join("..", "..", "examples", "ipam")

	out := ctl(t, srv, "ipam", "diff", dir)
	assert.Contains(t, out, "vlan dc1/100: new")
	assert.Contains(t, out, "prefix 192.0.2.0/24: new")
	out = ctl(t, srv, "ipam", "apply", dir)
	assert.Contains(t, out, "vlan dc1/200: created")
	assert.Contains(t, out, "prefix 2001:db8:100::/64: created")
	assert.Contains(t, out, "range 192.0.2.200-192.0.2.249: created")
	assert.NotContains(t, out, "error")
	out = ctl(t, srv, "ipam", "apply", dir)
	assert.NotContains(t, out, "created")
	assert.NotContains(t, out, "updated")
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "ipam", "diff", "-exit-code", dir}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Zero(t, code, "applied files have no diff")

	var prefixes []store.Prefix
	c.call(http.MethodGet, "/api/v1/prefixes?within=192.0.2.0/24", "", http.StatusOK, &prefixes)
	require.NotEmpty(t, prefixes)
	assert.Equal(t, "servers", prefixes[0].Name)
	require.NotNil(t, prefixes[0].Gateway)
	assert.Equal(t, "192.0.2.1", *prefixes[0].Gateway)
	var ranges []store.IPRange
	c.call(http.MethodGet, "/api/v1/ip-ranges?contains=192.0.2.220", "", http.StatusOK, &ranges)
	require.Len(t, ranges, 1)
	assert.Equal(t, "dhcp", ranges[0].Status)
	c.call(http.MethodGet, "/api/v1/prefixes?within=198.51.100.0/24", "", http.StatusOK, &prefixes)
	require.Len(t, prefixes, 1)
	var vlans []store.VLAN
	c.call(http.MethodGet, "/api/v1/vlans?vid=200", "", http.StatusOK, &vlans)
	require.Len(t, vlans, 1)
	assert.Equal(t, vlans[0].ID, *prefixes[0].VLANID, "the prefix's VLAN is resolved by vid on its site")

	// Edits on the server show up in diff; extra records are "only on server".
	c.call(http.MethodPatch, "/api/v1/prefixes/"+prefixes[0].ID, `{"description":"edited in the UI","vlan_id":""}`, http.StatusOK, nil)
	c.call(http.MethodPost, "/api/v1/vlans", `{"vid":300,"name":"storage","site":"dc1"}`, http.StatusCreated, nil)
	var extra store.Prefix
	c.call(http.MethodPost, "/api/v1/prefixes", `{"prefix":"203.0.113.0/26","site":"dc1"}`, http.StatusCreated, &extra)
	c.call(http.MethodPost, "/api/v1/prefixes/"+extra.ID+"/allocate", `{}`, http.StatusCreated, nil)
	c.call(http.MethodPatch, "/api/v1/ip-ranges/"+ranges[0].ID, `{"name":"pool, renamed"}`, http.StatusOK, nil)
	c.call(http.MethodPost, "/api/v1/ip-ranges", `{"start_address":"203.0.113.40","end_address":"203.0.113.49"}`, http.StatusCreated, nil)
	// An Azure subnet: another system masters it, so the files never
	// export, diff or prune it.
	c.call(http.MethodPut, "/api/v1/managed-prefixes/azure", `{"scope":{"subscription":"s1"},
		"prefixes":[{"external_id":"/vnet-a/subnets/app|203.0.113.128/26","prefix":"203.0.113.128/26","name":"vnet-a/app"}]}`, http.StatusOK, nil)
	var diffOut bytes.Buffer
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "ipam", "diff", "-exit-code", dir}, &diffOut)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
	d := diffOut.String()
	assert.Contains(t, d, "prefix 198.51.100.0/24: changed")
	assert.Contains(t, d, "-     description: edited in the UI")
	assert.Contains(t, d, "+     vlan: 200")
	assert.Contains(t, d, "vlan dc1/300: only on server")
	assert.Contains(t, d, "prefix 203.0.113.0/26: only on server")
	assert.Contains(t, d, "prefix 192.0.2.0/24: unchanged")
	assert.Contains(t, d, "range 192.0.2.200-192.0.2.249: changed")
	assert.Contains(t, d, "-     name: pool, renamed")
	assert.Contains(t, d, "range 203.0.113.40-203.0.113.49: only on server")
	assert.NotContains(t, d, "203.0.113.128/26")

	// Export round-trips: applying it to the same server changes nothing.
	exported := ctl(t, srv, "ipam", "export")
	assert.Contains(t, exported, "kind: ipam")
	assert.Contains(t, exported, "description: edited in the UI")
	assert.Contains(t, exported, "name: pool, renamed")
	assert.Contains(t, exported, "gateway: 192.0.2.1")
	assert.NotContains(t, exported, "203.0.113.128/26")
	exportDir := t.TempDir()
	writeFile(t, exportDir, "ipam.yaml", exported)
	out = ctl(t, srv, "ipam", "diff", exportDir)
	assert.NotContains(t, out, ": changed")
	assert.NotContains(t, out, ": new")
	assert.NotContains(t, out, "only on server")

	// apply -prune restores the files and deletes the rest; the address
	// record allocated in the pruned prefix stays.
	out = ctl(t, srv, "ipam", "apply", "-prune", dir)
	assert.Contains(t, out, "prefix 198.51.100.0/24: updated")
	assert.Contains(t, out, "prefix 203.0.113.0/26: deleted")
	assert.Contains(t, out, "vlan dc1/300: deleted")
	assert.Contains(t, out, "range 203.0.113.40-203.0.113.49: deleted")
	assert.Contains(t, out, "range 192.0.2.200-192.0.2.249: updated")
	assert.NotContains(t, out, "203.0.113.128/26", "the Azure subnet is not pruned")
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "ipam", "diff", "-exit-code", dir}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Zero(t, code)
	var records []store.IPAddress
	c.call(http.MethodGet, "/api/v1/ip-addresses?within=203.0.113.0/26", "", http.StatusOK, &records)
	assert.Len(t, records, 1)

	// A prefix naming a VLAN that exists nowhere fails, and nothing is pruned.
	bad := t.TempDir()
	writeFile(t, bad, "bad.yaml", "kind: ipam\nprefixes:\n  - {prefix: 192.0.2.0/24, site: dc1, vlan: 999}\n")
	var badOut bytes.Buffer
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "ipam", "apply", "-prune", bad}, &badOut)
	assert.Error(t, err)
	assert.Equal(t, 1, code)
	assert.Contains(t, badOut.String(), "vlan dc1/999 is neither on the server nor applied from the files")
	c.call(http.MethodGet, "/api/v1/prefixes", "", http.StatusOK, &prefixes)
	assert.Len(t, prefixes, 6, "nothing pruned after a failure (5 and the Azure subnet)")

	// A file naming a managed prefix is refused, not patched.
	writeFile(t, bad, "bad.yaml", "kind: ipam\nprefixes:\n  - {prefix: 203.0.113.128/26, site: dc1}\n")
	badOut.Reset()
	code, _ = run([]string{"-url", srv.URL, "-token", testToken, "ipam", "apply", bad}, &badOut)
	assert.Equal(t, 1, code)
	assert.Contains(t, badOut.String(), "managed by azure on the server")
}
