// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestChangesAround checks "recent changes around this CI":
// a problem on vm-2 lists changes to its hypervisor and to what runs on
// it, not to the other VM on the same hypervisor, within a time window.
func TestChangesAround(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}

	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	pack, err := schema.LoadPaths(filepath.Join(filepath.Dir(file), "..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, admin, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, admin, rt, false)
		require.NoError(t, err)
	}
	ids := map[string]string{}
	mk := func(typ, name string) {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name})
		require.NoError(t, err)
		ids[name] = c.ID
	}
	for _, n := range []string{"hv-07"} {
		mk("server", n)
	}
	mk("vm", "vm-1")
	mk("vm", "vm-2")
	mk("application", "app-db")
	mk("application", "app-web")
	mk("service", "svc-shop")
	rel := func(typ, from, to string) {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: typ, FromCI: ids[from], ToCI: ids[to], Kind: schema.Intended}, false)
		require.NoError(t, err)
	}
	rel("runs_on", "vm-1", "hv-07")
	rel("runs_on", "vm-2", "hv-07")
	rel("deployed_on", "app-db", "vm-1")
	rel("deployed_on", "app-web", "vm-2")
	rel("depends_on", "svc-shop", "app-web")

	// The window boundary comes from the database's clock (change_log.at),
	// not the test's: a container's clock may drift from the host's.
	last, err := st.History(ctx, ids["svc-shop"], 1)
	require.NoError(t, err)
	require.Len(t, last, 1)
	mid := last[0].At.Add(time.Microsecond)
	owner := func(name, o string) {
		_, err := st.UpdateCI(ctx, admin, ids[name], store.CIPatch{Owner: &o})
		require.NoError(t, err)
	}
	owner("hv-07", "team-infra") // upstream of vm-2
	owner("app-web", "team-web") // runs on vm-2
	owner("vm-1", "team-db")     // a sibling: not near
	owner("svc-shop", "team-web")

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	touched := func(res store.ChangesResult) map[string]int {
		names := map[string]string{}
		for _, n := range res.CIs {
			names[n.CI.ID] = n.CI.Name
		}
		m := map[string]int{}
		for _, ch := range res.Changes {
			for _, id := range ch.Touches {
				m[names[id]]++
			}
		}
		return m
	}

	var res store.ChangesResult
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["vm-2"]+"/changes?since="+url.QueryEscape(mid.Format(time.RFC3339Nano)), nil, &res)
	require.Len(t, res.Start, 1)
	near := map[string]store.NearbyCI{}
	for _, n := range res.CIs {
		near[n.CI.Name] = n
	}
	assert.Equal(t, 0, near["vm-2"].Depth)
	assert.True(t, near["hv-07"].Upstream)
	assert.Equal(t, "hosts", near["hv-07"].Via.Relationship)
	assert.False(t, near["app-web"].Upstream, "what runs on the VM is a neighbour")
	assert.NotContains(t, near, "vm-1", "another VM on the same hypervisor is not near")
	assert.NotContains(t, near, "svc-shop", "two hops down is not near")
	assert.Equal(t, map[string]int{"hv-07": 1, "app-web": 1}, touched(res))
	require.Len(t, res.Changes, 2)
	assert.Greater(t, res.Changes[0].ID, res.Changes[1].ID, "newest first")
	assert.False(t, res.Truncated)

	// The default window (24h) includes the creates and relationships too.
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["vm-2"]+"/changes", nil, &res)
	assert.Greater(t, len(res.Changes), 2)
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["vm-2"]+"/changes?limit=1", nil, &res)
	assert.Len(t, res.Changes, 1)
	assert.True(t, res.Truncated)

	// A window that ends before the owner changes.
	c.ok(http.StatusOK, http.MethodGet, "/api/changes?ci="+ids["vm-2"]+"&until="+url.QueryEscape(mid.Format(time.RFC3339Nano)), nil, &res)
	for _, ch := range res.Changes {
		assert.True(t, ch.At.Before(mid))
	}
	require.NotNil(t, res.Until)

	// around=all with depth 2 reaches the sibling through the hypervisor.
	c.ok(http.StatusOK, http.MethodGet, "/api/changes?ci="+ids["vm-2"]+"&around=all&depth=2&since=1h", nil, &res)
	assert.Contains(t, touched(res), "vm-1")
	assert.Contains(t, touched(res), "svc-shop")

	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/changes", nil, nil)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/cis/"+ids["vm-2"]+"/changes?since=yesterday", nil, nil)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/cis/"+ids["vm-2"]+"/changes?around=up", nil, nil)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/cis/"+ids["vm-2"]+"/changes?since=now-1h&until=now-2h", nil, nil)
	c.ok(http.StatusNotFound, http.MethodGet, "/api/cis/00000000-0000-0000-0000-000000000000/changes", nil, nil)
}
