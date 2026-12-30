// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const defsPack = `
kind: ci_type
name: box
attribute_schema:
  type: object
  properties:
    role:
      x-ngcdb-use: role
      description: What the box is for.
    roles:
      type: array
      items:
        x-ngcdb-use: role
---
kind: ci_type
name: guest
attribute_schema:
  type: object
  properties:
    role:
      x-ngcdb-use: role
---
# Definitions may come after the types that use them, and use each other.
kind: definitions
definitions:
  role:
    x-ngcdb-use: name
    enum: [web, db]
  name:
    type: string
    pattern: '^[a-z_]+$'
`

func TestDefinitionsAreInlined(t *testing.T) {
	p, err := Parse("test", []byte(defsPack))
	require.NoError(t, err)
	require.Len(t, p.CITypes, 2)
	box := p.CITypes[0]
	assert.JSONEq(t, `{"type":"object","properties":{
		"role":{"type":"string","pattern":"^[a-z_]+$","enum":["web","db"],"description":"What the box is for."},
		"roles":{"type":"array","items":{"type":"string","pattern":"^[a-z_]+$","enum":["web","db"]}}
	}}`, string(box.AttributeSchema))
	assert.JSONEq(t, `{"type":"object","properties":{"role":{"type":"string","pattern":"^[a-z_]+$","enum":["web","db"]}}}`,
		string(p.CITypes[1].AttributeSchema))

	c, err := Compile("box", box.AttributeSchema)
	require.NoError(t, err)
	assert.NoError(t, c.ValidateValue("role", Intended, json.RawMessage(`"db"`)))
	assert.Error(t, c.ValidateValue("role", Intended, json.RawMessage(`"dbb"`)), "the shared enum is enforced")
	assert.Error(t, c.ValidateValue("roles", Intended, json.RawMessage(`["web","nope"]`)))
}

func TestDefinitionErrors(t *testing.T) {
	typ := "kind: ci_type\nname: box\nattribute_schema:\n  type: object\n  properties:\n    role: {x-ngcdb-use: %s}\n"
	cases := map[string]struct{ pack, want string }{
		"unknown": {fmt.Sprintf(typ, "role"), `no definition named "role"`},
		"cycle": {fmt.Sprintf(typ, "a") + "---\nkind: definitions\ndefinitions:\n  a: {x-ngcdb-use: b}\n  b: {x-ngcdb-use: a}\n",
			"cycle: a → b → a"},
		"not a schema": {"kind: definitions\ndefinitions:\n  a: [1, 2]\n", `definition "a" must be a schema object`},
		"bad name":     {"kind: definitions\ndefinitions:\n  Bad-Name: {type: string}\n", `definition name "Bad-Name"`},
		"extra key":    {"kind: definitions\ndefinitions: {}\nother: 1\n", "one key, definitions"},
		"twice": {"kind: definitions\ndefinitions:\n  a: {type: string}\n---\nkind: definitions\ndefinitions:\n  a: {type: string}\n",
			`definition "a" defined twice`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse("test", []byte(c.pack))
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

// The server only ever stores resolved schemas.
func TestCompileRejectsUnresolvedUse(t *testing.T) {
	_, err := Compile("box", json.RawMessage(`{"type":"object","properties":{"role":{"x-ngcdb-use":"role"}}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ngcdbctl schema apply inlines it")
}

func TestAllowedValues(t *testing.T) {
	raw := json.RawMessage(`{"type":"object","$defs":{"env":{"type":"string","enum":["prod","dev"]}},"properties":{
		"environment":{"$ref":"#/$defs/env"},
		"roles":{"type":"array","items":{"type":"string","enum":["web","db"]}},
		"size":{"type":"integer","enum":[1,2]},
		"kind":{"const":"x"},
		"owner_team":{"type":"string"}}}`)
	assert.Equal(t, Allowed{Declared: true, Values: []string{"prod", "dev"}}, AllowedValues(raw, "environment"))
	assert.Equal(t, Allowed{Declared: true, Values: []string{"web", "db"}}, AllowedValues(raw, "roles"))
	assert.Equal(t, Allowed{Declared: true, Values: []string{"1", "2"}}, AllowedValues(raw, "size"))
	assert.Equal(t, Allowed{Declared: true, Values: []string{"x"}}, AllowedValues(raw, "kind"))
	assert.Equal(t, Allowed{Declared: true}, AllowedValues(raw, "owner_team"), "any value")
	assert.Equal(t, Allowed{}, AllowedValues(raw, "missing"))
	assert.Equal(t, Allowed{Declared: true}, AllowedValues(json.RawMessage(`{"type":"object","additionalProperties":true}`), "missing"))
}

func TestLabels(t *testing.T) {
	ok := `{"type":"object","properties":{
		"env":{"type":"string","enum":["prod","dev"],"x-ngcdb-labels":{"prod":"Production"}},
		"envs":{"type":"array","items":{"type":"string","enum":["prod","dev"],"x-ngcdb-labels":{"dev":"Dev"}}}}}`
	_, err := Compile("t", json.RawMessage(ok))
	require.NoError(t, err)

	for name, c := range map[string]struct{ prop, want string }{
		"not an enum value": {`{"type":"string","enum":["prod"],"x-ngcdb-labels":{"prd":"Production"}}`, `"prd" is not one of the enum values`},
		"no enum":           {`{"type":"string","x-ngcdb-labels":{"prod":"Production"}}`, "needs an enum"},
		"empty label":       {`{"type":"string","enum":["prod"],"x-ngcdb-labels":{"prod":""}}`, "non-empty string"},
		"not a map":         {`{"type":"string","enum":["prod"],"x-ngcdb-labels":["Production"]}`, "must map enum values"},
		"bad items label":   {`{"type":"array","items":{"type":"string","enum":["a"],"x-ngcdb-labels":{"b":"B"}}}`, `"b" is not one of the enum values`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Compile("t", json.RawMessage(`{"type":"object","properties":{"env":`+c.prop+`}}`))
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

// covers: intended must hold every observed element, and may hold more
// (roles a collector can't see).
func TestDriftCovers(t *testing.T) {
	c, err := Compile("t", json.RawMessage(`{"type":"object","properties":{
		"role":{"type":"array","items":{"type":"string"},"x-ngcdb-compare":"covers"}}}`))
	require.NoError(t, err)
	drift := func(intended, observed string) []Drift {
		return c.Drift(map[string]json.RawMessage{"role": json.RawMessage(intended)}, map[string]json.RawMessage{"role": json.RawMessage(observed)})
	}
	assert.Empty(t, drift(`["hypervisor"]`, `["hypervisor"]`))
	assert.Empty(t, drift(`["docker_host","hypervisor","ntp"]`, `["hypervisor"]`), "intended may hold more")
	assert.Len(t, drift(`["db"]`, `["hypervisor"]`), 1, "observed role not intended")
	assert.Len(t, drift(`[]`, `["hypervisor"]`), 1)
	assert.Empty(t, drift(`["a"]`, `[]`))

	_, err = Compile("t", json.RawMessage(`{"type":"object","properties":{"x":{"x-ngcdb-compare":"subset"}}}`))
	assert.ErrorContains(t, err, `"exact", "set", "covers" or "version"`)
}

func TestDriftVersion(t *testing.T) {
	c, err := Compile("t", json.RawMessage(`{"type":"object","properties":{
		"firmware_version":{"type":"string","x-ngcdb-compare":"version"},
		"model":{"type":"string"}}}`))
	require.NoError(t, err)
	assert.True(t, c.IsVersion("firmware_version"))
	assert.False(t, c.IsVersion("model"))
	assert.False(t, c.IsVersion("nope"))
	drift := func(intended, observed string) []Drift {
		return c.Drift(map[string]json.RawMessage{"firmware_version": json.RawMessage(intended)},
			map[string]json.RawMessage{"firmware_version": json.RawMessage(observed)})
	}
	assert.Empty(t, drift(`"7.10.30"`, `"7.10.30"`))
	assert.Empty(t, drift(`"7.10.30"`, `"7.010.30"`), "the same version written differently")
	assert.Len(t, drift(`"7.10.30"`, `"7.9.30"`), 1)

	_, err = Compile("t", json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer","x-ngcdb-compare":"version"}}}`))
	assert.ErrorContains(t, err, "needs a string property")
}

// At the top level x-ngcdb-columns is the type's list in the UI.
func TestListColumns(t *testing.T) {
	compile := func(cols string) error {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-columns":`+cols+`,"properties":{
			"role":{"type":"string"},"os":{"type":"string"},"site":{"type":"string"},"fqdn":{"type":"string"}}}`))
		return err
	}
	require.NoError(t, compile(`["role","os","site"]`))
	for cols, want := range map[string]string{
		`["role","pid"]`:              `"pid" is not one of the type's properties`,
		`["role","role"]`:             `"role" is listed twice`,
		`["role","os","site","fqdn"]`: "at most 3",
		`[]`:                          "must list property names",
		`"role"`:                      "must list property names",
		`[1]`:                         "is not a property name",
	} {
		assert.ErrorContains(t, compile(cols), want, cols)
	}
}

func TestColumns(t *testing.T) {
	items := func(cols string) string {
		return `{"type":"object","properties":{"svcs":{"type":"array","items":{"type":"object",
			"properties":{"name":{"type":"string"},"state":{"type":"string"}},"x-ngcdb-columns":` + cols + `}}}}`
	}
	_, err := Compile("t", json.RawMessage(items(`["state","name"]`)))
	require.NoError(t, err)

	for name, c := range map[string]struct{ cols, want string }{
		"unknown":  {`["state","pid"]`, `"pid" is not one of the items' properties`},
		"twice":    {`["name","name"]`, `"name" is listed twice`},
		"empty":    {`[]`, "must list property names"},
		"not list": {`"name"`, "must list property names"},
		"not name": {`[1]`, "is not a property name"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Compile("t", json.RawMessage(items(c.cols)))
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}
