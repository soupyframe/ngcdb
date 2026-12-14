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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Ingest and enrolment tokens: an enrolment token mints one
// ingest token per host, and an ingest token can send only its own source,
// scope and item types.
func TestIngestTokens(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "test", Source: "api"}
	for _, name := range []string{"server", "vm", "policy_doc"} {
		_, _, err := st.PutCIType(ctx, admin, schema.CIType{Name: name, IdentityKeys: []string{"fqdn"},
			AttributeSchema: json.RawMessage(`{"type":"object","properties":{"fqdn":{"type":"string"},"os":{"type":"string"}}}`)}, false)
		require.NoError(t, err)
	}

	// The store checks the shape of a grant.
	for _, bad := range []store.TokenSpec{
		{Name: "x", Scopes: []string{"enrol"}}, // no grant
		{Name: "x", Scopes: []string{"enrol", "read"}, Grant: &store.Grant{Source: "agent", Types: []string{"vm"}}}, // not alone
		{Name: "x", Scopes: []string{"read"}, Grant: &store.Grant{Source: "agent", Types: []string{"vm"}}},          // read has no grant
		{Name: "x", Scopes: []string{"ingest"}, Grant: &store.Grant{Source: "agent", Types: []string{"vm"}}},        // no scope
		{Name: "x", Scopes: []string{"enrol"}, Grant: &store.Grant{Source: "agent", Scope: map[string]string{"host": "a"}, Types: []string{"vm"}}},
		{Name: "x", Scopes: []string{"enrol"}, Grant: &store.Grant{Source: "Agent!", Types: []string{"vm"}}},
		{Name: "x", Scopes: []string{"enrol"}, Grant: &store.Grant{Source: "agent", Types: []string{"router"}}}, // no such type
		{Name: "x", Scopes: []string{"enrol"}, Grant: &store.Grant{Source: "agent"}},
	} {
		_, err := st.IssueToken(ctx, admin, bad)
		_, isProblem := schema.AsProblems(err)
		assert.True(t, isProblem, "%+v: %v", bad, err)
	}
	past := time.Now().Add(-time.Minute)
	_, err = st.IssueToken(ctx, admin, store.TokenSpec{Name: "x", ExpiresAt: &past})
	assert.ErrorContains(t, err, "future")

	soon := time.Now().Add(time.Hour)
	enrolSecret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm", "server", "vm"}}, ExpiresAt: &soon})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	call := func(method, path, tok string, body any) (int, []byte) {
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
		return resp.StatusCode, out
	}

	// Enrolment needs an enrolment token, and an enrolment token can do
	// nothing else.
	code, body := call("POST", "/api/enrol", token, map[string]string{"host": "app01.example.local"})
	assert.Equal(t, http.StatusForbidden, code, string(body))
	code, _ = call("GET", "/api/cis", enrolSecret, nil)
	assert.Equal(t, http.StatusForbidden, code)
	code, _ = call("POST", "/api/ingest/agent", enrolSecret, map[string]any{"mode": "delta", "items": []any{}})
	assert.Equal(t, http.StatusForbidden, code)
	code, body = call("POST", "/api/enrol", enrolSecret, map[string]string{"host": "app 01"})
	assert.Equal(t, http.StatusUnprocessableEntity, code, string(body))
	code, _ = call("POST", "/api/enrol", enrolSecret, map[string]any{"host": "a", "admin": true})
	assert.Equal(t, http.StatusBadRequest, code, "unknown fields are rejected")

	code, body = call("POST", "/api/enrol", enrolSecret, map[string]string{"host": "app01.example.local"})
	require.Equal(t, http.StatusCreated, code, string(body))
	var enrolled api.EnrolResponse
	require.NoError(t, json.Unmarshal(body, &enrolled))
	assert.Equal(t, "agent:app01.example.local", enrolled.Name)
	assert.Equal(t, store.Grant{Source: "agent", Scope: map[string]string{"host": "app01.example.local"}, Types: []string{"server", "vm"}}, enrolled.Grant)
	hostToken := enrolled.Token

	// Enrolling the same host again is refused while its token is active.
	code, body = call("POST", "/api/enrol", enrolSecret, map[string]string{"host": "app01.example.local"})
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, string(body), "revoke token")

	// The host token: its own source, scope and types only.
	item := func(typ string) map[string]any {
		return map[string]any{"type": typ, "identity": map[string]string{"fqdn": "app01.example.local"}, "observed": map[string]string{"os": "Rocky 9"}}
	}
	request := func(scope map[string]string, items ...map[string]any) map[string]any {
		return map[string]any{"mode": "snapshot", "scope": scope, "items": items}
	}
	own := map[string]string{"host": "app01.example.local"}
	for _, tc := range []struct {
		name, method, path string
		body               any
		want               int
	}{
		{"read the API", "GET", "/api/cis", nil, http.StatusForbidden},
		{"write the API", "POST", "/api/cis", map[string]any{"type": "vm", "name": "x"}, http.StatusForbidden},
		{"enrol", "POST", "/api/enrol", map[string]string{"host": "app02"}, http.StatusForbidden},
		{"another source", "POST", "/api/ingest/proxmox", request(own, item("vm")), http.StatusForbidden},
		{"another host's scope", "POST", "/api/ingest/agent", request(map[string]string{"host": "app02.example.local"}, item("vm")), http.StatusForbidden},
		{"a wider scope", "POST", "/api/ingest/agent", request(map[string]string{"host": "app01.example.local", "x": "y"}, item("vm")), http.StatusForbidden},
		{"another item type", "POST", "/api/ingest/agent", request(own, item("vm"), item("policy_doc")), http.StatusForbidden},
	} {
		code, body := call(tc.method, tc.path, hostToken, tc.body)
		assert.Equal(t, tc.want, code, "%s: %s", tc.name, body)
	}
	runs, err := st.ListIngestRuns(ctx, store.IngestRunFilter{})
	require.NoError(t, err)
	assert.Empty(t, runs, "a request outside the grant starts no run")

	code, body = call("POST", "/api/ingest/agent", hostToken, request(own, item("vm")))
	require.Equal(t, http.StatusOK, code, string(body))
	var resp struct {
		Counts struct{ Created int } `json:"counts"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	assert.Equal(t, 1, resp.Counts.Created)
	runs, err = st.ListIngestRuns(ctx, store.IngestRunFilter{Source: "agent"})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	// Write tokens can still send any source.
	code, body = call("POST", "/api/ingest/proxmox", token, request(map[string]string{"cluster": "pve-a"}, item("policy_doc")))
	assert.Equal(t, http.StatusOK, code, string(body))

	// Every token is in change_log, with its grant; the host's token was
	// issued by the enrolment token.
	toks, err := st.ListTokens(ctx, false)
	require.NoError(t, err)
	byName := map[string]store.TokenInfo{}
	for _, tk := range toks {
		byName[tk.Name] = tk
	}
	require.Contains(t, byName, "agent:app01.example.local")
	host := byName["agent:app01.example.local"]
	h, err := st.EntityHistory(ctx, store.EntityAPIToken, host.ID, 10)
	require.NoError(t, err)
	require.Len(t, h, 1)
	assert.Equal(t, "token:agent-enrol", h[0].Actor)
	assert.Equal(t, "enrol", h[0].Source)
	require.NotNil(t, byName["agent-enrol"].ExpiresAt)
	assert.Nil(t, byName["agent-enrol"].Grant.Scope)

	// Revoking the host's token is the kill switch, and frees the host to
	// enrol again.
	_, err = st.RevokeToken(ctx, admin, "agent:app01.example.local")
	require.NoError(t, err)
	code, _ = call("POST", "/api/ingest/agent", hostToken, request(own, item("vm")))
	assert.Equal(t, http.StatusUnauthorized, code)
	code, body = call("POST", "/api/enrol", enrolSecret, map[string]string{"host": "app01.example.local"})
	assert.Equal(t, http.StatusCreated, code, string(body))
}

// A host's token may not write a CI another host's token reports, whatever
// identity it sends, so one compromised host (or the enrolment secret) can't
// rewrite another's data. Revoking the other token frees the CI, as for a
// renamed host.
func TestHostTokenCannotWriteAnotherHostsCI(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "test", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "vm", IdentityKeys: []string{"fqdn"},
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{"fqdn":{"type":"string"},"os":{"type":"string"}}}`)}, false)
	require.NoError(t, err)
	soon := time.Now().Add(time.Hour)
	enrolSecret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm"}}, ExpiresAt: &soon})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	call := func(path, tok string, body any) (int, []byte) {
		t.Helper()
		b, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequest("POST", srv.URL+path, bytes.NewReader(b))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, out
	}
	enrol := func(host string) string {
		code, body := call("/api/enrol", enrolSecret, map[string]string{"host": host})
		require.Equal(t, http.StatusCreated, code, string(body))
		var e api.EnrolResponse
		require.NoError(t, json.Unmarshal(body, &e))
		return e.Token
	}
	type result struct {
		Counts struct{ Created, Updated, Failed int } `json:"counts"`
		Errors []struct{ Error string }               `json:"errors"`
	}
	send := func(tok, host, fqdn, os string) result {
		t.Helper()
		code, body := call("/api/ingest/agent", tok, map[string]any{"mode": "snapshot", "scope": map[string]string{"host": host},
			"items": []any{map[string]any{"type": "vm", "identity": map[string]string{"fqdn": fqdn}, "observed": map[string]string{"os": os}}}})
		require.Equal(t, http.StatusOK, code, string(body))
		var r result
		require.NoError(t, json.Unmarshal(body, &r))
		return r
	}
	osOf := func(fqdn string) string {
		t.Helper()
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: "vm", Name: fqdn})
		require.NoError(t, err)
		require.Len(t, cis, 1)
		c, err := st.GetCI(ctx, cis[0].ID)
		require.NoError(t, err)
		require.NotNil(t, c.Attributes["os"])
		var v string
		require.NoError(t, json.Unmarshal(c.Attributes["os"].Observed.Value, &v))
		return v
	}

	app01, app02 := enrol("app01.example.local"), enrol("app02.example.local")
	require.Equal(t, 1, send(app01, "app01.example.local", "app01.example.local", "Debian 12").Counts.Created)

	// app02's token claims to be app01: the item fails, app01 is untouched.
	r := send(app02, "app02.example.local", "app01.example.local", "Evil 1")
	assert.Equal(t, 1, r.Counts.Failed)
	require.Len(t, r.Errors, 1)
	assert.Contains(t, r.Errors[0].Error, "may not write it")
	assert.Equal(t, "Debian 12", osOf("app01.example.local"))

	// A write token (a trusted collector) is not limited this way.
	code, body := call("/api/ingest/agent", token, map[string]any{"mode": "delta",
		"items": []any{map[string]any{"type": "vm", "identity": map[string]string{"fqdn": "app01.example.local"}, "observed": map[string]string{"os": "Debian 13"}}}})
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, "Debian 13", osOf("app01.example.local"))

	// app01 renamed: once its old token is revoked, the new name takes the CI.
	_, err = st.RevokeToken(ctx, admin, "agent:app01.example.local")
	require.NoError(t, err)
	renamed := enrol("app01-new.example.local")
	assert.Equal(t, 1, send(renamed, "app01-new.example.local", "app01.example.local", "Debian 13.1").Counts.Updated)
	assert.Equal(t, "Debian 13.1", osOf("app01.example.local"))
}
