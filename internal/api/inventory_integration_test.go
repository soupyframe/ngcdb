// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// A host rebuilt under its old name is a new CI, and the old one stays active
// for a while. The inventory has one host per name: it must be the new one,
// or playbooks reach the address the old one had.
func TestInventoryRebuiltHost(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	pack, err := schema.LoadPaths(filepath.Join("..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	a := store.Actor{Name: "token:test", Source: "api"}
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, a, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, a, rt, false)
		require.NoError(t, err)
	}
	_, err = st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t: t, url: srv.URL}

	type item = map[string]any
	vm := func(name, uuid, ip string) item {
		return item{"type": "vm", "name": name, "identity": item{"smbios_uuid": uuid},
			"observed": item{"ip_addresses": []string{ip}}}
	}
	send := func(source, scope string, items ...item) ingest.Response {
		t.Helper()
		var resp ingest.Response
		c.ok(http.StatusOK, "POST", "/api/ingest/"+source,
			item{"mode": "snapshot", "scope": item{"at": scope}, "items": items}, &resp)
		require.Empty(t, resp.Errors)
		return resp
	}
	// chosen is the CI the inventory has under name, and its warnings.
	chosen := func(name string) (string, []string) {
		t.Helper()
		var inv struct {
			Meta struct {
				HostVars map[string]struct {
					NGCDB struct {
						ID string `json:"id"`
					} `json:"ngcdb"`
				} `json:"hostvars"`
				Warnings []string `json:"warnings"`
			} `json:"_meta"`
		}
		c.ok(http.StatusOK, "GET", "/api/inventory", nil, &inv)
		require.Contains(t, inv.Meta.HostVars, name)
		return inv.Meta.HostVars[name].NGCDB.ID, inv.Meta.Warnings
	}

	old := vm("app01", "11111111-1111-4111-8111-111111111111", "192.0.2.10")
	rebuilt := vm("app01", "22222222-2222-4222-8222-222222222222", "192.0.2.20")
	oldID := send("proxmox", "pve-a", old).Items[0].CIID
	send("agent", "app01-old", old) // its agent is why the old CI doesn't go stale soon
	id, warnings := chosen("app01")
	assert.Equal(t, oldID, id)
	assert.Empty(t, warnings)

	newID := send("proxmox", "pve-a", rebuilt).Items[0].CIID
	require.NotEqual(t, oldID, newID)
	id, warnings = chosen("app01")
	assert.Equal(t, newID, id, "the rebuilt host, from the first snapshot that has it")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], oldID)
	assert.Contains(t, warnings[0], "replaced")

	// Two machines that share a name, in two clusters: which one Ansible
	// reaches doesn't change when one snapshot misses it, only once it has
	// been missed often enough to be gone.
	twin1 := vm("db01", "33333333-3333-4333-8333-333333333333", "192.0.2.30")
	twin2 := vm("db01", "44444444-4444-4444-8444-444444444444", "192.0.2.40")
	first := send("proxmox", "pve-b", twin1).Items[0].CIID
	send("agent", "db01-first", twin1)
	second := send("proxmox", "pve-c", twin2).Items[0].CIID
	send("proxmox", "pve-b", twin1) // seen beside its namesake
	id, warnings = chosen("db01")
	assert.Equal(t, first, id)
	require.Len(t, warnings, 2)
	assert.Contains(t, warnings[1], "several CIs use this name")
	for miss := 1; miss <= 3; miss++ {
		id, _ = chosen("db01")
		assert.Equal(t, first, id, "after %d missed snapshots", miss-1)
		send("proxmox", "pve-b")
	}
	id, _ = chosen("db01")
	assert.Equal(t, second, id, "gone from its cluster")

	// Back again: it is a machine like the other, and the first one stays.
	send("proxmox", "pve-b", twin1)
	id, _ = chosen("db01")
	assert.Equal(t, first, id)
}
