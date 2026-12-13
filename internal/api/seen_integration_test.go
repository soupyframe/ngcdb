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
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Agent coverage: seen.<source> filters compare when a source
// last reported a CI, in GET /api/cis and in policies, so "every vm
// Proxmox sees has the agent" is a policy.
func TestSeenFilter(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "test", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "vm", IdentityKeys: []string{"fqdn"},
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{"fqdn":{"type":"string"},"os":{"type":"string"}}}`)}, false)
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	call := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, out
	}
	item := func(fqdn string) map[string]any {
		return map[string]any{"type": "vm", "name": fqdn, "identity": map[string]string{"fqdn": fqdn}}
	}
	ingest := func(source string, scope map[string]string, fqdns ...string) {
		t.Helper()
		var items []map[string]any
		for _, f := range fqdns {
			items = append(items, item(f))
		}
		code, body := call("POST", "/api/ingest/"+source, map[string]any{"mode": "snapshot", "scope": scope, "items": items})
		require.Equal(t, http.StatusOK, code, string(body))
	}
	// Proxmox sees three VMs; the agent runs on one, in its own scope per host.
	ingest("proxmox", map[string]string{"cluster": "pve1"}, "app01.example.local", "app02.example.local", "app03.example.local")
	ingest("agent", map[string]string{"host": "app01.example.local"}, "app01.example.local")

	names := func(filters ...string) []string {
		t.Helper()
		q := url.Values{"type": {"vm"}, "filter": filters}
		code, body := call("GET", "/api/cis?"+q.Encode(), nil)
		require.Equal(t, http.StatusOK, code, string(body))
		var cis []store.CI
		require.NoError(t, json.Unmarshal(body, &cis))
		out := []string{}
		for _, c := range cis {
			out = append(out, c.Name)
		}
		return out
	}
	assert.Equal(t, []string{"app01.example.local"}, names("seen.agent:ge:now-24h"))
	assert.Equal(t, []string{"app02.example.local", "app03.example.local"}, names("seen.proxmox:ge:now-1h", "seen.agent:missing"))
	assert.Equal(t, []string{}, names("seen.agent:lt:now-24h"))
	code, body := call("GET", "/api/cis?filter="+url.QueryEscape("seen.agent:eq:now"), nil)
	assert.Equal(t, http.StatusBadRequest, code, string(body))

	// As a policy: covers what Proxmox reports, requires the agent.
	pol := map[string]any{"description": "every vm Proxmox sees runs the agent", "type": "vm",
		"selector": []string{"seen.proxmox:ge:now-24h"}, "require": []string{"seen.agent:ge:now-24h"}}
	code, body = call("PUT", "/api/policies/agent-coverage", pol)
	require.Contains(t, []int{http.StatusOK, http.StatusCreated}, code, string(body))
	code, body = call("GET", "/api/compliance?policy=agent-coverage", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var all struct{ Policies []store.PolicyResult }
	require.NoError(t, json.Unmarshal(body, &all))
	res := all.Policies
	require.Len(t, res, 1)
	assert.Equal(t, 3, res[0].Checked)
	assert.Equal(t, 1, res[0].Passed)
	require.Len(t, res[0].Failures, 2)
	assert.Equal(t, "app02.example.local", res[0].Failures[0].CI.Name)
	assert.JSONEq(t, `[{"require":"seen.agent:ge:now-24h","value":null}]`, mustMarshal(t, res[0].Failures[0].Failed))

	// One CI's compliance loads its sightings too.
	cis, err := st.QueryCIs(ctx, store.CIQuery{CIFilter: store.CIFilter{Type: "vm", Name: "app01.example.local"}})
	require.NoError(t, err)
	require.Len(t, cis, 1)
	code, body = call("GET", "/api/cis/"+cis[0].ID+"/compliance", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var mine struct{ Policies []store.CICompliance }
	require.NoError(t, json.Unmarshal(body, &mine))
	one := mine.Policies
	require.Len(t, one, 1)
	assert.True(t, one[0].Compliant)

	// A bad time in a seen filter is refused like any other filter.
	pol["require"] = []string{"seen.agent:ge:yesterday"}
	code, body = call("PUT", "/api/policies/agent-coverage", pol)
	assert.Equal(t, http.StatusUnprocessableEntity, code, string(body))
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
