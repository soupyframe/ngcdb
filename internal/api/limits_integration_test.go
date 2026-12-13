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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Per-token limits: every token has a request rate, host tokens a lower
// one and a smaller body cap, each token counted on its own.
func TestTokenLimits(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "test", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "vm", IdentityKeys: []string{"fqdn"},
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{"fqdn":{"type":"string"}}}`)}, false)
	require.NoError(t, err)
	soon := time.Now().Add(time.Hour)
	enrol, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm"}}, ExpiresAt: &soon})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil, api.WithLimits(api.Limits{PerMinute: 5, HostPerMinute: 3, HostMaxBody: 1024})))
	t.Cleanup(srv.Close)
	var answer []byte
	call := func(method, path, tok, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		answer, err = io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp
	}
	require.Equal(t, http.StatusCreated, call("POST", "/api/enrol", enrol, `{"host":"app01"}`).StatusCode, string(answer))
	var enrolled struct{ Token string }
	require.NoError(t, json.Unmarshal(answer, &enrolled))
	host := enrolled.Token

	big := `{"mode":"snapshot","scope":{"host":"app01"},"items":[{"type":"vm","identity":{"fqdn":"` + strings.Repeat("a", 2048) + `"}}]}`
	assert.Equal(t, http.StatusRequestEntityTooLarge, call("POST", "/api/ingest/agent", host, big).StatusCode,
		"a host token's body is capped")
	assert.Equal(t, http.StatusOK, call("GET", "/api/me", host, "").StatusCode)
	assert.Equal(t, http.StatusOK, call("GET", "/api/me", host, "").StatusCode)
	resp := call("GET", "/api/me", host, "")
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "the fourth request in a minute")
	assert.NotEmpty(t, resp.Header.Get("Retry-After"))

	for range 5 {
		require.Equal(t, http.StatusOK, call("GET", "/api/me", token, "").StatusCode, "the admin token counts on its own")
	}
	assert.Equal(t, http.StatusTooManyRequests, call("GET", "/api/me", token, "").StatusCode)
	assert.Equal(t, http.StatusUnauthorized, call("GET", "/api/me", "ngcdb_nope", "").StatusCode,
		"an unknown token is refused, not counted")
}
