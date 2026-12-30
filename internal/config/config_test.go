// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ctx(name, kind, value string, weight int, data string) Context {
	return Context{Name: name, ScopeKind: kind, ScopeValue: value, Weight: weight, Data: json.RawMessage(data)}
}

func mustSet(t *testing.T, cs ...Context) *Set {
	t.Helper()
	for i := range cs {
		require.NoError(t, cs[i].Check(), cs[i].Name)
	}
	s, err := NewSet(cs)
	require.NoError(t, err)
	return s
}

func varsJSON(t *testing.T, r Result) string {
	t.Helper()
	b, err := json.Marshal(r.Vars)
	require.NoError(t, err)
	return string(b)
}

const ciID = "0b6c1f7e-1d2a-4c55-9a3e-6f1f0f7a2b10"

func TestMergeRules(t *testing.T) {
	s := mustSet(t,
		ctx("global", ScopeGlobal, "", 0, `{
			"ntp": {"servers": ["ntp1.example.local", "ntp2.example.local"], "iburst": true},
			"dns": {"search": ["example.local"]},
			"motd": "managed by ngcdb",
			"limits": {"nofile": 1024}
		}`),
		ctx("env-prod", ScopeEnvironment, "prod", 0, `{
			"ntp": {"servers": ["ntp-prod.example.local"]},
			"limits": 4096,
			"backup": {"policy": "daily"}
		}`),
		ctx("role-web", ScopeRole, "web", 0, `{"nginx": {"workers": 4}, "motd": null}`),
		ctx("tag-pci", ScopeTag, "pci", 0, `{"backup": {"retention_days": 400}}`),
		ctx("this-ci", ScopeInstance, ciID, 0, `{"nginx": {"workers": 8}}`),
		ctx("env-dev", ScopeEnvironment, "dev", 0, `{"ntp": {"servers": ["never.example.local"]}}`),
	)
	tgt := Target{
		ID:   ciID,
		Tags: []string{"pci"},
		Match: map[string]json.RawMessage{
			"environment": json.RawMessage(`"prod"`),
			"role":        json.RawMessage(`["web","db"]`),
		},
		Intended: map[string]Attr{
			"fqdn":   {Value: json.RawMessage(`"app01.example.local"`), Source: "api"},
			"backup": {Value: json.RawMessage(`{"policy":"hourly"}`), Source: "gitops"},
		},
	}
	r := s.Render(tgt, true)

	// Maps merge, lists and scalars replace, null replaces, intended last.
	assert.JSONEq(t, `{
		"ntp": {"servers": ["ntp-prod.example.local"], "iburst": true},
		"dns": {"search": ["example.local"]},
		"motd": null,
		"limits": 4096,
		"backup": {"policy": "hourly", "retention_days": 400},
		"nginx": {"workers": 8},
		"fqdn": "app01.example.local"
	}`, varsJSON(t, r))

	assert.Equal(t, map[string]string{
		"/ntp/servers":           "context:env-prod",
		"/ntp/iburst":            "context:global",
		"/dns/search":            "context:global",
		"/motd":                  "context:role-web",
		"/limits":                "context:env-prod",
		"/backup/policy":         "intended:gitops",
		"/backup/retention_days": "context:tag-pci",
		"/nginx/workers":         "context:this-ci",
		"/fqdn":                  "intended:api",
	}, r.Provenance)

	var names []string
	for _, a := range r.Contexts {
		names = append(names, a.Name)
	}
	assert.Equal(t, []string{"global", "env-prod", "role-web", "tag-pci", "this-ci"}, names)
}

func TestWeightAndNameOrder(t *testing.T) {
	s := mustSet(t,
		ctx("b-heavy", ScopeRole, "db", 10, `{"x": "heavy"}`),
		ctx("a-light", ScopeRole, "db", 0, `{"x": "light", "y": "light"}`),
		ctx("c-light", ScopeRole, "db", 0, `{"y": "c"}`),
		// A broad scope never beats a specific one, whatever its weight.
		ctx("global-heavy", ScopeGlobal, "", 1000, `{"x": "global"}`),
	)
	r := s.Render(Target{Match: map[string]json.RawMessage{"role": json.RawMessage(`"db"`)}}, true)
	assert.JSONEq(t, `{"x": "heavy", "y": "c"}`, varsJSON(t, r))
	assert.Equal(t, "context:b-heavy", r.Provenance["/x"])
	assert.Equal(t, "context:c-light", r.Provenance["/y"])
}

func TestReplaceMapWithScalarAndBack(t *testing.T) {
	s := mustSet(t,
		ctx("a", ScopeGlobal, "", 0, `{"m": {"a": 1, "b": {"c": 2}}, "e": {}}`),
		ctx("b", ScopeGlobal, "", 1, `{"m": "flat", "e": {"k": 1}}`),
		ctx("c", ScopeGlobal, "", 2, `{"m": {"z": true}}`),
	)
	r := s.Render(Target{}, true)
	assert.JSONEq(t, `{"m": {"z": true}, "e": {"k": 1}}`, varsJSON(t, r))
	assert.Equal(t, map[string]string{"/m/z": "context:c", "/e/k": "context:b"}, r.Provenance)

	// An empty object on its own is a leaf.
	r = mustSet(t, ctx("a", ScopeGlobal, "", 0, `{"e": {}}`)).Render(Target{}, true)
	assert.Equal(t, map[string]string{"/e": "context:a"}, r.Provenance)
}

func TestRenderDoesNotMutateContexts(t *testing.T) {
	s := mustSet(t,
		ctx("a", ScopeGlobal, "", 0, `{"m": {"a": 1}}`),
		ctx("t", ScopeTag, "x", 0, `{"m": {"b": 2}}`),
	)
	r1 := s.Render(Target{Tags: []string{"x"}}, false)
	assert.JSONEq(t, `{"m": {"a": 1, "b": 2}}`, varsJSON(t, r1))
	assert.Nil(t, r1.Provenance)
	r2 := s.Render(Target{}, false)
	assert.JSONEq(t, `{"m": {"a": 1}}`, varsJSON(t, r2), "the tag context must not leak into the global one")
}

func TestScopeMatching(t *testing.T) {
	s := mustSet(t,
		ctx("site-3", ScopeSite, "3", 0, `{"s": 1}`),
		ctx("env-prod", ScopeEnvironment, "prod", 0, `{"e": 1}`),
		ctx("ci", ScopeInstance, ciID, 0, `{"c": 1}`),
	)
	got := s.Matching(Target{
		ID:    "0B6C1F7E-1D2A-4C55-9A3E-6F1F0F7A2B10", // case-insensitive
		Match: map[string]json.RawMessage{"site": json.RawMessage(`3`), "environment": json.RawMessage(`"dev"`)},
	})
	require.Len(t, got, 2)
	assert.Equal(t, "site-3", got[0].Name)
	assert.Equal(t, "ci", got[1].Name)

	// Objects never match a scope value.
	assert.Empty(t, s.Matching(Target{Match: map[string]json.RawMessage{"environment": json.RawMessage(`{"prod":1}`)}}))
}

// An attribute scope matches any attribute by name, lists by containment,
// and sits after role and before tag in the merge order.
func TestAttributeScope(t *testing.T) {
	attr := func(name, key, value string, data string) Context {
		c := ctx(name, ScopeAttribute, value, 0, data)
		c.ScopeKey = key
		return c
	}
	s := mustSet(t,
		ctx("tag-x", ScopeTag, "x", 0, `{"engine": "from-tag"}`),
		attr("engine-pg", "db_engine", "postgres", `{"engine": "pg", "port": 5432}`),
		ctx("role-db", ScopeRole, "db", 0, `{"engine": "from-role", "backup": true}`),
		attr("engine-mysql", "db_engine", "mysql", `{"engine": "mysql"}`),
		attr("zone-a", "zones", "a", `{"zone": "a"}`),
		attr("role-as-attr", "role", "db", `{"also": true}`),
	)
	got := s.Matching(Target{Tags: []string{"x"}, Match: map[string]json.RawMessage{
		"role": json.RawMessage(`"db"`), "db_engine": json.RawMessage(`"postgres"`), "zones": json.RawMessage(`["b","a"]`),
	}})
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"role-db", "engine-pg", "role-as-attr", "zone-a", "tag-x"}, names)

	r := s.Render(Target{Match: map[string]json.RawMessage{"db_engine": json.RawMessage(`"postgres"`), "role": json.RawMessage(`"db"`)}}, true)
	assert.JSONEq(t, `{"engine":"pg","port":5432,"backup":true,"also":true}`, varsJSON(t, r))
	assert.Equal(t, "context:engine-pg", r.Provenance["/engine"])
	assert.Equal(t, Applied{Name: "engine-pg", ScopeKind: ScopeAttribute, ScopeKey: "db_engine", ScopeValue: "postgres"}, r.Contexts[1])

	// The same value under another attribute does not match.
	assert.Empty(t, s.Matching(Target{Match: map[string]json.RawMessage{"other": json.RawMessage(`"postgres"`)}}))
	assert.Equal(t, "db_engine", attr("a", "db_engine", "x", `{}`).MatchKey())
	assert.Equal(t, "role", ctx("r", ScopeRole, "db", 0, `{}`).MatchKey())
	assert.Empty(t, ctx("t", ScopeTag, "x", 0, `{}`).MatchKey())
}

func TestNumbersStayExact(t *testing.T) {
	// Rendering keeps numbers as written (Check canonicalises through
	// float64, as attribute values do, so build the set directly).
	s, err := NewSet([]Context{ctx("a", ScopeGlobal, "", 0, `{"big": 9007199254740993, "f": 1.10}`)})
	require.NoError(t, err)
	assert.Equal(t, `{"big":9007199254740993,"f":1.10}`, varsJSON(t, s.Render(Target{}, false)))
}

func TestCheck(t *testing.T) {
	ok := ctx("env-prod", ScopeEnvironment, "prod", 0, `{"ntp_servers": []}`)
	require.NoError(t, ok.Check())

	for name, c := range map[string]Context{
		"bad name":          ctx("Env Prod", ScopeGlobal, "", 0, `{}`),
		"bad kind":          ctx("x", "region", "eu", 0, `{}`),
		"global value":      ctx("x", ScopeGlobal, "prod", 0, `{}`),
		"missing value":     ctx("x", ScopeRole, "", 0, `{}`),
		"instance not uuid": ctx("x", ScopeInstance, "app01", 0, `{}`),
		"alias not uuid":    ctx("x", ScopeInstanceAlias, "app01", 0, `{}`),
		"data not object":   ctx("x", ScopeGlobal, "", 0, `[1]`),
		"data null":         ctx("x", ScopeGlobal, "", 0, `null`),
		"reserved var":      ctx("x", ScopeGlobal, "", 0, `{"ngcdb": 1}`),
		"invalid var name":  ctx("x", ScopeGlobal, "", 0, `{"ntp-servers": 1}`),
		"attribute no key":  ctx("x", ScopeAttribute, "postgres", 0, `{}`),
		"attribute no value": func() Context {
			c := ctx("x", ScopeAttribute, "", 0, `{}`)
			c.ScopeKey = "db_engine"
			return c
		}(),
		"attribute bad key": func() Context {
			c := ctx("x", ScopeAttribute, "postgres", 0, `{}`)
			c.ScopeKey = "Db-Engine"
			return c
		}(),
		"key on role scope": func() Context {
			c := ctx("x", ScopeRole, "db", 0, `{}`)
			c.ScopeKey = "role"
			return c
		}(),
		"scope_ci on tag scope": withRef(ctx("x", ScopeTag, "", 0, `{}`), "vm", "app01"),
		"scope_ci and value":    withRef(ctx("x", ScopeInstance, ciID, 0, `{}`), "vm", "app01"),
		"scope_ci bad type":     withRef(ctx("x", ScopeInstance, "", 0, `{}`), "VM", "app01"),
		"scope_ci no name":      withRef(ctx("x", ScopeInstance, "", 0, `{}`), "vm", " "),
	} {
		assert.Error(t, c.Check(), name)
	}

	empty := Context{Name: "x", ScopeKind: ScopeGlobal}
	require.NoError(t, empty.Check())
	assert.JSONEq(t, `{}`, string(empty.Data))

	// The old scope kind name "ci" is accepted and stored as "instance".
	old := ctx("x", ScopeInstanceAlias, "0B6C1F7E-1D2A-4C55-9A3E-6F1F0F7A2B10", 0, `{}`)
	require.NoError(t, old.Check())
	assert.Equal(t, ScopeInstance, old.ScopeKind)
	assert.Equal(t, ciID, old.ScopeValue)
	assert.True(t, Same(old, ctx("x", ScopeInstance, ciID, 0, `{}`)))
}

func withRef(c Context, typ, name string) Context {
	c.ScopeCI = &CIRef{Type: typ, Name: name}
	return c
}

func TestScopeCI(t *testing.T) {
	// A context file may name an instance context's CI instead of its UUID.
	cs, err := Parse("x", []byte(`kind: config_context
name: app01-workers
scope_kind: instance
scope_ci: {type: vm, name: app01}
data: {workers: 8}
`))
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, &CIRef{Type: "vm", Name: "app01"}, cs[0].ScopeCI)
	assert.Empty(t, cs[0].ScopeValue)
	_, err = Parse("x", []byte(`kind: config_context
name: x
scope_kind: instance
scope_ci: {type: vm, name: app01, id: 1}
`))
	assert.ErrorContains(t, err, "unknown field")

	// It takes part in comparison and round-trips through YAML.
	a, b := cs[0], cs[0]
	assert.True(t, Same(a, b))
	b.ScopeCI = &CIRef{Type: "vm", Name: "app02"}
	assert.False(t, Same(a, b))
	out, err := MarshalYAML(cs)
	require.NoError(t, err)
	assert.Contains(t, string(out), "scope_ci: {type: vm, name: app01}\n")
	back, err := Parse("export", out)
	require.NoError(t, err, string(out))
	require.Len(t, back, 1)
	assert.True(t, Same(cs[0], back[0]))
}

func TestSame(t *testing.T) {
	a := ctx("x", ScopeInstance, "0B6C1F7E-1D2A-4C55-9A3E-6F1F0F7A2B10", 1, `{"b": 1, "a": [1, 2]}`)
	b := ctx("x", ScopeInstance, ciID, 1, `{"a":[1,2],"b":1}`)
	b.ID = "ignored"
	assert.True(t, Same(a, b))
	b.Weight = 2
	assert.False(t, Same(a, b))
}

func TestBuildInventory(t *testing.T) {
	hosts := []Host{
		{ID: "id-1", Name: "app01", Type: "vm", Tags: []string{"pci", "web-tier"},
			Match: map[string]json.RawMessage{"environment": json.RawMessage(`"prod"`), "role": json.RawMessage(`["web","api"]`)},
			Vars:  map[string]any{"a": 1}},
		{Name: "hv-01", Type: "server", Match: map[string]json.RawMessage{"environment": json.RawMessage(`"prod"`)},
			Vars: map[string]any{}},
		{ID: "id-3", Name: "app01", Type: "server", Vars: map[string]any{"dup": true}},
	}
	inv := BuildInventory(hosts, DefaultGroupBy)
	b, err := json.Marshal(inv)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"_meta": {
			"hostvars": {"app01": {"a": 1}, "hv-01": {}},
			"warnings": ["host \"app01\": several CIs use this name; kept the vm CI id-1 and skipped the server CI id-3: rename or retire one"]
		},
		"all": {"children": ["environment_prod", "role_api", "role_web", "tag_pci", "tag_web_tier", "type_server", "type_vm"]},
		"type_vm": {"hosts": ["app01"]},
		"type_server": {"hosts": ["hv-01"]},
		"tag_pci": {"hosts": ["app01"]},
		"tag_web_tier": {"hosts": ["app01"]},
		"environment_prod": {"hosts": ["app01", "hv-01"]},
		"role_web": {"hosts": ["app01"]},
		"role_api": {"hosts": ["app01"]}
	}`, string(b))
}

// A CI another took the place of is left out wherever it sorts, unless that
// would leave no host of the name.
func TestBuildInventoryReplaced(t *testing.T) {
	host := func(id, by string) Host {
		return Host{ID: id, Name: "app01", Type: "vm", ReplacedBy: by, Vars: map[string]any{"id": id}}
	}
	inv := BuildInventory([]Host{host("old", "new"), host("new", "")}, nil)
	assert.Equal(t, map[string]map[string]any{"app01": {"id": "new"}}, inv.Meta.HostVars)
	assert.Equal(t, []string{"app01"}, inv.Groups["type_vm"].Hosts)
	require.Len(t, inv.Meta.Warnings, 1)
	assert.Contains(t, inv.Meta.Warnings[0], "vm CI old, which CI new replaced")

	inv = BuildInventory([]Host{host("a", "b"), host("b", "c"), host("c", "a")}, nil)
	assert.Equal(t, map[string]map[string]any{"app01": {"id": "a"}}, inv.Meta.HostVars)
	assert.Len(t, inv.Meta.Warnings, 2)
}

func TestLoadPaths(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte(`# SPDX-License-Identifier: AGPL-3.0-only
kind: config_context
name: global-base
scope_kind: global
data:
  ntp_servers: [ntp1.example.local]
  sshd:
    permit_root_login: false
---
kind: config_context
name: env-prod
scope_kind: environment
scope_value: prod
weight: 5
data: {log_level: warn}
`), 0o600))
	cs, err := LoadPaths(dir)
	require.NoError(t, err)
	require.Len(t, cs, 2)
	assert.Equal(t, "global-base", cs[0].Name)
	assert.JSONEq(t, `{"ntp_servers":["ntp1.example.local"],"sshd":{"permit_root_login":false}}`, string(cs[0].Data))
	assert.Equal(t, 5, cs[1].Weight)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.yml"), []byte("kind: config_context\nname: env-prod\nscope_kind: global\n"), 0o600))
	_, err = LoadPaths(dir)
	assert.ErrorContains(t, err, "also defined")

	_, err = Parse("x", []byte("kind: ci_type\nname: vm\n"))
	assert.ErrorContains(t, err, "kind must be")
	_, err = Parse("x", []byte("kind: config_context\nname: x\nscope_kind: global\nbogus: 1\n"))
	assert.ErrorContains(t, err, "unknown field")
}

func TestMarshalYAMLRoundTrips(t *testing.T) {
	in := []Context{
		{Name: "global-base", Description: "Defaults: every host", ScopeKind: ScopeGlobal,
			Data: json.RawMessage(`{"ntp":{"servers":["ntp1.example.local"],"iburst":true},"motd":"Managed by ngcdb","limits":{"n":16,"ratio":0.5,"none":null}}`)},
		{Name: "engine-pg", ScopeKind: ScopeAttribute, ScopeKey: "db_engine", ScopeValue: "postgres", Weight: -5, Data: json.RawMessage(`{}`)},
		{Name: "app01-only", ScopeKind: ScopeInstanceAlias, ScopeValue: "0B6C1F7E-1D2A-4C55-9A3E-6F1F0F7A2B10", Weight: 10,
			Data: json.RawMessage(`{"yes_string":"yes","on":"on","number_string":"0123","multi":"a\nb"}`)},
	}
	b, err := MarshalYAML(in)
	require.NoError(t, err)
	out, err := Parse("export", b)
	require.NoError(t, err, string(b))
	require.Len(t, out, len(in))
	for i := range in {
		assert.True(t, Same(in[i], out[i]), "%s round-trips:\n%s", in[i].Name, b)
	}
	assert.Contains(t, string(b), "scope_kind: instance\n", "the old scope kind name is written as the new one")
	assert.True(t, strings.HasPrefix(string(b), "kind: config_context\nname: global-base\n"), string(b))

	empty, err := MarshalYAML(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
}
