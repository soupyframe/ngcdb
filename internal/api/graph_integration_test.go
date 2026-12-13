// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestGraphEndpoints builds a small estate with the infra schema pack's
// relationship types and checks impact and paths: what a hypervisor
// failure takes down, follows the types' impact rules (data), and skips
// retired CIs.
func TestGraphEndpoints(t *testing.T) {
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
	mk := func(typ, name, owner string) {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name, Owner: owner})
		require.NoError(t, err)
		ids[name] = c.ID
	}
	mk("server", "hv-07", "team-infra")
	mk("server", "hv-08", "team-infra")
	mk("vm", "vm-1", "team-db")
	mk("vm", "vm-2", "team-web")
	mk("vm", "vm-old", "team-web")
	mk("application", "app-db", "team-db")
	mk("application", "app-web", "team-web")
	mk("service", "svc-shop", "team-web")
	mk("backup_datastore", "ds-1", "")
	rel := func(a store.Actor, typ, from, to string, kind schema.Kind) {
		_, _, err := st.PutRelationship(ctx, a, store.NewRelationship{Type: typ, FromCI: ids[from], ToCI: ids[to], Kind: kind}, false)
		require.NoError(t, err)
	}
	rel(admin, "runs_on", "vm-1", "hv-07", schema.Intended)
	rel(admin, "runs_on", "vm-2", "hv-07", schema.Intended)
	rel(admin, "runs_on", "vm-old", "hv-07", schema.Intended)
	rel(admin, "deployed_on", "app-db", "vm-1", schema.Intended)
	rel(admin, "deployed_on", "app-web", "vm-2", schema.Intended)
	rel(admin, "depends_on", "svc-shop", "app-web", schema.Intended)
	rel(admin, "backed_up_to", "vm-1", "ds-1", schema.Intended)
	// Seen in traffic, never declared.
	rel(store.Actor{Name: "token:trajectory", Source: "trajectory"}, "depends_on", "app-web", "app-db", schema.Observed)
	retired := "retired"
	_, err = st.UpdateCI(ctx, admin, ids["vm-old"], store.CIPatch{Status: &retired})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	names := func(res store.ImpactResult) map[string]string {
		m := map[string]string{}
		for _, x := range res.Impacted {
			m[x.CI.Name] = x.Impact
		}
		return m
	}

	var res store.ImpactResult
	c.ok(http.StatusOK, http.MethodGet, "/api/impact?ci="+ids["hv-07"], nil, &res)
	require.Len(t, res.Start, 1)
	assert.Equal(t, "hv-07", res.Start[0].Name)
	assert.Equal(t, map[string]string{
		"vm-1": "full", "vm-2": "full", "app-db": "full", "app-web": "full", "svc-shop": "degraded",
	}, names(res), "no retired vm-old, no backup datastore")
	assert.Equal(t, "vm-1", res.Impacted[0].CI.Name)
	assert.Equal(t, 1, res.Impacted[0].Depth)
	assert.Equal(t, "runs_on", res.Impacted[0].Via.Relationship)
	assert.Equal(t, ids["hv-07"], res.Impacted[0].Via.CI)
	assert.Equal(t, store.ImpactSummary{Total: 5, Full: 4, Degraded: 1,
		ByType: map[string]int{"vm": 2, "application": 2, "service": 1},
		Owners: []string{"team-db", "team-web"},
		Named:  []impact.Named{{ID: ids["svc-shop"], Type: "service", Name: "svc-shop", Impact: impact.Degraded}},
	}, res.Summary, "the infra pack's service sets x-ngcdb-impact-summary")

	// The database failing: app-web is degraded only through the observed
	// edge, so filtering to intended edges drops it (and svc-shop).
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["app-db"]+"/impact", nil, &res)
	assert.Equal(t, map[string]string{"app-web": "degraded", "svc-shop": "degraded"}, names(res))
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["app-db"]+"/impact?kind=intended", nil, &res)
	assert.Empty(t, res.Impacted)

	// Several CIs at once, a depth limit and a layer filter.
	c.ok(http.StatusOK, http.MethodGet, "/api/impact?ci="+ids["hv-07"]+","+ids["hv-08"]+"&depth=1", nil, &res)
	assert.Len(t, res.Start, 2)
	assert.Equal(t, map[string]string{"vm-1": "full", "vm-2": "full"}, names(res))
	c.ok(http.StatusOK, http.MethodGet, "/api/impact?ci="+ids["hv-07"]+"&layer=virtual", nil, &res)
	assert.Equal(t, map[string]string{"vm-1": "full", "vm-2": "full"}, names(res))

	// Bad requests.
	for _, q := range []string{"", "ci=nope", "ci=" + ids["hv-07"] + "&depth=99", "ci=" + ids["hv-07"] + "&kind=declared",
		"ci=" + ids["hv-07"] + "&layer=cloud", "ci=" + ids["hv-07"] + "&dept=2"} {
		code, body := c.do(http.MethodGet, "/api/impact?"+q, nil)
		assert.Equal(t, http.StatusUnprocessableEntity, code, "%s: %s", q, body)
	}
	c.ok(http.StatusNotFound, http.MethodGet, "/api/impact?ci=00000000-0000-0000-0000-000000000000", nil, nil)

	// Paths, read in the direction of travel.
	var p api.PathResult
	c.ok(http.StatusOK, http.MethodGet, "/api/path?from="+ids["svc-shop"]+"&to="+ids["hv-07"], nil, &p)
	require.True(t, p.Found)
	var steps []string
	for _, h := range p.Hops {
		steps = append(steps, h.From.Name+" "+h.Relationship+" "+h.To.Name)
	}
	assert.Equal(t, "svc-shop depends_on app-web; app-web deployed_on vm-2; vm-2 runs_on hv-07", strings.Join(steps, "; "))

	c.ok(http.StatusOK, http.MethodGet, "/api/path?from="+ids["hv-07"]+"&to="+ids["vm-old"], nil, &p)
	assert.False(t, p.Found, "no path through a retired CI")
	assert.Empty(t, p.Hops)
	c.ok(http.StatusOK, http.MethodGet, "/api/path?from="+ids["vm-1"]+"&to="+ids["hv-08"], nil, &p)
	assert.False(t, p.Found)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/path?from="+ids["vm-1"], nil, nil)
}
