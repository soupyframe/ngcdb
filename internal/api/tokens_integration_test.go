// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Tokens managed over the API: only an admin token may, the
// secret is shown once, and the last admin token can't be revoked.
func TestTokenAPI(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	sys := store.Actor{Name: "test", Source: "api"}
	_, _, err = st.PutCIType(ctx, sys, schema.CIType{Name: "vm",
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	call := func(method, path, tok string, body any) (int, http.Header, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, out
	}
	create := func(tok string, body map[string]any) api.TokenCreated {
		t.Helper()
		code, h, out := call("POST", "/api/tokens", tok, body)
		require.Equal(t, http.StatusCreated, code, string(out))
		assert.Equal(t, "no-store", h.Get("Cache-Control"))
		var c api.TokenCreated
		require.NoError(t, json.Unmarshal(out, &c))
		require.True(t, strings.HasPrefix(c.Secret, store.TokenPrefix))
		return c
	}
	soon := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

	// The bootstrap token of a new deployment is an admin.
	code, _, out := call("GET", "/api/me", token, nil)
	require.Equal(t, http.StatusOK, code)
	var me store.Token
	require.NoError(t, json.Unmarshal(out, &me))
	assert.Equal(t, "admin", me.Name)
	assert.Equal(t, []string{"read", "write", "admin"}, me.Scopes)

	writer := create(token, map[string]any{"name": " alice ", "scopes": []string{"read", "write"}, "expires_at": soon, "source": "ui"})
	assert.Equal(t, "alice", writer.Name)
	assert.True(t, soon.Equal(*writer.ExpiresAt))
	assert.Nil(t, writer.LastUsedAt)
	enrol := create(token, map[string]any{"name": "agent-enrol", "scopes": []string{"enrol"}, "grant": map[string]any{"source": "agent", "types": []string{"vm"}}})
	assert.Equal(t, &store.Grant{Source: "agent", Types: []string{"vm"}}, enrol.Grant)

	// Neither a write token nor a narrow one manages tokens, reads included.
	for _, tok := range []string{writer.Secret, enrol.Secret} {
		for _, c := range [][2]string{{"GET", "/api/tokens"}, {"POST", "/api/tokens"}, {"GET", "/api/tokens/" + writer.ID},
			{"GET", "/api/tokens/" + writer.ID + "/history"}, {"DELETE", "/api/tokens/" + writer.ID}} {
			code, _, out := call(c[0], c[1], tok, map[string]any{"name": "x", "scopes": []string{"admin"}, "expires_at": soon})
			assert.Equal(t, http.StatusForbidden, code, c)
			assert.Contains(t, string(out), "admin", c)
		}
		code, _, _ := call("GET", "/api/me", tok, nil)
		assert.Equal(t, http.StatusOK, code)
	}
	code, _, _ = call("GET", "/api/me", "ngcdb_wrong", nil)
	assert.Equal(t, http.StatusUnauthorized, code)

	// Refused requests.
	for want, body := range map[string]map[string]any{
		"scopes: at least one":         {"name": "x"},
		"must expire":                  {"name": "x", "scopes": []string{"admin"}},
		"name: required":               {"name": "  ", "scopes": []string{"read"}},
		"printable":                    {"name": "a\nb", "scopes": []string{"read"}},
		"unknown scope":                {"name": "x", "scopes": []string{"root"}},
		"only scope":                   {"name": "x", "scopes": []string{"admin", "ingest"}, "expires_at": soon},
		"no CI type named router":      {"name": "x", "scopes": []string{"enrol"}, "grant": map[string]any{"source": "agent", "types": []string{"router"}}},
		"expiry must be in the future": {"name": "x", "scopes": []string{"read"}, "expires_at": time.Now().Add(-time.Hour)},
	} {
		code, _, out := call("POST", "/api/tokens", token, body)
		assert.Equal(t, http.StatusUnprocessableEntity, code, want)
		assert.Contains(t, string(out), want)
	}
	code, _, _ = call("POST", "/api/tokens", token, map[string]any{"name": "x", "scopes": []string{"read"}, "secret": "chosen-by-the-caller-123"})
	assert.Equal(t, http.StatusBadRequest, code, "a caller can't choose the secret")
	code, _, _ = call("POST", "/api/tokens", token, map[string]any{"name": "alice", "scopes": []string{"read"}})
	assert.Equal(t, http.StatusConflict, code)
	code, _, _ = call("GET", "/api/tokens?nope=1", token, nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _, _ = call("GET", "/api/tokens?revoked=maybe", token, nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Revoking stops the token at once; its row and history stay, the
	// secret is in neither.
	code, _, out = call("DELETE", "/api/tokens/"+writer.ID+"?source=ui", token, nil)
	require.Equal(t, http.StatusOK, code, string(out))
	code, _, _ = call("GET", "/api/me", writer.Secret, nil)
	assert.Equal(t, http.StatusUnauthorized, code)
	code, _, _ = call("DELETE", "/api/tokens/"+writer.ID, token, nil)
	assert.Equal(t, http.StatusNotFound, code, "already revoked")
	_, _, out = call("GET", "/api/tokens", token, nil)
	assert.NotContains(t, string(out), "alice")
	_, _, out = call("GET", "/api/tokens?revoked=true", token, nil)
	assert.Contains(t, string(out), "alice")
	assert.NotContains(t, string(out), writer.Secret)
	_, _, out = call("GET", "/api/tokens/"+writer.ID, token, nil)
	assert.Contains(t, string(out), "revoked_at")
	_, _, out = call("GET", "/api/tokens/"+writer.ID+"/history", token, nil)
	var h []store.Change
	require.NoError(t, json.Unmarshal(out, &h))
	require.Len(t, h, 2)
	for _, c := range h {
		assert.Equal(t, "token:admin", c.Actor)
		assert.Equal(t, "ui", c.Source)
	}
	assert.NotContains(t, string(out), writer.Secret)

	// The last active admin token stays; an expired one doesn't count.
	code, _, out = call("DELETE", "/api/tokens/"+me.ID, token, nil)
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, string(out), "last active admin")
	second := create(token, map[string]any{"name": "bob", "scopes": []string{"admin"}, "expires_at": time.Now().Add(1500 * time.Millisecond)})
	time.Sleep(1600 * time.Millisecond)
	code, _, _ = call("DELETE", "/api/tokens/"+me.ID, token, nil)
	assert.Equal(t, http.StatusConflict, code)
	code, _, _ = call("DELETE", "/api/tokens/"+second.ID, token, nil)
	assert.Equal(t, http.StatusOK, code, "an expired admin token can be revoked")
}
