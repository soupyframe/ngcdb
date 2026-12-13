// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// GET /api/cis?count=true answers how many CIs match, by type and status,
// with every filter the list takes, so an assistant need not page through
// CIs to count them.
func TestCountCIs(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "test", Source: "api"}
	for _, ty := range []string{"vm", "server"} {
		_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: ty,
			AttributeSchema: json.RawMessage(`{"type":"object","properties":{"environment":{"type":"string"}}}`)}, false)
		require.NoError(t, err)
	}
	env := func(e string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"environment": json.RawMessage(`"` + e + `"`)}
	}
	var app03 store.CI
	for _, c := range []store.NewCI{
		{Type: "vm", Name: "app01", Intended: env("prod")},
		{Type: "vm", Name: "app02", Intended: env("prod")},
		{Type: "vm", Name: "app03", Intended: env("test")},
		{Type: "server", Name: "hv-01", Intended: env("prod")},
	} {
		ci, err := st.CreateCI(ctx, admin, c)
		require.NoError(t, err)
		if ci.Name == "app03" {
			app03 = ci
		}
	}
	stale := "stale"
	_, err = st.UpdateCI(ctx, admin, app03.ID, store.CIPatch{Status: &stale})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	get := func(query string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/cis?"+query, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, out
	}
	count := func(query string) store.CICounts {
		t.Helper()
		code, body := get(query)
		require.Equal(t, http.StatusOK, code, string(body))
		var c store.CICounts
		require.NoError(t, json.Unmarshal(body, &c), string(body))
		return c
	}

	assert.Equal(t, store.CICounts{Total: 4, ByType: map[string]int{"vm": 3, "server": 1},
		ByStatus: map[string]int{"active": 3, "stale": 1}}, count("count=true"))
	assert.Equal(t, store.CICounts{Total: 2, ByType: map[string]int{"vm": 2}, ByStatus: map[string]int{"active": 2}},
		count("count=true&type=vm&status=active"))
	// An attribute filter counts through the same matching as the list.
	assert.Equal(t, store.CICounts{Total: 3, ByType: map[string]int{"vm": 2, "server": 1}, ByStatus: map[string]int{"active": 3}},
		count("count=true&filter="+url.QueryEscape("intended.environment:eq:prod")))
	assert.Equal(t, store.CICounts{Total: 0, ByType: map[string]int{}, ByStatus: map[string]int{}},
		count("count=true&type=vm&filter="+url.QueryEscape("intended.environment:eq:dev")))

	// count=false is the list.
	code, body := get("count=false&type=server")
	require.Equal(t, http.StatusOK, code, string(body))
	var list []store.CI
	require.NoError(t, json.Unmarshal(body, &list))
	assert.Len(t, list, 1)

	code, body = get("count=yes")
	assert.Equal(t, http.StatusBadRequest, code, string(body))
}
