// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// /api/v1 is the contract and /api a permanent alias (docs/api-contract.md):
// the same handlers and auth rules answer both, and Location names v1.
func TestAPIVersionPrefix(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	reader, err := st.IssueToken(ctx, store.Actor{Name: "t", Source: "api"}, store.TokenSpec{Name: "reader", Scopes: []string{store.ScopeRead}})
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)

	call := func(method, path, tok, body string) (int, http.Header, string) {
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, string(b)
	}

	code, _, body := call("POST", "/api/v1/types", token, `{"name":"vm","attribute_schema":{"type":"object"}}`)
	require.Equal(t, http.StatusCreated, code, body)

	code, hdr, body := call("POST", "/api/v1/cis", token, `{"type":"vm","name":"app01"}`)
	require.Equal(t, http.StatusCreated, code, body)
	var ci struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(body), &ci))
	assert.Equal(t, "/api/v1/cis/"+ci.ID, hdr.Get("Location"))

	_, _, v1 := call("GET", "/api/v1/cis/"+ci.ID, token, "")
	_, _, alias := call("GET", "/api/cis/"+ci.ID, token, "")
	assert.JSONEq(t, alias, v1)

	code, _, _ = call("GET", "/api/v1/cis", "", "")
	assert.Equal(t, http.StatusUnauthorized, code, "no token")
	code, _, _ = call("PATCH", "/api/v1/cis/"+ci.ID, reader, `{"owner":"ops"}`)
	assert.Equal(t, http.StatusForbidden, code, "read scope can't write through v1 either")
	code, _, _ = call("GET", "/api/v2/cis", token, "")
	assert.Equal(t, http.StatusNotFound, code)

	code, _, body = call("GET", "/api/v1/me", reader, "")
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"reader"`)
}
