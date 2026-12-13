// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
)

func TestPlacedTypes(t *testing.T) {
	types := []schema.CIType{
		{Name: "application", AttributeSchema: json.RawMessage(`{"type": "object", "x-ngcdb-placed-via": "deployed_on",
			"x-ngcdb-name-keys": ["name", "processes", "services"],
			"properties": {"processes": {"type": "array", "items": {"type": "string"}}, "services": {"type": "array", "items": {"type": "string"}}}}`)},
		{Name: "vm", AttributeSchema: json.RawMessage(`{"type": "object", "properties": {"services": {"type": "array", "items": {"type": "object"}}}}`)},
		{Name: "container", AttributeSchema: json.RawMessage(`{"type": "object", "properties": {"processes": {"type": "array", "items": {"type": "string"}}}}`)},
		{Name: "endpoint", AttributeSchema: json.RawMessage(`{"type": "object", "x-ngcdb-placed-via": "nowhere"}`)},
	}
	rels := []schema.RelationshipType{{Name: "deployed_on", FromTypes: []string{"application"}, ToTypes: []string{"vm", "container"}}}
	pts := placedTypes(types, rels)
	require.Len(t, pts, 1)
	assert.Equal(t, "application", pts[0].ct.Name)
	assert.Equal(t, []string{"processes", "services"}, pts[0].nameKeys)
	assert.Equal(t, map[string][]string{"vm": {"services"}}, pts[0].hostLists, "a list of strings is no host list")
}

func TestBuildProposals(t *testing.T) {
	pt := placedType{ct: schema.CIType{Name: "application"}, rel: schema.RelationshipType{Name: "deployed_on"}}
	host := func(id, name string, entries ...string) hostList {
		h := hostList{host: CIRef{ID: id, Type: "vm", Name: name, Status: "active"}, list: "services", env: json.RawMessage(`"prod"`)}
		for _, e := range entries {
			h.entries = append(h.entries, json.RawMessage(e))
		}
		return h
	}
	pg := `{"name": "postgresql.service", "display_name": "PostgreSQL", "process": "postgres"}`
	hosts := []hostList{
		host("h1", "db01", pg, `{"name": "zabbix-agent2.service"}`, `{"name": "cron.service", "process": "cron"}`),
		host("h2", "db02", pg, `{"name": "zabbix-agent2.service"}`, `{"name": ""}`, `not json`),
		host("h3", "db03", pg, pg), // a repeat counts once
		host("h4", "app01", `{"name": "MSSQLSERVER", "process": "sqlservr"}`, `{"name": "Nightly", "process": "cron"}`),
	}
	comp := func(id, name string, known []string, placed ...string) component {
		c := component{ref: CIRef{ID: id, Type: "application", Name: name, Status: "active"}, known: map[string]bool{}, placed: map[string]bool{}}
		c.known[name] = true
		for _, k := range known {
			c.known[k] = true
		}
		for _, h := range placed {
			c.placed[h] = true
		}
		return c
	}
	comps := []component{
		comp("c1", "orders db", []string{"postgres"}, "h1"),        // claims postgres on db01 by process
		comp("c2", "jobs", []string{"cron.service", "cron"}, "h1"), // claims cron on db01
		comp("c3", "reporting", []string{"sqlservr"}),              // placed nowhere: a candidate
	}
	comps[2].env = json.RawMessage(`"prod"`)
	ps, hidden := buildProposals(pt, hosts, comps, map[string]bool{"application/zabbix-agent2.service@h2": true})
	assert.Equal(t, 1, hidden)
	byKey := map[string]PlacementProposal{}
	for _, p := range ps {
		byKey[p.Key] = p
	}
	assert.Equal(t, "application/postgresql.service", ps[0].Key, "the most hosts first")

	p := byKey["application/postgresql.service"]
	require.Len(t, p.Hosts, 2)
	assert.Equal(t, []string{"db02", "db03"}, []string{p.Hosts[0].Name, p.Hosts[1].Name})
	assert.Equal(t, "application/postgresql.service@h2", p.Hosts[0].Key)
	assert.JSONEq(t, `"prod"`, string(p.Hosts[0].Environment))
	assert.Equal(t, "PostgreSQL", p.DisplayName)
	assert.Equal(t, "deployed_on", p.Relationship)
	assert.Equal(t, "services", p.List)
	assert.Equal(t, []string{"orders db"}, refNames(p.Components), "placed elsewhere: more hosts of it")

	z := byKey["application/zabbix-agent2.service"]
	require.Len(t, z.Hosts, 1, "dismissed on db02 only")
	assert.Equal(t, "db01", z.Hosts[0].Name)
	assert.Empty(t, z.Components)

	m := byKey["application/mssqlserver"]
	require.Len(t, m.Hosts, 1)
	assert.Equal(t, "MSSQLSERVER", m.Name)
	assert.Equal(t, []string{"reporting"}, refNames(m.Components))
	assert.JSONEq(t, `"prod"`, string(m.Components[0].Environment), "with its environment")

	n := byKey["application/nightly"]
	assert.Equal(t, []string{"jobs"}, refNames(n.Components), "known by its process")
	_, ok := byKey["application/cron.service"]
	assert.False(t, ok, "claimed on db01")
	assert.Len(t, ps, 4)

	ps, hidden = buildProposals(pt, hosts, comps, map[string]bool{"application/postgresql.service": true})
	assert.Equal(t, 2, hidden, "a whole proposal: each host counts")
	assert.Len(t, ps, 3)
}

func refNames(refs []ProposalComponent) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.Name)
	}
	return out
}

func TestGlobMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, s string
		want       bool
	}{
		{"googleupdater*", "googleupdaterservice159.0.8140.0", true},
		{"googleupdater*", "googleupdater", true},
		{"googleupdater*", "agoogleupdater", false},
		{"microsoft defender*", "microsoft defender antivirus service", true},
		{"*anti-cheat*", "denuvo anti-cheat update service", true},
		{"*anti-cheat*", "easyanticheat", false},
		{"*service", "wslservice", true},
		{"*service", "wslservice2", false},
		{"edge*update*", "edgeupdatem", true},
		{"a*a", "a", false},
		{"exact", "exact", true},
		{"exact", "exactly", false},
	} {
		assert.Equal(t, tc.want, GlobMatch(tc.pattern, tc.s), "%q ~ %q", tc.pattern, tc.s)
	}
}

func TestCheckPlacementKey(t *testing.T) {
	for key, ok := range map[string]bool{
		"application/uhssvc":            true,
		"application/uhssvc@" + "h1":    true,
		"application/googleupdater*":    true,
		"application/*anti-cheat*":      true,
		"application/*":                 false,
		"application/ab*":               false,
		"application/googleupdater*@h1": false,
		"uhssvc":                        false,
		"Application/uhssvc":            false,
		"application/":                  false,
	} {
		assert.Equal(t, ok, checkPlacementKey(key) == nil, key)
	}
}

func TestBuildProposalsPatterns(t *testing.T) {
	pt := placedType{ct: schema.CIType{Name: "application"}, rel: schema.RelationshipType{Name: "deployed_on"}}
	h := hostList{host: CIRef{ID: "h1", Type: "server", Name: "desktop"}, list: "services", entries: []json.RawMessage{
		json.RawMessage(`{"name": "GoogleUpdaterService159.0.8140.0", "display_name": "Google Updater Service"}`),
		json.RawMessage(`{"name": "WinDefend", "display_name": "Microsoft Defender Antivirus Service"}`),
		json.RawMessage(`{"name": "mdcoresvc", "display_name": "Microsoft Defender Core Service"}`),
		json.RawMessage(`{"name": "steam client service", "display_name": "Steam Client Service"}`),
	}}
	ps, hidden := buildProposals(pt, []hostList{h}, nil, map[string]bool{
		"application/googleupdater*":      true, // by name
		"application/microsoft defender*": true, // by display name
		"container/steam*":                true, // another type's pattern
	})
	assert.Equal(t, 3, hidden)
	require.Len(t, ps, 1)
	assert.Equal(t, "application/steam client service", ps[0].Key)
}
