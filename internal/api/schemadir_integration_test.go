// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

const applianceYAML = `kind: ci_type
name: appliance
display_name: Network appliance
identity_keys: [name]
attribute_schema:
  type: object
  properties:
    model:
      type: string
`

func TestSchemaDirEndpoints(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	const readToken = "ngcdb_api_schema_read_only_not_secret"
	_, err = st.CreateToken(ctx, store.Actor{Name: "test", Source: "api"}, "viewer", readToken, []string{"read"})
	require.NoError(t, err)
	// A type created through the API only: reported, never removed.
	_, _, err = st.PutCIType(ctx, store.Actor{Name: "test", Source: "api"}, schema.CIType{Name: "scratch",
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)

	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	write("appliance.yaml", applianceYAML)

	call := func(srv *httptest.Server, method, path, tok string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, body
	}

	off := httptest.NewServer(api.New(st, nil))
	t.Cleanup(off.Close)
	code, body := call(off, http.MethodGet, "/api/schema/pending", token)
	assert.Equal(t, http.StatusNotFound, code, "no directory configured")
	assert.Contains(t, string(body), "NGCDB_SCHEMA_DIR")

	srv := httptest.NewServer(api.New(st, nil, api.WithSchemaDir(dir)))
	t.Cleanup(srv.Close)
	pending := func() api.SchemaPending {
		t.Helper()
		code, body := call(srv, http.MethodGet, "/api/schema/pending", readToken)
		require.Equal(t, http.StatusOK, code, string(body))
		var p api.SchemaPending
		require.NoError(t, json.Unmarshal(body, &p))
		return p
	}
	byName := func(p api.SchemaPending) map[string]api.SchemaChange {
		m := map[string]api.SchemaChange{}
		for _, c := range p.Changes {
			m[c.Name] = c
		}
		return m
	}

	p := pending()
	assert.Equal(t, filepath.Base(dir), p.Dir, "only the folder name, not the server path")
	assert.Equal(t, 1, p.Pending)
	got := byName(p)
	assert.Equal(t, api.SchemaNew, got["appliance"].Status)
	require.NotEmpty(t, got["appliance"].Diff)
	for _, l := range got["appliance"].Diff {
		assert.Equal(t, "+", l.Op)
	}
	assert.Equal(t, api.SchemaNotInFiles, got["scratch"].Status)
	assert.Equal(t, "appliance", p.Changes[0].Name, "pending changes come first")

	code, _ = call(srv, http.MethodPost, "/api/schema/apply", readToken)
	assert.Equal(t, http.StatusForbidden, code, "applying needs the write scope")

	code, body = call(srv, http.MethodPost, "/api/schema/apply", token)
	require.Equal(t, http.StatusOK, code, string(body))
	var applied api.SchemaApplied
	require.NoError(t, json.Unmarshal(body, &applied))
	assert.Equal(t, []api.SchemaResult{{Kind: "ci_type", Name: "appliance", Result: store.Created}}, applied.Results)
	ct, err := st.GetCIType(ctx, "appliance")
	require.NoError(t, err)
	assert.Equal(t, "Network appliance", ct.DisplayName)
	_, err = st.GetCIType(ctx, "scratch")
	assert.NoError(t, err, "a type missing from the files is left alone")

	p = pending()
	assert.Equal(t, 0, p.Pending)
	assert.Equal(t, api.SchemaUnchanged, byName(p)["appliance"].Status)

	// A new field shows as a changed type with the added lines.
	write("appliance.yaml", applianceYAML+"    firmware:\n      type: string\n")
	p = pending()
	assert.Equal(t, 1, p.Pending)
	ch := byName(p)["appliance"]
	assert.Equal(t, api.SchemaChanged, ch.Status)
	assert.Equal(t, 1, ch.ServerVersion)
	var added []string
	for _, l := range ch.Diff {
		if l.Op == "+" {
			added = append(added, strings.TrimSpace(l.Text))
		}
	}
	assert.Contains(t, added, `"firmware": {`)

	code, body = call(srv, http.MethodPost, "/api/schema/apply", token)
	require.Equal(t, http.StatusOK, code, string(body))
	ct, err = st.GetCIType(ctx, "appliance")
	require.NoError(t, err)
	assert.Equal(t, 2, ct.Version)
	hist, err := st.EntityHistory(ctx, store.EntityCIType, "appliance", 10)
	require.NoError(t, err)
	require.NotEmpty(t, hist)
	histJSON, _ := json.Marshal(hist)
	assert.Contains(t, string(histJSON), "schema-dir", "the change log names the source")

	// One bad definition fails alone; the rest still apply.
	write("links.yaml", `kind: relationship_type
name: protects
inverse_name: protected_by
from_types: [appliance]
to_types: [no_such_type]
cardinality: many_to_many
---
kind: ci_type
name: rack
attribute_schema: {type: object, properties: {}}
`)
	code, body = call(srv, http.MethodPost, "/api/schema/apply", token)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(body))
	applied = api.SchemaApplied{}
	require.NoError(t, json.Unmarshal(body, &applied))
	assert.Equal(t, 1, applied.Failed, string(body))
	assert.NotEmpty(t, applied.Error)
	assert.NotEmpty(t, applied.Details)
	_, err = st.GetCIType(ctx, "rack")
	assert.NoError(t, err)

	// Files that do not load are a 422 naming the file, without the server path.
	write("broken.yaml", "kind: ci_type\nname: [oops\n")
	code, body = call(srv, http.MethodGet, "/api/schema/pending", token)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(body), "broken.yaml")
	assert.NotContains(t, string(body), strings.ReplaceAll(dir, `\`, `\\`))
	code, _ = call(srv, http.MethodPost, "/api/schema/apply", token)
	assert.Equal(t, http.StatusUnprocessableEntity, code, "nothing is applied from a broken pack")
}
