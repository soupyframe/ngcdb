// SPDX-License-Identifier: AGPL-3.0-only

package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAPI answers like ngcdb's REST API and records every request.
type fakeAPI struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []string
	// answers maps a path to its status and body (default 200 and []).
	answers map[string]answer
}

type answer struct {
	status int
	body   string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.bodies = append(f.bodies, string(body))
	f.mu.Unlock()
	a, ok := f.answers[r.Method+" "+r.URL.Path]
	if !ok {
		a, ok = f.answers[r.URL.Path]
	}
	if !ok {
		a = answer{http.StatusOK, `[]`}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

func (f *fakeAPI) last() *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

// lastBody is the body of the last request, decoded.
func (f *fakeAPI) lastBody(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &m))
	return m
}

// connect starts the MCP server with the read tools over in-memory
// transports against a fake API. answers are keyed by path, or by method
// and path ("POST /api/v1/cis").
func connect(t *testing.T, answers map[string]answer) (*mcp.ClientSession, *fakeAPI) {
	t.Helper()
	return connectWith(t, answers, Options{})
}

// connectWith is connect with options.
func connectWith(t *testing.T, answers map[string]answer, opts Options) (*mcp.ClientSession, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{answers: answers}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	c := &Client{base: srv.URL, token: "ngcdb_test_token_not_secret", http: srv.Client()}
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := NewServer(c, opts).Connect(ctx, st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs, api
}

// call runs a tool and returns its text and whether it is an error.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.Len(t, res.Content, 1)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return text.Text, res.IsError
}

func TestToolsAreReadOnly(t *testing.T) {
	cs, _ := connect(t, nil)
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		require.NotNil(t, tool.Annotations, tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
		assert.NotEmpty(t, tool.Description, tool.Name)
	}
	for _, want := range []string{"describe_types", "find_cis", "get_ci", "impact", "path", "changes_near", "compliance", "find_packages", "resolve_ip", "edge_drift", "audit_log"} {
		assert.Contains(t, names, want)
	}
}

func TestEveryToolOnlyGets(t *testing.T) {
	cs, api := connect(t, map[string]answer{"/api/v1/types": {200, `[]`}, "/api/v1/relationship-types": {200, `[]`}})
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	id := "00000000-0000-4000-8000-000000000001"
	for _, tool := range res.Tools {
		args := map[string]any{}
		var sch struct {
			Required []string `json:"required"`
		}
		raw, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &sch))
		for _, k := range sch.Required {
			switch k {
			case "ci":
				args[k] = []string{id}
			case "ip":
				args[k] = "192.0.2.10"
			case "bits":
				args[k] = 26
			default:
				args[k] = id
			}
		}
		api.mu.Lock()
		before := len(api.reqs)
		api.mu.Unlock()
		text, isErr := call(t, cs, tool.Name, args)
		api.mu.Lock()
		assert.Greater(t, len(api.reqs), before, "%s asked the API nothing: %s", tool.Name, text)
		api.mu.Unlock()
		assert.False(t, isErr, "%s: %s", tool.Name, text)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	for _, r := range api.reqs {
		assert.Equal(t, http.MethodGet, r.Method, r.URL.String())
		assert.Equal(t, "Bearer ngcdb_test_token_not_secret", r.Header.Get("Authorization"))
	}
}

func TestFindCIsCompact(t *testing.T) {
	cs, api := connect(t, map[string]answer{"/api/v1/cis": {200, `[{
		"id": "00000000-0000-4000-8000-000000000001", "type": "vm", "name": "app01", "status": "active",
		"owner": "", "tags": [], "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z",
		"attributes": {
			"environment": {"intended": {"value": "prod", "source": "api", "updated_at": "2026-11-01T00:00:00Z"},
			                "observed": {"value": "test", "source": "agent", "updated_at": "2026-11-01T00:00:00Z"}},
			"vcpus": {"observed": {"value": 4, "source": "proxmox", "updated_at": "2026-11-01T00:00:00Z"},
			          "other_sources": [{"kind": "observed", "value": 2, "source": "agent", "updated_at": "2026-11-01T00:00:00Z"}]}
		},
		"drift": [{"key": "environment", "observed_key": "environment", "intended": "prod", "observed": "test"}]
	}]`}})
	text, isErr := call(t, cs, "find_cis", map[string]any{
		"type": "vm", "filter": []string{"observed.os:contains:Debian", "rel.runs_on:missing"}, "drift": true, "match": "any",
	})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"cis": [{"id": "00000000-0000-4000-8000-000000000001", "type": "vm", "name": "app01", "status": "active",
		"intended": {"environment": "prod"}, "observed": {"environment": "test", "vcpus": 4}, "drift": ["environment"]}],
		"count": 1, "truncated": false}`, text)

	q := api.last().URL.Query()
	assert.Equal(t, "vm", q.Get("type"))
	assert.Equal(t, []string{"observed.os:contains:Debian", "rel.runs_on:missing"}, q["filter"])
	assert.Equal(t, "true", q.Get("drift"))
	assert.Equal(t, "any", q.Get("match"))
	assert.Equal(t, "51", q.Get("limit"), "a default limit keeps answers small; one more tells it was cut")
	assert.False(t, q.Has("relationships"))

	text, isErr = call(t, cs, "find_cis", map[string]any{"full": true, "limit": 9999})
	require.False(t, isErr)
	assert.Contains(t, text, "other_sources")
	assert.Equal(t, "501", api.last().URL.Query().Get("limit"))
}

func TestFindCIsTruncated(t *testing.T) {
	ci := `{"id": "00000000-0000-4000-8000-00000000000%d", "type": "vm", "name": "vm%d", "status": "active",
		"owner": "", "tags": [], "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z", "attributes": {}}`
	cs, api := connect(t, map[string]answer{"/api/v1/cis": {200,
		"[" + fmt.Sprintf(ci, 1, 1) + "," + fmt.Sprintf(ci, 2, 2) + "," + fmt.Sprintf(ci, 3, 3) + "]"}})
	text, isErr := call(t, cs, "find_cis", map[string]any{"type": "vm", "limit": 2, "offset": 4})
	require.False(t, isErr, text)
	var page struct {
		CIs       []map[string]any `json:"cis"`
		Count     int              `json:"count"`
		Truncated bool             `json:"truncated"`
		Hint      string           `json:"hint"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &page))
	assert.Len(t, page.CIs, 2)
	assert.Equal(t, 2, page.Count)
	assert.True(t, page.Truncated)
	assert.Contains(t, page.Hint, "offset 6")
	assert.Contains(t, page.Hint, "count_cis")
	q := api.last().URL.Query()
	assert.Equal(t, "3", q.Get("limit"))
	assert.Equal(t, "4", q.Get("offset"))
}

func TestCountCIs(t *testing.T) {
	cs, api := connect(t, map[string]answer{"/api/v1/cis": {200,
		`{"total": 30, "by_type": {"vm": 30}, "by_status": {"active": 28, "stale": 2}}`}})
	text, isErr := call(t, cs, "count_cis", map[string]any{
		"type": "vm", "status": "active,stale", "filter": []string{"observed.os:contains:Debian"},
	})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"total": 30, "by_type": {"vm": 30}, "by_status": {"active": 28, "stale": 2}}`, text)
	q := api.last().URL.Query()
	assert.Equal(t, "true", q.Get("count"))
	assert.Equal(t, "vm", q.Get("type"))
	assert.Equal(t, []string{"observed.os:contains:Debian"}, q["filter"])
	assert.False(t, q.Has("limit"))
}

func TestImpactParameters(t *testing.T) {
	cs, api := connect(t, map[string]answer{"/api/v1/impact": {200, `{"impacted": []}`}})
	text, isErr := call(t, cs, "impact", map[string]any{
		"address": "192.0.2.11", "type": "endpoint", "match": map[string]any{"port": 5432, "protocol": "tcp"},
		"depth": 3, "layer": []string{"virtual", "application"},
	})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"impacted": []}`, text)
	q := api.last().URL.Query()
	assert.Equal(t, url.Values{
		"address": {"192.0.2.11"}, "type": {"endpoint"}, "match.port": {"5432"}, "match.protocol": {`"tcp"`},
		"depth": {"3"}, "layer": {"virtual,application"},
	}, q)

	_, _ = call(t, cs, "impact", map[string]any{"name": "billing", "on_name": "app01", "kind": "observed"})
	assert.Equal(t, url.Values{"name": {"billing"}, "on.name": {"app01"}, "kind": {"observed"}}, api.last().URL.Query())

	_, _ = call(t, cs, "impact", map[string]any{"ci": []string{"a", "b"}})
	assert.Equal(t, "a,b", api.last().URL.Query().Get("ci"))
}

func TestServerErrorIsToolError(t *testing.T) {
	cs, _ := connect(t, map[string]answer{"/api/v1/cis": {http.StatusBadRequest,
		`{"error": "invalid query", "details": ["filter \"x\": want [kind.]key:op[:value]"]}`}})
	text, isErr := call(t, cs, "find_cis", map[string]any{"filter": []string{"x"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "400 Bad Request: invalid query")
	assert.Contains(t, text, `filter "x": want [kind.]key:op[:value]`)
}

func TestPathEscapesIDs(t *testing.T) {
	cs, api := connect(t, nil)
	_, _ = call(t, cs, "get_ci", map[string]any{"id": "../tokens"})
	assert.Equal(t, "/api/v1/cis/..%2Ftokens", api.last().URL.EscapedPath())
	assert.Equal(t, "true", api.last().URL.Query().Get("relationships"))
}

func TestDescribeTypes(t *testing.T) {
	cs, _ := connect(t, map[string]answer{
		"/api/v1/types": {200, `[{"name": "vm", "display_name": "Virtual machine", "identity_keys": ["smbios_uuid", "name"],
			"attribute_schema": {"type": "object", "properties": {
				"environment": {"type": "string", "enum": ["prod", "test"], "x-ngcdb-labels": {"prod": "Production"}},
				"smbios_uuid": {"type": "string", "description": "smbios1 UUID", "x-ngcdb-kinds": ["observed"]},
				"ip_addresses": {"type": "array", "items": {"type": "string", "format": "ipv4"}},
				"services": {"type": "array", "items": {"type": "object", "properties": {"name": {}, "state": {}}}}
			}}}]`},
		"/api/v1/relationship-types": {200, `[{"name": "runs_on", "inverse_name": "hosts", "from_types": ["vm"], "to_types": ["server"],
			"cardinality": "many_to_one", "layer": "virtual", "impact": {"direction": "to_from", "mode": "full"}, "attribute_schema": {}}]`},
	})
	text, isErr := call(t, cs, "describe_types", nil)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{
		"ci_types": [{"name": "vm", "display_name": "Virtual machine", "identity_keys": ["smbios_uuid", "name"],
			"attributes": ["environment", "ip_addresses", "services", "smbios_uuid"]}],
		"relationship_types": [{"name": "runs_on", "inverse_name": "hosts", "from_types": ["vm"], "to_types": ["server"],
			"cardinality": "many_to_one", "layer": "virtual", "impact": {"direction": "to_from", "mode": "full"}}]
	}`, text)

	text, isErr = call(t, cs, "describe_types", map[string]any{"properties": true})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{
		"ci_types": [{"name": "vm", "display_name": "Virtual machine", "identity_keys": ["smbios_uuid", "name"], "properties": {
			"environment": {"type": "string", "enum": ["prod", "test"]},
			"smbios_uuid": {"type": "string", "description": "smbios1 UUID", "kinds": ["observed"]},
			"ip_addresses": {"type": "array", "items": {"type": "string", "format": "ipv4"}},
			"services": {"type": "array", "items": {"type": "object", "keys": ["name", "state"]}}
		}}],
		"relationship_types": [{"name": "runs_on", "inverse_name": "hosts", "from_types": ["vm"], "to_types": ["server"],
			"cardinality": "many_to_one", "layer": "virtual", "impact": {"direction": "to_from", "mode": "full"}}]
	}`, text)
}

func TestAuditActorsRepeat(t *testing.T) {
	cs, api := connect(t, nil)
	_, _ = call(t, cs, "audit_log", map[string]any{"actor": []string{"token:a,b", "user:jo"}, "entity": []string{"ci", "policy"}})
	q := api.last().URL.Query()
	assert.Equal(t, []string{"token:a,b", "user:jo"}, q["actor"], "a token name may hold a comma")
	assert.Equal(t, "ci,policy", q.Get("entity"))
}

func TestCheckToken(t *testing.T) {
	api := &fakeAPI{answers: map[string]answer{"/api/v1/me": {200, `{"name": "assistant", "scopes": ["read", "write"]}`}}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	var log bytes.Buffer
	opts, err := CheckToken(context.Background(), &Client{base: srv.URL, token: "x", http: srv.Client()}, &log)
	require.NoError(t, err)
	assert.True(t, opts.Write)
	assert.Contains(t, log.String(), "serving the write tools")

	api.answers["/api/v1/me"] = answer{200, `{"name": "assistant", "scopes": ["read"]}`}
	log.Reset()
	opts, err = CheckToken(context.Background(), &Client{base: srv.URL, token: "x", http: srv.Client()}, &log)
	require.NoError(t, err)
	assert.False(t, opts.Write)
	assert.Empty(t, log.String())

	api.answers["/api/v1/me"] = answer{http.StatusUnauthorized, `{"error": "invalid token"}`}
	_, err = CheckToken(context.Background(), &Client{base: srv.URL, token: "x", http: srv.Client()}, &log)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401 Unauthorized: invalid token")
}
