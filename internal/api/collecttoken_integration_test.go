// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// A collector's token sends its source for every scope it reads, and that
// source's prefixes. It can't touch what people set: a config context or an
// intended value reaches every host through Ansible.
func TestCollectToken(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	a := store.Actor{Name: "test", Source: "api"}
	for _, typ := range []string{"vm", "server"} {
		_, _, err = st.PutCIType(ctx, a, schema.CIType{Name: typ, IdentityKeys: []string{"fqdn"},
			AttributeSchema: json.RawMessage(`{"type":"object","properties":{"fqdn":{"type":"string"}}}`)}, false)
		require.NoError(t, err)
	}
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	admin := client{t: t, url: srv.URL}

	type obj = map[string]any
	create := func(body obj) string {
		t.Helper()
		var made api.TokenCreated
		admin.ok(http.StatusCreated, "POST", "/api/tokens", body, &made)
		assert.Equal(t, []string{store.ScopeCollect}, made.Scopes)
		return made.Secret
	}
	do := func(secret, method, path string, body any) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(out)
	}
	snapshot := func(cluster, typ, fqdn string) obj {
		return obj{"mode": "snapshot", "scope": obj{"cluster": cluster},
			"items": []obj{{"type": typ, "name": fqdn, "identity": obj{"fqdn": fqdn}}}}
	}

	all := create(obj{"name": "collect-proxmox", "scopes": []string{"collect"}, "grant": obj{"source": "proxmox"}})
	for _, cluster := range []string{"pve-a", "pve-b"} {
		code, body := do(all, "POST", "/api/ingest/proxmox", snapshot(cluster, "vm", cluster+"-app01.example.local"))
		assert.Equal(t, http.StatusOK, code, body)
	}
	code, body := do(all, "PUT", "/api/managed-prefixes/proxmox", obj{"scope": obj{"cluster": "pve-a"}, "prefixes": []any{}})
	assert.Equal(t, http.StatusOK, code, body)
	code, _ = do(all, "GET", "/api/me", nil)
	assert.Equal(t, http.StatusOK, code)

	var cis []store.CI
	admin.ok(http.StatusOK, "GET", "/api/cis?type=vm", nil, &cis)
	require.Len(t, cis, 2)
	ci := "/api/cis/" + cis[0].ID
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/config-contexts/base", obj{"scope_kind": "global", "data": obj{"ansible_connection": "local"}}},
		{"POST", ci + "/attributes", obj{"kind": "intended", "values": obj{"fqdn": "x.example.local"}}},
		{"PATCH", ci, obj{"owner": "someone"}},
		{"DELETE", ci, nil},
		{"PUT", "/api/types/vm", obj{"attribute_schema": obj{"type": "object"}}},
		{"PUT", "/api/policies/p", obj{"require": []string{"observed.fqdn:exists"}}},
		{"POST", "/api/tokens", obj{"name": "x", "scopes": []string{"read"}}},
		{"POST", "/api/enrol", obj{"host": "app01"}},
		{"GET", ci, nil},
		{"GET", "/api/inventory", nil},
		{"GET", "/api/config-contexts", nil},
		{"POST", "/api/ingest/agent", snapshot("pve-a", "vm", "a.example.local")},
		{"PUT", "/api/managed-prefixes/azure", obj{"scope": obj{"subscription": "s"}, "prefixes": []any{}}},
	} {
		code, body := do(all, r.method, r.path, r.body)
		assert.Equal(t, http.StatusForbidden, code, "%s %s: %s", r.method, r.path, body)
	}

	// With item types it sends only those.
	vms := create(obj{"name": "collect-vms", "scopes": []string{"collect"}, "grant": obj{"source": "other", "types": []string{"vm"}}})
	code, body = do(vms, "POST", "/api/ingest/other", snapshot("c", "vm", "b.example.local"))
	assert.Equal(t, http.StatusOK, code, body)
	code, body = do(vms, "POST", "/api/ingest/other", snapshot("c", "server", "hv-01.example.local"))
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, `may not send items of type`)

	// A collector that sends several sources lists them.
	two := create(obj{"name": "collect-two", "scopes": []string{"collect"},
		"grant": obj{"source": "pve", "more_sources": []string{"pve-backup", "pve"}}})
	for src, want := range map[string]int{"pve": http.StatusOK, "pve-backup": http.StatusOK, "pve-other": http.StatusForbidden} {
		code, body = do(two, "POST", "/api/ingest/"+src, snapshot("c", "vm", "c.example.local"))
		assert.Equal(t, want, code, body)
	}
	var me store.Token
	code, body = do(two, "GET", "/api/me", nil)
	require.Equal(t, http.StatusOK, code)
	require.NoError(t, json.Unmarshal([]byte(body), &me))
	assert.Equal(t, []string{"pve", "pve-backup"}, me.Grant.Sources())

	// It doesn't get around a host's own token.
	agent, err := st.IssueToken(ctx, a, store.TokenSpec{Name: "agent:db01", Scopes: []string{store.ScopeIngest},
		Grant: &store.Grant{Source: "agent", Scope: map[string]string{"host": "db01"}, Types: []string{"vm"}}})
	require.NoError(t, err)
	host := obj{"mode": "snapshot", "scope": obj{"host": "db01"},
		"items": []obj{{"type": "vm", "name": "db01", "identity": obj{"fqdn": "db01.example.local"}}}}
	code, body = do(agent, "POST", "/api/ingest/agent", host)
	require.Equal(t, http.StatusOK, code, body)
	agents := create(obj{"name": "collect-agent", "scopes": []string{"collect"}, "grant": obj{"source": "agent"}})
	code, body = do(agents, "POST", "/api/ingest/agent", snapshot("c", "vm", "db01.example.local"))
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"failed": 1`)

	for want, body := range map[string]obj{
		"needs a source":            {"name": "x", "scopes": []string{"collect"}},
		"any scope of its source":   {"name": "x", "scopes": []string{"collect"}, "grant": obj{"source": "s", "scope": obj{"a": "b"}}},
		"has one source":            {"name": "x", "scopes": []string{"report"}, "grant": obj{"source": "s", "more_sources": []string{"t"}}},
		"no CI type named router":   {"name": "x", "scopes": []string{"collect"}, "grant": obj{"source": "s", "types": []string{"router"}}},
		"must be a token's only sc": {"name": "x", "scopes": []string{"read", "collect"}, "grant": obj{"source": "s"}},
	} {
		code, out := admin.do("POST", "/api/tokens", body)
		assert.Equal(t, http.StatusUnprocessableEntity, code)
		assert.Contains(t, string(out), want)
	}
}
