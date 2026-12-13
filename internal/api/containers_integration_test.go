// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestContainerImpact enters the cases of docs/modelling.md "Containers":
// a host's failure reaches the services that need a container on it.
func TestContainerImpact(t *testing.T) {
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
	for _, x := range [][2]string{
		{"vm", "app01"}, {"vm", "app02"},
		{"container", "app01/shop"}, {"container", "app01/cache"}, {"container", "app01/unused"},
		{"container", "app01/api"}, {"container", "app02/api"},
		{"application", "orders-api"}, {"service", "Shop"}, {"service", "Orders"},
	} {
		var ci store.CI
		c.ok(http.StatusCreated, http.MethodPost, "/api/cis", map[string]any{"type": x[0], "name": x[1]}, &ci)
		ids[x[1]] = ci.ID
	}
	rel := func(from, typ, to string, kind schema.Kind, attrs map[string]any) {
		t.Helper()
		body := map[string]any{"type": typ, "from_ci": ids[from], "to_ci": ids[to], "kind": kind}
		if attrs != nil {
			body["attributes"] = attrs
		}
		c.ok(http.StatusCreated, http.MethodPost, "/api/relationships", body, nil)
	}
	for _, n := range []string{"app01/shop", "app01/cache", "app01/unused", "app01/api"} {
		rel(n, "container_on", "app01", schema.Observed, nil)
	}
	rel("app02/api", "container_on", "app02", schema.Observed, nil)
	full := map[string]any{"impact": "full"}
	rel("Shop", "depends_on", "app01/shop", schema.Intended, full)
	rel("Shop", "depends_on", "app01/cache", schema.Intended, nil)
	rel("orders-api", "deployed_on", "app01/api", schema.Intended, nil)
	rel("orders-api", "deployed_on", "app02/api", schema.Intended, nil)
	rel("Orders", "depends_on", "orders-api", schema.Intended, full)

	impact := func(query string) (map[string]string, map[string]string) {
		t.Helper()
		var res store.ImpactResult
		c.ok(http.StatusOK, http.MethodGet, "/api/impact?"+query, nil, &res)
		all, named := map[string]string{}, map[string]string{}
		for _, x := range res.Impacted {
			all[x.CI.Name] = x.Impact
		}
		for _, n := range res.Summary.Named {
			named[n.Name] = n.Impact
		}
		return all, named
	}

	// A container nothing needs is left out; one a service was reached
	// through is listed.
	all, named := impact("ci=" + ids["app01"])
	assert.Equal(t, map[string]string{"app01/shop": "full", "app01/api": "full", "orders-api": "degraded", "Shop": "full", "Orders": "degraded"}, without(all, "app01/cache"))
	assert.Equal(t, map[string]string{"Shop": "full", "Orders": "degraded"}, named, "what an alert's tags say")
	all, _ = impact("details=include&ci=" + ids["app01"])
	assert.Equal(t, "full", all["app01/unused"])

	all, _ = impact("ci=" + ids["app01/cache"])
	assert.Equal(t, map[string]string{"Shop": "degraded"}, all, "a soft dependency")

	// Both hosts: the component has no container left.
	_, named = impact("ci=" + ids["app01"] + "," + ids["app02"])
	assert.Equal(t, map[string]string{"Shop": "full", "Orders": "full"}, named)
}

// without is m less one key: which of two containers a service was reached
// through first is not part of the contract.
func without(m map[string]string, key string) map[string]string {
	delete(m, key)
	return m
}
