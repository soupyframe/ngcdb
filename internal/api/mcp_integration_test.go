// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/mcptools"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// withBearer adds a bearer token to every request.
type withBearer struct{ token string }

func (b withBearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// TestMCP asks a real server, with a read-only token, the questions an
// assistant would: what the types are, which VMs there are, what a
// hypervisor failing takes down (by name, as a monitoring system knows it),
// how two CIs are connected and what changed around one. It asks twice,
// with the same answers: at /mcp over streamable HTTP, and as ngcdb-mcp
// does (the same tools over stdio, against the server's URL).
func TestMCP(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	defer srv.Close()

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
	hv, err := st.CreateCI(ctx, admin, store.NewCI{Type: "server", Name: "hv-01"})
	require.NoError(t, err)
	app01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "vm", Name: "app01", Intended: map[string]json.RawMessage{"environment": json.RawMessage(`"prod"`)}})
	require.NoError(t, err)
	app02, err := st.CreateCI(ctx, admin, store.NewCI{Type: "vm", Name: "app02"})
	require.NoError(t, err)
	for _, vm := range []store.CI{app01, app02} {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: "runs_on", FromCI: vm.ID, ToCI: hv.ID, Kind: schema.Intended}, false)
		require.NoError(t, err)
	}
	reader, err := st.CreateToken(ctx, store.Actor{Name: "test", Source: "cli"}, "assistant", "", []string{store.ScopeRead})
	require.NoError(t, err)

	connect := func(tr mcp.Transport) *mcp.ClientSession {
		t.Helper()
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, tr, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}
	overHTTP := connect(&mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: withBearer{reader}}, DisableStandaloneSSE: true})

	c := mcptools.NewClient(srv.URL, reader, srv.Client())
	var log bytes.Buffer
	opts, err := mcptools.CheckToken(ctx, c, &log)
	require.NoError(t, err)
	assert.False(t, opts.Write, "a read token gets the read tools only")
	assert.Empty(t, log.String(), "a read token draws no notice")
	sst, cst := mcp.NewInMemoryTransports()
	ss, err := mcptools.NewServer(c, opts).Connect(ctx, sst, nil)
	require.NoError(t, err)
	defer ss.Close()
	overStdio := connect(cst)

	for name, cs := range map[string]*mcp.ClientSession{"http": overHTTP, "stdio": overStdio} {
		t.Run(name, func(t *testing.T) {
			call := func(tool string, args map[string]any) (string, bool) {
				t.Helper()
				res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				require.NoError(t, err)
				require.Len(t, res.Content, 1)
				text, ok := res.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				return text.Text, res.IsError
			}
			ask := func(tool string, args map[string]any, out any) {
				t.Helper()
				text, isErr := call(tool, args)
				require.False(t, isErr, "%s: %s", tool, text)
				require.NoError(t, json.Unmarshal([]byte(text), out), text)
			}

			tools, err := cs.ListTools(ctx, nil)
			require.NoError(t, err)
			for _, tool := range tools.Tools {
				assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
			}
			_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "create_ci", Arguments: map[string]any{"type": "vm", "name": "nope"}})
			assert.Error(t, err, "a read token has no write tools")

			var types struct {
				CITypes []struct {
					Name       string   `json:"name"`
					Attributes []string `json:"attributes"`
				} `json:"ci_types"`
				RelationshipTypes []struct {
					Name string `json:"name"`
				} `json:"relationship_types"`
			}
			ask("describe_types", nil, &types)
			var typeNames, relNames []string
			for _, ty := range types.CITypes {
				typeNames = append(typeNames, ty.Name)
				if ty.Name == "vm" {
					assert.Contains(t, ty.Attributes, "environment")
				}
			}
			for _, r := range types.RelationshipTypes {
				relNames = append(relNames, r.Name)
			}
			assert.Contains(t, typeNames, "vm")
			assert.Contains(t, relNames, "runs_on")

			var full struct {
				CITypes []struct {
					Name       string                    `json:"name"`
					Properties map[string]map[string]any `json:"properties"`
				} `json:"ci_types"`
			}
			ask("describe_types", map[string]any{"properties": true}, &full)
			for _, ty := range full.CITypes {
				if ty.Name == "vm" {
					assert.Contains(t, ty.Properties, "environment")
				}
			}

			var page struct {
				CIs []struct {
					Name     string                     `json:"name"`
					Intended map[string]json.RawMessage `json:"intended"`
				} `json:"cis"`
				Count     int  `json:"count"`
				Truncated bool `json:"truncated"`
			}
			ask("find_cis", map[string]any{"type": "vm", "filter": []string{"intended.environment:eq:prod"}}, &page)
			require.Len(t, page.CIs, 1)
			assert.Equal(t, 1, page.Count)
			assert.False(t, page.Truncated)
			assert.Equal(t, "app01", page.CIs[0].Name)
			assert.JSONEq(t, `"prod"`, string(page.CIs[0].Intended["environment"]))

			ask("find_cis", map[string]any{"type": "vm", "limit": 1}, &page)
			assert.Equal(t, 1, page.Count)
			assert.True(t, page.Truncated, "two VMs, a page of one")

			var counts store.CICounts
			ask("count_cis", map[string]any{"type": "vm"}, &counts)
			assert.Equal(t, store.CICounts{Total: 2, ByType: map[string]int{"vm": 2}, ByStatus: map[string]int{"active": 2}}, counts)
			ask("count_cis", map[string]any{"filter": []string{"rel.runs_on:exists"}}, &counts)
			assert.Equal(t, 2, counts.Total)

			var answer impact.Response
			ask("impact", map[string]any{"name": "HV-01", "type": "server"}, &answer)
			var down []string
			for _, a := range answer.Impacted {
				down = append(down, a.CI.Name)
				assert.Equal(t, impact.Full, a.Impact)
			}
			assert.ElementsMatch(t, []string{"app01", "app02"}, down)

			var path struct {
				Found bool              `json:"found"`
				Hops  []json.RawMessage `json:"hops"`
			}
			ask("path", map[string]any{"from": app01.ID, "to": app02.ID}, &path)
			assert.True(t, path.Found)
			assert.Len(t, path.Hops, 2)

			var changes struct {
				Changes []json.RawMessage `json:"changes"`
			}
			ask("changes_near", map[string]any{"ci": []string{app01.ID}}, &changes)
			assert.NotEmpty(t, changes.Changes, "app01 and the server it runs on were created today")

			// A server error reaches the assistant with its details.
			text, isErr := call("impact", map[string]any{"name": "no-such-host"})
			assert.True(t, isErr)
			assert.Contains(t, text, "404")

			// Admin-only history stays admin-only: the tools ask with the
			// caller's token.
			text, isErr = call("audit_log", map[string]any{"entity": []string{"api_token"}})
			assert.True(t, isErr)
			assert.Contains(t, text, "403")
		})
	}

	// The endpoint takes a bearer token with the read scope, and nothing else.
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}`
	post := func(auth string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(initialize))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	resp := post("")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("WWW-Authenticate"), "Bearer")
	assert.Equal(t, http.StatusUnauthorized, post("ngcdb_not_a_token").StatusCode)
	ingest, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent:app01", Scopes: []string{store.ScopeIngest},
		Grant: &store.Grant{Source: "agent", Scope: map[string]string{"host": "app01"}, Types: []string{"vm"}}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, post(ingest).StatusCode, "an ingest token reads nothing")
	assert.Equal(t, http.StatusOK, post(reader).StatusCode)
	assert.Equal(t, http.StatusOK, post(token).StatusCode, "an admin token reads too")

	// A token with the write scope also gets the write tools, over HTTP and
	// stdio alike; every write is in change_log as that token, source mcp.
	writer, err := st.CreateToken(ctx, store.Actor{Name: "test", Source: "cli"}, "assistant-rw", "", []string{store.ScopeRead, store.ScopeWrite})
	require.NoError(t, err)
	wc := mcptools.NewClient(srv.URL, writer, srv.Client())
	log.Reset()
	wopts, err := mcptools.CheckToken(ctx, wc, &log)
	require.NoError(t, err)
	assert.True(t, wopts.Write)
	wsst, wcst := mcp.NewInMemoryTransports()
	wss, err := mcptools.NewServer(wc, wopts).Connect(ctx, wsst, nil)
	require.NoError(t, err)
	defer wss.Close()
	writers := map[string]*mcp.ClientSession{
		"http": connect(&mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp",
			HTTPClient: &http.Client{Transport: withBearer{writer}}, DisableStandaloneSSE: true}),
		"stdio": connect(wcst),
	}
	for name, cs := range writers {
		t.Run(name+"/write", func(t *testing.T) {
			call := func(tool string, args map[string]any) (string, bool) {
				t.Helper()
				res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				require.NoError(t, err)
				require.Len(t, res.Content, 1)
				text, ok := res.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				return text.Text, res.IsError
			}
			vmName := "web-" + name
			text, isErr := call("create_ci", map[string]any{"type": "vm", "name": vmName,
				"intended": map[string]any{"environment": "prod"}})
			require.False(t, isErr, text)
			var made store.CI
			require.NoError(t, json.Unmarshal([]byte(text), &made))
			assert.Equal(t, store.StatusPlanned, made.Status, "a new CI is planned by default")

			text, isErr = call("create_ci", map[string]any{"type": "vm", "name": vmName})
			assert.True(t, isErr, "a second CI of the same type and name is refused")
			assert.Contains(t, text, made.ID)

			text, isErr = call("create_ci", map[string]any{"type": "vm", "name": vmName + "-bad",
				"intended": map[string]any{"environment": 42}})
			assert.True(t, isErr)
			assert.Contains(t, text, "422", "the server's schema check reaches the assistant")

			text, isErr = call("update_ci", map[string]any{"id": made.ID, "owner": "web-team",
				"intended": map[string]any{"environment": "staging"}})
			require.False(t, isErr, text)
			var updated store.CI
			require.NoError(t, json.Unmarshal([]byte(text), &updated))
			assert.Equal(t, "web-team", updated.Owner)

			text, isErr = call("relate_cis", map[string]any{"type": "runs_on", "from": made.ID, "to": hv.ID})
			require.False(t, isErr, text)
			text, isErr = call("relate_cis", map[string]any{"type": "runs_on", "from": made.ID, "to": hv.ID})
			require.False(t, isErr, "declaring an existing edge again is fine: %s", text)

			got, err := st.GetCI(ctx, made.ID)
			require.NoError(t, err)
			assert.Equal(t, "web-team", got.Owner)
			assert.JSONEq(t, `"staging"`, string(got.Attributes["environment"].Intended.Value))
			rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: made.ID, Type: "runs_on"})
			require.NoError(t, err)
			require.Len(t, rels, 1)
			assert.Equal(t, "mcp", rels[0].Source)

			hist, err := st.History(ctx, made.ID, 100)
			require.NoError(t, err)
			require.NotEmpty(t, hist)
			for _, h := range hist {
				assert.Equal(t, "token:assistant-rw", h.Actor)
				assert.Equal(t, "mcp", h.Source)
			}
		})
	}
}
