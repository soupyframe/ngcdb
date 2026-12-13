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

// TestClusterExamples enters the three worked examples of
// docs/modelling.md section 6 through the API, as intended CIs and edges
// with the infra pack, and checks impact: has_member is "redundant", so a
// cluster is degraded while some members remain and down once all are.
func TestClusterExamples(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, file, _, _ := runtime.Caller(0)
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
		t.Helper()
		var ci store.CI
		c.ok(http.StatusCreated, http.MethodPost, "/api/cis", map[string]any{"type": typ, "name": name, "owner": "team-" + typ, "intended": intended}, &ci)
		ids[name] = ci.ID
	}
	rel := func(from, typ, to string, kind schema.Kind) {
		t.Helper()
		c.ok(http.StatusCreated, http.MethodPost, "/api/relationships",
			map[string]any{"type": typ, "from_ci": ids[from], "to_ci": ids[to], "kind": kind}, nil)
	}
	impact := func(names ...string) map[string]string {
		t.Helper()
		var q []string
		for _, n := range names {
			q = append(q, ids[n])
		}
		var res store.ImpactResult
		c.ok(http.StatusOK, http.MethodGet, "/api/impact?ci="+strings.Join(q, ","), nil, &res)
		m := map[string]string{}
		for _, x := range res.Impacted {
			m[x.CI.Name] = x.Impact
		}
		return m
	}

	// An Always On availability group behind a listener.
	mk("server", "sql01", nil)
	mk("server", "sql02", nil)
	mk("application", "mssql@sql01", map[string]any{"product": "mssql"})
	mk("application", "mssql@sql02", map[string]any{"product": "mssql"})
	mk("cluster", "ag-prod", map[string]any{"product": "mssql-availability-group", "mode": "active_passive", "environment": "prod"})
	mk("vip", "ag-prod-listener", map[string]any{"address": "192.0.2.50", "dns_name": "ag-prod-listener.example.local", "ports": []int{1433}})
	mk("database", "orders-db", map[string]any{"product": "mssql", "db_name": "Orders"})
	mk("database", "analytics-db", map[string]any{"product": "mssql", "db_name": "Analytics"})
	mk("service", "orders", nil)
	mk("service", "analytics", nil)
	rel("mssql@sql01", "deployed_on", "sql01", schema.Intended)
	rel("mssql@sql02", "deployed_on", "sql02", schema.Intended)
	rel("ag-prod", "has_member", "mssql@sql01", schema.Intended)
	rel("ag-prod", "has_member", "mssql@sql02", schema.Intended)
	rel("ag-prod-listener", "fronts", "ag-prod", schema.Intended)
	rel("ag-prod-listener", "held_by", "sql01", schema.Observed)
	rel("orders-db", "hosted_in", "ag-prod", schema.Intended)
	rel("analytics-db", "hosted_in", "ag-prod", schema.Intended)
	// orders can't run without its database: impact full on that one
	// edge (x-ngcdb-impact-mode). analytics keeps the type's degraded.
	c.ok(http.StatusCreated, http.MethodPost, "/api/relationships", map[string]any{"type": "depends_on",
		"from_ci": ids["orders"], "to_ci": ids["orders-db"], "kind": "intended", "attributes": map[string]any{"impact": "full"}}, nil)
	rel("analytics", "depends_on", "analytics-db", schema.Intended)
	c.ok(http.StatusUnprocessableEntity, http.MethodPost, "/api/relationships", map[string]any{"type": "depends_on",
		"from_ci": ids["analytics"], "to_ci": ids["orders-db"], "kind": "intended", "attributes": map[string]any{"impact": "sometimes"}}, nil)

	assert.Equal(t, map[string]string{"orders": "full"}, impact("orders-db"),
		"a change to one database takes down the service that can't run without it, and only that one")
	assert.Equal(t, map[string]string{"analytics": "degraded"}, impact("analytics-db"))
	assert.Equal(t, map[string]string{
		"mssql@sql01": "full", "ag-prod": "degraded", "ag-prod-listener": "degraded",
		"orders-db": "degraded", "analytics-db": "degraded", "orders": "degraded", "analytics": "degraded",
	}, impact("sql01"), "one node: its instance down, the rest running on the other replica; held_by carries nothing")
	assert.Equal(t, map[string]string{
		"mssql@sql01": "full", "mssql@sql02": "full", "ag-prod": "full", "ag-prod-listener": "full",
		"orders-db": "full", "analytics-db": "full", "orders": "full", "analytics": "degraded",
	}, impact("sql01", "sql02"), "both nodes: the group and its databases are down, and so is the service that needs its database")

	// The listener is found by its address, like any IP attribute.
	var res struct {
		CIs []struct {
			Name string `json:"name"`
		} `json:"cis"`
	}
	c.ok(http.StatusOK, http.MethodGet, "/api/resolve?ip=192.0.2.50", nil, &res)
	require.Len(t, res.CIs, 1)
	assert.Equal(t, "ag-prod-listener", res.CIs[0].Name)

	// A failover cluster instance: the instance runs on the cluster.
	mk("server", "fc01", nil)
	mk("server", "fc02", nil)
	mk("cluster", "fci-prod", map[string]any{"product": "windows-failover-cluster", "mode": "active_passive"})
	mk("application", "mssql-prod", map[string]any{"product": "mssql"})
	mk("vip", "mssql-prod-name", map[string]any{"address": "192.0.2.60"})
	mk("database", "billing-db", nil)
	rel("fci-prod", "has_member", "fc01", schema.Intended)
	rel("fci-prod", "has_member", "fc02", schema.Intended)
	rel("mssql-prod", "deployed_on", "fci-prod", schema.Intended)
	rel("mssql-prod-name", "fronts", "mssql-prod", schema.Intended)
	rel("billing-db", "hosted_in", "mssql-prod", schema.Intended)
	assert.Equal(t, map[string]string{"fci-prod": "degraded", "mssql-prod": "degraded", "mssql-prod-name": "degraded", "billing-db": "degraded"},
		impact("fc01"))
	assert.Equal(t, map[string]string{"fci-prod": "full", "mssql-prod": "full", "mssql-prod-name": "full", "billing-db": "full"},
		impact("fc01", "fc02"))

	// haproxy with keepalived: Web Shop. One application per deployment,
	// deployed_on both nodes, with the address fronting it; no cluster and no
	// per-node CIs. The web app can't take orders without the payment API.
	for _, n := range []string{"lb-s01", "lb-s02", "web01", "web02"} {
		mk("vm", n, nil)
	}
	mk("server", "pay01", nil)
	mk("application", "haproxy-shop", map[string]any{"product": "haproxy"})
	mk("application", "shop-web", nil)
	mk("application", "payment-api", nil)
	mk("vip", "shop-listener", map[string]any{"address": "192.0.2.90", "dns_name": "shop.example.com", "ports": []int{443}})
	mk("service", "Web Shop", nil)
	rel("haproxy-shop", "deployed_on", "lb-s01", schema.Intended)
	rel("haproxy-shop", "deployed_on", "lb-s02", schema.Intended)
	rel("shop-web", "deployed_on", "web01", schema.Intended)
	rel("shop-web", "deployed_on", "web02", schema.Intended)
	rel("payment-api", "deployed_on", "pay01", schema.Intended)
	rel("shop-listener", "fronts", "haproxy-shop", schema.Intended)
	rel("shop-listener", "routes_to", "shop-web", schema.Intended)
	rel("shop-listener", "held_by", "lb-s01", schema.Observed)
	full := func(from, to string) {
		t.Helper()
		c.ok(http.StatusCreated, http.MethodPost, "/api/relationships", map[string]any{"type": "depends_on",
			"from_ci": ids[from], "to_ci": ids[to], "kind": "intended", "attributes": map[string]any{"impact": "full"}}, nil)
	}
	full("Web Shop", "shop-listener")
	full("shop-web", "payment-api")
	assert.Equal(t, map[string]string{"haproxy-shop": "degraded", "shop-listener": "degraded", "Web Shop": "degraded"}, impact("lb-s01"),
		"one node: the other takes the address")
	assert.Equal(t, map[string]string{"haproxy-shop": "full", "shop-listener": "full", "Web Shop": "full"}, impact("lb-s01", "lb-s02"))
	assert.Equal(t, map[string]string{"shop-web": "degraded", "shop-listener": "degraded", "Web Shop": "degraded"}, impact("web01"))
	assert.Equal(t, map[string]string{"payment-api": "full", "shop-web": "full", "shop-listener": "full", "Web Shop": "full"},
		impact("pay01"), "the payment API is the single point of failure")

	// Cardinality: a database lives in one place, a VIP fronts one thing.
	code, body := c.do(http.MethodPost, "/api/relationships",
		map[string]any{"type": "hosted_in", "from_ci": ids["orders-db"], "to_ci": ids["mssql-prod"]})
	assert.Equal(t, http.StatusConflict, code, string(body))
	code, body = c.do(http.MethodPost, "/api/relationships",
		map[string]any{"type": "fronts", "from_ci": ids["shop-listener"], "to_ci": ids["shop-web"]})
	assert.Equal(t, http.StatusConflict, code, string(body))
}
