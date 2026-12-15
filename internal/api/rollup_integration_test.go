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

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestRollupsAndEdgeDrift rolls observed endpoint edges up to depends_on
// with the infra pack's rules (data) and compares them with the declared
// edges: app01 connects to db01:5432, which billing-db exposes, so
// shop-web (on app01) depends on billing-db and the shop service on
// billing. rep01 is seen only from db01's side (consumed_by).
func TestRollupsAndEdgeDrift(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	agent := store.Actor{Name: "token:agent", Source: "agent"}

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
	for _, rt := range pack.RelationshipTypes {
		_, result, err := st.PutRelationshipType(ctx, admin, rt, false)
		require.NoError(t, err)
		assert.Equal(t, store.Unchanged, result, "%s: rules read back as written", rt.Name)
	}

	ids := map[string]string{}
	mk := func(typ, name string) {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name})
		require.NoError(t, err)
		ids[name] = c.ID
	}
	for _, n := range []string{"shop", "billing", "reports"} {
		mk("service", n)
	}
	for _, n := range []string{"shop-web", "billing-db", "report-app"} {
		mk("application", n)
	}
	mk("vm", "app01")
	mk("server", "db01")
	mk("vm", "rep01")
	mk("endpoint", "db01:5432")
	rel := func(a store.Actor, typ, from, to string, kind schema.Kind) {
		_, _, err := st.PutRelationship(ctx, a, store.NewRelationship{Type: typ, FromCI: ids[from], ToCI: ids[to], Kind: kind}, false)
		require.NoError(t, err)
	}
	rel(admin, "deployed_on", "shop-web", "app01", schema.Intended)
	rel(admin, "deployed_on", "billing-db", "db01", schema.Intended)
	rel(admin, "deployed_on", "report-app", "rep01", schema.Intended)
	rel(admin, "depends_on", "shop", "shop-web", schema.Intended)
	rel(admin, "depends_on", "billing", "billing-db", schema.Intended)
	rel(admin, "depends_on", "reports", "report-app", schema.Intended)
	rel(admin, "depends_on", "shop-web", "billing-db", schema.Intended) // declared and seen
	rel(admin, "depends_on", "shop", "reports", schema.Intended)        // declared, never seen
	rel(agent, "listens_on", "db01:5432", "db01", schema.Observed)
	rel(agent, "exposed_by", "db01:5432", "billing-db", schema.Observed)
	rel(agent, "connects_to", "app01", "db01:5432", schema.Observed)
	rel(agent, "consumed_by", "db01:5432", "app01", schema.Observed)
	rel(agent, "consumed_by", "db01:5432", "rep01", schema.Observed)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	pairs := func(ds []store.RolledDependency) map[string][]string {
		m := map[string][]string{}
		for _, d := range ds {
			m[d.From.Name+" -> "+d.To.Name] = d.Rules
		}
		return m
	}

	var rolled api.RollupsResult
	c.ok(http.StatusOK, http.MethodGet, "/api/rollups", nil, &rolled)
	require.Len(t, rolled.Relationships, 1, "only depends_on has rules")
	set := rolled.Relationships[0]
	assert.Equal(t, "depends_on", set.Relationship)
	assert.Empty(t, set.Warnings)
	assert.Equal(t, map[string][]string{
		"app01 -> db01":            {"host"},
		"rep01 -> db01":            {"host"},
		"shop-web -> billing-db":   {"application"},
		"report-app -> billing-db": {"application"},
		"shop -> billing":          {"service"},
		"reports -> billing":       {"service"},
	}, pairs(set.Rollups))
	for _, d := range set.Rollups {
		switch d.From.Name {
		case "shop-web":
			assert.True(t, d.Declared)
			assert.True(t, d.Declarable)
			require.Len(t, d.Path, 3)
			assert.Equal(t, "deployed_on", d.Path[0].Relationship)
			assert.Equal(t, "db01:5432", d.Path[1].To.Name)
			assert.Equal(t, "exposed_by", d.Path[2].Relationship)
		case "app01", "rep01":
			assert.False(t, d.Declarable, "depends_on is declared between applications and services, not hosts")
		}
	}

	c.ok(http.StatusOK, http.MethodGet, "/api/rollups?relationship=depends_on&rule=host", nil, &rolled)
	assert.Equal(t, map[string][]string{"app01 -> db01": {"host"}, "rep01 -> db01": {"host"}}, pairs(rolled.Relationships[0].Rollups))
	c.ok(http.StatusOK, http.MethodGet, "/api/rollups?ci="+ids["rep01"], nil, &rolled)
	require.Len(t, rolled.Relationships[0].Rollups, 1)
	assert.Equal(t, "consumes", rolled.Relationships[0].Rollups[0].Path[0].Relationship, "seen only from the listening side")

	var drift api.EdgeDriftResult
	c.ok(http.StatusOK, http.MethodGet, "/api/edge-drift", nil, &drift)
	require.Len(t, drift.Relationships, 1)
	d := drift.Relationships[0]
	assert.Equal(t, map[string][]string{
		"report-app -> billing-db": {"application"},
		"shop -> billing":          {"service"},
		"reports -> billing":       {"service"},
	}, pairs(d.Undeclared), "shadow dependencies; host pairs can't be declared")
	require.Len(t, d.Unseen, 1)
	assert.Equal(t, "shop", d.Unseen[0].From.Name)
	assert.Equal(t, "reports", d.Unseen[0].To.Name)

	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["shop"]+"/edge-drift", nil, &drift)
	d = drift.Relationships[0]
	assert.Equal(t, map[string][]string{"shop -> billing": {"service"}}, pairs(d.Undeclared))
	assert.Len(t, d.Unseen, 1)
	assert.Empty(t, d.Dismissed)

	// Dismissed as not a dependency: listed apart, not as drift. The key
	// is the pair's, given in any case.
	key := d.Undeclared[0].Key
	assert.Equal(t, "depends_on/"+ids["shop"]+"/"+ids["billing"], key)
	var dis store.Dismissal
	c.ok(http.StatusCreated, http.MethodPost, "/api/dismissals",
		map[string]any{"queue": store.QueueDependency, "key": strings.ToUpper(key), "ci_id": ids["shop"], "note": "batch reports only"}, &dis)
	assert.Equal(t, key, dis.Key)
	c.ok(http.StatusOK, http.MethodGet, "/api/edge-drift", nil, &drift)
	d = drift.Relationships[0]
	assert.Equal(t, map[string][]string{
		"report-app -> billing-db": {"application"},
		"reports -> billing":       {"service"},
	}, pairs(d.Undeclared))
	require.Len(t, d.Dismissed, 1)
	assert.Equal(t, "shop", d.Dismissed[0].From.Name)
	assert.Equal(t, dis.ID, d.Dismissed[0].Dismissal.ID)
	assert.Equal(t, "batch reports only", d.Dismissed[0].Dismissal.Note)
	assert.NotEmpty(t, d.Dismissed[0].Path, "the evidence stays")
	c.ok(http.StatusUnprocessableEntity, http.MethodPost, "/api/dismissals",
		map[string]any{"queue": store.QueueDependency, "key": "depends_on/" + ids["shop"]}, nil)
	c.ok(http.StatusNoContent, http.MethodDelete, "/api/dismissals/"+dis.ID, nil, nil)
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["shop"]+"/edge-drift", nil, &drift)
	assert.Equal(t, map[string][]string{"shop -> billing": {"service"}}, pairs(drift.Relationships[0].Undeclared), "proposed again")

	// depends_on lists azure in declared_by: an edge it reads from a
	// resource's configuration is declared already; one the agent reports
	// directly still waits for a person.
	azure := store.Actor{Name: "token:collect-azure", Source: "azure"}
	mk("app_service_site", "func-01")
	mk("storage_account", "stfunc01")
	rel(azure, "depends_on", "func-01", "stfunc01", schema.Observed)
	rel(agent, "depends_on", "report-app", "billing", schema.Observed)
	c.ok(http.StatusOK, http.MethodGet, "/api/rollups?rule=observed", nil, &rolled)
	byPair := map[string]store.RolledDependency{}
	for _, d := range rolled.Relationships[0].Rollups {
		byPair[d.From.Name+" -> "+d.To.Name] = d
	}
	require.Len(t, byPair, 2)
	cfg := byPair["func-01 -> stfunc01"]
	assert.True(t, cfg.Declared)
	assert.Equal(t, []string{"azure"}, cfg.Sources)
	assert.Equal(t, []string{"azure"}, cfg.DeclaredBy)
	seen := byPair["report-app -> billing"]
	assert.False(t, seen.Declared)
	assert.Equal(t, []string{"agent"}, seen.Sources)
	assert.Empty(t, seen.DeclaredBy)
	c.ok(http.StatusOK, http.MethodGet, "/api/edge-drift", nil, &drift)
	assert.Equal(t, map[string][]string{
		"report-app -> billing-db": {"application"},
		"report-app -> billing":    {"observed"},
		"shop -> billing":          {"service"},
		"reports -> billing":       {"service"},
	}, pairs(drift.Relationships[0].Undeclared), "func-01's edge is not drift")

	// Retiring the client host drops everything seen through it.
	retired := "retired"
	_, err = st.UpdateCI(ctx, admin, ids["app01"], store.CIPatch{Status: &retired})
	require.NoError(t, err)
	c.ok(http.StatusOK, http.MethodGet, "/api/rollups?ci="+ids["shop"], nil, &rolled)
	assert.Empty(t, rolled.Relationships[0].Rollups)
	c.ok(http.StatusOK, http.MethodGet, "/api/edge-drift?relationship=depends_on&ci="+ids["shop-web"], nil, &drift)
	assert.Empty(t, drift.Relationships[0].Undeclared)
	require.Len(t, drift.Relationships[0].Unseen, 1, "the declared dependency is no longer seen")
	assert.Equal(t, "billing-db", drift.Relationships[0].Unseen[0].To.Name)

	// A relationship type without rules: only its observed edges, no drift.
	c.ok(http.StatusOK, http.MethodGet, "/api/rollups?relationship=runs_on", nil, &rolled)
	assert.Empty(t, rolled.Relationships[0].Rollups)

	c.ok(http.StatusNotFound, http.MethodGet, "/api/rollups?relationship=nope", nil, nil)
	c.ok(http.StatusNotFound, http.MethodGet, "/api/edge-drift?ci=00000000-0000-0000-0000-000000000000", nil, nil)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/rollups?rule=nope", nil, nil)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/edge-drift?rule=host", nil, nil)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/rollups?ci=app01", nil, nil)
}

// TestRollupsFollowProcesses puts two applications on one host with the
// infra pack: the connection counts only for the one whose processes list
// what made it, though the listening side reports it without a process.
func TestRollupsFollowProcesses(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	agent := store.Actor{Name: "token:agent", Source: "agent"}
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
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	ids := map[string]string{}
	mk := func(typ, name string, intended map[string]any) {
		var ci store.CI
		c.ok(http.StatusCreated, http.MethodPost, "/api/cis", map[string]any{"type": typ, "name": name, "intended": intended}, &ci)
		ids[name] = ci.ID
	}
	mk("application", "shop-web", map[string]any{"processes": []string{"shop-api"}})
	mk("application", "reportd", nil)
	mk("application", "postgres", nil)
	mk("vm", "app01", nil)
	mk("server", "db01", nil)
	mk("endpoint", "db01:5432", nil)
	rel := func(a store.Actor, typ, from, to string, kind schema.Kind, attrs string) {
		n := store.NewRelationship{Type: typ, FromCI: ids[from], ToCI: ids[to], Kind: kind}
		if attrs != "" {
			n.Attributes = []byte(attrs)
		}
		_, _, err := st.PutRelationship(ctx, a, n, false)
		require.NoError(t, err)
	}
	rel(admin, "deployed_on", "shop-web", "app01", schema.Intended, "")
	rel(admin, "deployed_on", "reportd", "app01", schema.Intended, "")
	rel(admin, "depends_on", "reportd", "postgres", schema.Intended, "")
	rel(agent, "listens_on", "db01:5432", "db01", schema.Observed, "")
	rel(agent, "exposed_by", "db01:5432", "postgres", schema.Observed, "")
	rel(agent, "consumed_by", "db01:5432", "app01", schema.Observed, "")

	drift := func() api.EdgeDriftSet {
		var d api.EdgeDriftResult
		c.ok(http.StatusOK, http.MethodGet, "/api/edge-drift", nil, &d)
		require.Len(t, d.Relationships, 1)
		return d.Relationships[0]
	}
	d := drift()
	require.Len(t, d.Undeclared, 1)
	assert.Equal(t, "shop-web", d.Undeclared[0].From.Name)
	assert.True(t, d.Undeclared[0].Guessed, "only the listening side saw it")
	assert.Empty(t, d.Unseen, "a guess still confirms a declaration")

	rel(agent, "connects_to", "app01", "db01:5432", schema.Observed, `{"processes": ["shop-api"]}`)
	d = drift()
	require.Len(t, d.Undeclared, 1)
	assert.Equal(t, "shop-web", d.Undeclared[0].From.Name)
	assert.Equal(t, []string{"shop-api"}, d.Undeclared[0].Matched)
	assert.False(t, d.Undeclared[0].Guessed)
	require.Len(t, d.Unseen, 1, "shop-web's connection doesn't confirm reportd's")
	assert.Equal(t, "reportd", d.Unseen[0].From.Name)
	assert.Empty(t, d.Unmatched)

	rel(agent, "connects_to", "app01", "db01:5432", schema.Observed, `{"processes": ["java"]}`)
	d = drift()
	assert.Empty(t, d.Undeclared)
	require.Len(t, d.Unmatched, 1)
	assert.Equal(t, "app01", d.Unmatched[0].From.Name)
	assert.Equal(t, "db01:5432", d.Unmatched[0].To.Name)
	assert.Equal(t, []string{"java"}, d.Unmatched[0].Values)
	var one api.EdgeDriftResult
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["shop-web"]+"/edge-drift", nil, &one)
	assert.Empty(t, one.Relationships[0].Unmatched, "only edges touching the CI asked about")
}
