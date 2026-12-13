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

// TestUpstreamParts checks what a component is built from (GET
// /api/cis/{id}/upstream) and picking it with its parts on a change request:
// the service, its application, the VM that runs on, the server under that;
// not a sibling VM on the same server, and no ports.
func TestUpstreamParts(t *testing.T) {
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
	rel := func(typ, from, to string) {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: typ, FromCI: ids[from], ToCI: ids[to], Kind: schema.Intended}, false)
		require.NoError(t, err)
	}
	mk("server", "hv-01")
	mk("vm", "web01")
	mk("vm", "other-vm")
	mk("application", "shop-web")
	mk("service", "Web Shop")
	mk("endpoint", "shop-web:443")
	rel("runs_on", "web01", "hv-01")
	rel("runs_on", "other-vm", "hv-01")
	rel("deployed_on", "shop-web", "web01")
	rel("depends_on", "Web Shop", "shop-web")
	rel("listens_on", "shop-web:443", "web01")
	rel("exposed_by", "shop-web:443", "shop-web")

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	var up store.UpstreamResult
	c.ok(http.StatusOK, "GET", "/api/cis/"+ids["Web Shop"]+"/upstream", nil, &up)
	assert.Equal(t, "Web Shop", up.Start.Name)
	got := map[string]string{}
	for _, n := range up.CIs {
		require.NotNil(t, n.Via)
		got[n.CI.Name] = n.Via.CI
	}
	assert.Equal(t, map[string]string{
		"shop-web": ids["Web Shop"],
		"web01":    ids["shop-web"],
		"hv-01":    ids["web01"],
	}, got, "not the sibling VM, and not the port")
	c.ok(http.StatusOK, "GET", "/api/cis/"+ids["Web Shop"]+"/upstream?depth=1", nil, &up)
	require.Len(t, up.CIs, 1)
	code, _ := c.do("GET", "/api/cis/"+ids["Web Shop"]+"/upstream?around=all", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/cis/00000000-0000-4000-8000-000000000000/upstream", nil)
	assert.Equal(t, http.StatusNotFound, code)

	// Picked with its parts: each part names the component.
	svc, part := ids["Web Shop"], ids["shop-web"]
	var cr store.ChangeRequest
	c.ok(http.StatusCreated, "POST", "/api/change-requests", map[string]any{"title": "Upgrade Web Shop",
		"cis": []map[string]string{{"ci_id": svc, "outage": "outage"}, {"ci_id": part, "outage": "outage", "via": svc}}}, &cr)
	vias := map[string]string{}
	for _, x := range cr.CIs {
		vias[x.Name] = x.Via
	}
	assert.Equal(t, map[string]string{"Web Shop": "", "shop-web": svc}, vias)
	// The component must be on the change request too.
	code, b := c.do("PATCH", "/api/change-requests/"+cr.ID, map[string]any{"cis": []map[string]string{{"ci_id": part, "via": svc}}})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(b), "not another CI on this change request")
	// Dropping the via is a change in the history.
	c.ok(http.StatusOK, "PATCH", "/api/change-requests/"+cr.ID, map[string]any{
		"cis": []map[string]string{{"ci_id": svc, "outage": "outage"}, {"ci_id": part, "outage": "outage"}}}, &cr)
	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/change-requests/"+cr.ID+"/history", nil, &hist)
	require.Len(t, hist, 2)
	assert.Equal(t, "cis", hist[0].Diff[0].Field)
}
