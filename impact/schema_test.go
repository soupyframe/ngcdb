// SPDX-License-Identifier: Apache-2.0

package impact_test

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

	"github.com/soupyframe/ngcdb/impact"
)

// The published contract (schema/response.schema.json) and its example
// must agree with the Go wire types: the example validates and decodes
// strictly, and every object in the schema has exactly the Go struct's
// JSON fields.

const examplePath = "schema/examples/response.json"

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	s, err := c.Compile(filepath.ToSlash(filepath.Join("schema", "response.schema.json")))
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

// decodeStrict decodes b into out; unknown fields are an error.
func decodeStrict(t *testing.T, b []byte, out any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	require.NoError(t, d.Decode(out), string(b))
}

func TestExampleMatchesContract(t *testing.T) {
	assert.NoError(t, compileSchema(t).Validate(readJSON(t, examplePath)))
	b, err := os.ReadFile(examplePath)
	require.NoError(t, err)
	var r impact.Response
	decodeStrict(t, b, &r)
	require.Len(t, r.Start, 1)
	assert.Len(t, r.Impacted, r.Summary.Total)
	assert.Equal(t, r.Summary.Total, r.Summary.Full+r.Summary.Degraded)
	assert.NotEmpty(t, r.Summary.Named)
}

func TestSchemaRejects(t *testing.T) {
	s := compileSchema(t)
	for name, body := range map[string]string{
		"no summary":       `{"start": [], "impacted": []}`,
		"bad impact":       `{"start": [], "impacted": [{"ci": {"id": "8d1b2c1e-5d1f-4c5a-9a55-0d6f3b7c9e01", "type": "vm", "name": "app01", "status": "active"}, "impact": "down", "depth": 1, "via": {"relationship": "runs_on", "ci": "8d1b2c1e-5d1f-4c5a-9a55-0d6f3b7c9e02"}}], "summary": {"total": 1, "full": 1, "degraded": 0, "by_type": {"vm": 1}, "owners": [], "named": []}}`,
		"summary no named": `{"start": [], "impacted": [], "summary": {"total": 0, "full": 0, "degraded": 0, "by_type": {}, "owners": []}}`,
	} {
		v, err := jsonschema.UnmarshalJSON(strings.NewReader(body))
		require.NoError(t, err, name)
		assert.Error(t, s.Validate(v), name)
	}
}

// TestSchemaFieldsMatchGoTypes compares the properties of each object in
// the schema with the JSON fields of the Go struct it describes, so a field
// added to one and not the other fails here.
func TestSchemaFieldsMatchGoTypes(t *testing.T) {
	for _, tc := range []struct {
		path []string // keys from the schema root to the object schema
		typ  any
	}{
		{nil, impact.Response{}},
		{[]string{"$defs", "ci"}, impact.CI{}},
		{[]string{"$defs", "assumed"}, impact.Assumed{}},
		{[]string{"$defs", "member"}, impact.Member{}},
		{[]string{"properties", "impacted", "items"}, impact.Affected{}},
		{[]string{"properties", "impacted", "items", "properties", "via"}, impact.Via{}},
		{[]string{"properties", "impacted", "items", "properties", "groups", "items"}, impact.Group{}},
		{[]string{"properties", "summary"}, impact.Summary{}},
		{[]string{"properties", "summary", "properties", "named", "items"}, impact.Named{}},
	} {
		name := "#/" + strings.Join(tc.path, "/")
		node := readJSON(t, filepath.Join("schema", "response.schema.json"))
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
