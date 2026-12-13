// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestManagedPrefixes: a source's prefixes (Azure subnets) are a set per
// scope, written, updated and deleted by it alone, read-only to people,
// and never take a CIDR someone else holds.
func TestManagedPrefixes(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	// The network team's block for Azure, made by hand.
	var block store.Prefix
	c.ok(http.StatusCreated, "POST", "/api/prefixes", map[string]any{"prefix": "198.51.100.0/24", "name": "azure"}, &block)

	sub := map[string]string{"subscription": "00000000-0000-0000-0000-0000000000a1"}
	vnet := map[string]any{"external_id": "/vnet-a|198.51.100.0/25", "prefix": "198.51.100.0/25", "name": "vnet-a", "site": "westeurope"}
	app := map[string]any{"external_id": "/vnet-a/subnets/app|198.51.100.0/27", "prefix": "198.51.100.0/27", "name": "vnet-a/app",
		"site": "westeurope", "gateway": "198.51.100.1"}
	taken := map[string]any{"external_id": "/vnet-b|198.51.100.0/24", "prefix": "198.51.100.0/24", "name": "vnet-b"}
	var res store.ManagedPrefixResult
	c.ok(http.StatusOK, "PUT", "/api/managed-prefixes/azure", map[string]any{"scope": sub,
		"prefixes": []any{vnet, app, taken}}, &res)
	assert.Equal(t, 2, res.Created)
	require.Len(t, res.Conflicts, 1, "the hand-made block keeps its CIDR")
	assert.Equal(t, block.ID, res.Conflicts[0].HeldBy)
	assert.Equal(t, "", res.Conflicts[0].ManagedBy)

	var subnets []store.Prefix
	c.ok(http.StatusOK, "GET", "/api/prefixes?within=198.51.100.0/27", nil, &subnets)
	require.Len(t, subnets, 1)
	s := subnets[0]
	assert.Equal(t, "azure", s.ManagedBy)
	assert.Equal(t, "/vnet-a/subnets/app|198.51.100.0/27", s.ExternalID)
	require.NotNil(t, s.Gateway)

	// Read-only: no edits, deletes or allocations; the parent block sees
	// the subnets as taken.
	code, body := c.do("PATCH", "/api/prefixes/"+s.ID, map[string]any{"description": "mine"})
	assert.Equal(t, http.StatusConflict, code, body)
	assert.Contains(t, string(body), "managed by azure")
	code, _ = c.do("DELETE", "/api/prefixes/"+s.ID, nil)
	assert.Equal(t, http.StatusConflict, code)
	code, _ = c.do("POST", "/api/prefixes/"+s.ID+"/allocate", map[string]any{})
	assert.Equal(t, http.StatusConflict, code)
	code, _ = c.do("POST", "/api/prefixes/"+s.ID+"/allocate-prefix", map[string]any{"bits": 28})
	assert.Equal(t, http.StatusConflict, code)
	var free store.FreePrefixes
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+block.ID+"/free-prefixes?bits=25", nil, &free)
	assert.Equal(t, []string{"198.51.100.128/25"}, free.Prefixes, "the VNet's half is in use")

	// The same set changes nothing; history records the source.
	before := len(history(t, c, s.ID))
	c.ok(http.StatusOK, "PUT", "/api/managed-prefixes/azure", map[string]any{"scope": sub, "prefixes": []any{vnet, app}}, &res)
	assert.Equal(t, store.ManagedPrefixResult{Unchanged: 2, Conflicts: []store.ManagedPrefixConflict{}}, res)
	assert.Len(t, history(t, c, s.ID), before)

	// A renamed subnet is updated; a deleted one goes; another scope's
	// prefixes are not touched.
	other := map[string]string{"subscription": "00000000-0000-0000-0000-0000000000b2"}
	c.ok(http.StatusOK, "PUT", "/api/managed-prefixes/azure", map[string]any{"scope": other, "prefixes": []any{
		map[string]any{"external_id": "/vnet-c|198.51.100.128/26", "prefix": "198.51.100.128/26", "name": "vnet-c"}}}, &res)
	assert.Equal(t, 1, res.Created)
	app["name"] = "vnet-a/application"
	c.ok(http.StatusOK, "PUT", "/api/managed-prefixes/azure", map[string]any{"scope": sub, "prefixes": []any{app}}, &res)
	assert.Equal(t, 1, res.Updated)
	assert.Equal(t, 1, res.Deleted, "the VNet")
	var all []store.Prefix
	c.ok(http.StatusOK, "GET", "/api/prefixes", nil, &all)
	var names []string
	for _, p := range all {
		names = append(names, p.Name)
	}
	assert.Equal(t, []string{"azure", "vnet-a/application", "vnet-c"}, names)
	h := history(t, c, s.ID)
	require.NotEmpty(t, h)
	assert.Equal(t, "azure", h[0].Source)

	// Bad sets are refused whole.
	for name, body := range map[string]any{
		"no scope":        map[string]any{"prefixes": []any{}},
		"no prefixes":     map[string]any{"scope": sub},
		"host bits":       map[string]any{"scope": sub, "prefixes": []any{map[string]any{"external_id": "x", "prefix": "198.51.100.1/24"}}},
		"no external id":  map[string]any{"scope": sub, "prefixes": []any{map[string]any{"prefix": "198.51.100.0/24"}}},
		"gateway outside": map[string]any{"scope": sub, "prefixes": []any{map[string]any{"external_id": "x", "prefix": "198.51.100.0/27", "gateway": "203.0.113.1"}}},
		"repeated":        map[string]any{"scope": sub, "prefixes": []any{app, app}},
	} {
		code, out := c.do("PUT", "/api/managed-prefixes/azure", body)
		assert.Equal(t, http.StatusUnprocessableEntity, code, "%s: %s", name, out)
	}
}

func history(t *testing.T, c client, id string) []store.Change {
	t.Helper()
	var h []store.Change
	c.ok(http.StatusOK, "GET", "/api/prefixes/"+id+"/history", nil, &h)
	return h
}
