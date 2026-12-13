// SPDX-License-Identifier: Apache-2.0

package ingest_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

// The published contract (schema/*.schema.json) and its examples must agree
// with the Go wire types: every example validates and decodes strictly, and
// every object in the schemas has exactly the Go struct's JSON fields.

func compileSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	s, err := c.Compile(filepath.ToSlash(filepath.Join("schema", name)))
	require.NoError(t, err)
	return s
}

func readJSON(t *testing.T, path string) any {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	require.NoError(t, err, path)
	return v
}

// decodeStrict decodes like the server does: unknown fields are an error.
func decodeStrict(t *testing.T, path string, out any) {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	require.NoError(t, d.Decode(out), path)
}

func TestExamplesMatchContract(t *testing.T) {
	req := compileSchema(t, "request.schema.json")
	resp := compileSchema(t, "response.schema.json")

	assert.NoError(t, req.Validate(readJSON(t, "schema/examples/request.json")))
	var r ingest.Request
	decodeStrict(t, "schema/examples/request.json", &r)
	assert.Equal(t, ingest.ModeSnapshot, r.Mode)

	responses, err := filepath.Glob("schema/examples/response*.json")
	require.NoError(t, err)
	require.Len(t, responses, 2)
	for _, p := range responses {
		assert.NoError(t, resp.Validate(readJSON(t, p)), p)
		var out ingest.Response
		decodeStrict(t, p, &out)
		assert.Len(t, out.Items, out.Counts.Received, p)
	}
}

func TestRequestSchemaRejects(t *testing.T) {
	req := compileSchema(t, "request.schema.json")
	for name, body := range map[string]string{
		"no mode":            `{"items": []}`,
		"bad mode":           `{"mode": "full", "items": []}`,
		"snapshot no scope":  `{"mode": "snapshot", "items": []}`,
		"snapshot {} scope":  `{"mode": "snapshot", "scope": {}, "items": []}`,
		"scope not strings":  `{"mode": "delta", "scope": {"cluster": 1}, "items": []}`,
		"unknown field":      `{"mode": "delta", "items": [], "dry_run": true}`,
		"item no identity":   `{"mode": "delta", "items": [{"type": "vm"}]}`,
		"item bad type":      `{"mode": "delta", "items": [{"type": "VM", "identity": {}}]}`,
		"item unknown field": `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "intended": {}}]}`,
		"edge no target":     `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "relationships": [{"type": "runs_on"}]}]}`,
		"target both ways":   `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "relationships": [{"type": "connects_to", "to": {"type": "endpoint", "identity": {}, "address": "192.0.2.21"}}]}]}`,
		"target neither way": `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "relationships": [{"type": "connects_to", "to": {"type": "endpoint", "match": {"port": 5432}}}]}]}`,
		"target bad address": `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "relationships": [{"type": "connects_to", "to": {"type": "endpoint", "address": "db01"}}]}]}`,
		"confidence above 1": `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "relationships": [{"type": "runs_on", "to": {"type": "server", "identity": {}}, "confidence": 1.5}]}]}`,
		"edge to and from":   `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "incoming": ["deployed_on"], "relationships": [{"type": "deployed_on", "to": {"type": "vm", "identity": {}}, "from": {"type": "application", "name": "x"}}]}]}`,
		"from by address":    `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "incoming": ["deployed_on"], "relationships": [{"type": "deployed_on", "from": {"type": "application", "address": "192.0.2.21"}}]}]}`,
		"from no type":       `{"mode": "delta", "items": [{"type": "vm", "identity": {}, "incoming": ["deployed_on"], "relationships": [{"type": "deployed_on", "from": {"name": "x"}}]}]}`,
	} {
		v, err := jsonschema.UnmarshalJSON(strings.NewReader(body))
		require.NoError(t, err, name)
		assert.Error(t, req.Validate(v), name)
	}
	ok, err := jsonschema.UnmarshalJSON(strings.NewReader(`{"mode": "delta", "items": [{"type": "vm", "identity": {"name": "app01"}, "relationships": null}]}`))
	require.NoError(t, err)
	assert.NoError(t, req.Validate(ok), "a delta needs no scope; null relationships leave edges alone")
	ok, err = jsonschema.UnmarshalJSON(strings.NewReader(`{"mode": "delta", "items": [{"type": "vm", "identity": {"name": "db01"}, "incoming": ["deployed_on"], "relationships": [{"type": "deployed_on", "from": {"type": "application", "name": "postgresql.service"}}]}]}`))
	require.NoError(t, err)
	assert.NoError(t, req.Validate(ok), "an edge into the item, by name")
	for _, addr := range []string{"192.0.2.21", "2001:db8::21"} {
		ok, err = jsonschema.UnmarshalJSON(strings.NewReader(`{"mode": "delta", "items": [{"type": "vm", "identity": {"name": "app01"}, "relationships": [{"type": "connects_to", "to": {"type": "endpoint", "address": "` + addr + `", "match": {"protocol": "tcp", "port": 5432}}}]}]}`))
		require.NoError(t, err)
		assert.NoError(t, req.Validate(ok), "a target by address and match")
	}
}

// TestSchemaFieldsMatchGoTypes compares the properties of each object in the
// schemas with the JSON fields of the Go struct it describes, so a field
// added to one and not the other fails here.
func TestSchemaFieldsMatchGoTypes(t *testing.T) {
	for _, tc := range []struct {
		file string
		path []string // keys from the schema root to the object schema
		typ  any
	}{
		{"request.schema.json", nil, ingest.Request{}},
		{"request.schema.json", []string{"$defs", "item"}, ingest.Item{}},
		{"request.schema.json", []string{"$defs", "edge"}, ingest.Edge{}},
		{"request.schema.json", []string{"$defs", "edge", "properties", "to"}, ingest.Ref{}},
		{"response.schema.json", nil, ingest.Response{}},
		{"response.schema.json", []string{"properties", "counts"}, ingest.Counts{}},
		{"response.schema.json", []string{"properties", "items", "items"}, ingest.ItemResult{}},
		{"response.schema.json", []string{"properties", "errors", "items"}, ingest.ItemError{}},
		{"response.schema.json", []string{"properties", "unresolved", "items"}, ingest.Unresolved{}},
	} {
		name := tc.file + "#/" + strings.Join(tc.path, "/")
		node := readJSON(t, filepath.Join("schema", tc.file))
		for _, k := range tc.path {
			m, ok := node.(map[string]any)
			require.True(t, ok, name)
			node = m[k]
		}
		obj, ok := node.(map[string]any)
		require.True(t, ok, name)
		props, ok := obj["properties"].(map[string]any)
		require.True(t, ok, name)
		var inSchema []string
		for k := range props {
			inSchema = append(inSchema, k)
		}
		slices.Sort(inSchema)
		assert.Equal(t, jsonFields(reflect.TypeOf(tc.typ)), inSchema, name)
	}
}

// jsonFields lists a struct's JSON field names, sorted.
func jsonFields(t reflect.Type) []string {
	var out []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
