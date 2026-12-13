// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	p := Policy{Name: "backup-daily", Type: "vm", Statuses: []string{"stale", "active", "active"},
		Selector: []string{" intended.backup_policy:eq:daily-30d ", ""}, Require: []string{"observed.last_backup_at:ge:now-26h"}}
	require.NoError(t, p.Check())
	assert.Equal(t, []string{"active", "stale"}, p.Statuses)
	assert.Equal(t, []string{"intended.backup_policy:eq:daily-30d"}, p.Selector)
	assert.Equal(t, []string{"active", "stale"}, p.CoveredStatuses())

	bad := Policy{Name: "Bad Name", Type: "VM", Statuses: []string{"retired"}}
	err := bad.Check()
	require.Error(t, err)
	for _, want := range []string{"name", "type", "retired", "require"} {
		assert.Contains(t, err.Error(), want)
	}
}

func TestSeverity(t *testing.T) {
	p := Policy{Name: "x", Require: []string{"observed.k:exists"}}
	require.NoError(t, p.Check())
	assert.Equal(t, DefaultSeverity, p.Severity)
	p.Severity = "urgent"
	assert.ErrorContains(t, p.Check(), `severity "urgent"`)
	assert.Less(t, SeverityRank("critical"), SeverityRank("low"))
	assert.Equal(t, len(Severities), SeverityRank("urgent"))

	a := Policy{Name: "x", Require: []string{"observed.k:exists"}}
	b := a
	b.Severity = "medium"
	assert.True(t, Same(a, b), "empty is the default")
	b.Severity = "high"
	assert.False(t, Same(a, b))
}

func TestDefaultStatuses(t *testing.T) {
	assert.Equal(t, []string{"active"}, Policy{}.CoveredStatuses())
}

func TestSameIgnoresServerFieldsAndNil(t *testing.T) {
	a := Policy{Name: "x", Require: []string{"observed.k:exists"}}
	b := Policy{ID: "00000000-0000-4000-8000-000000000001", Name: "x", Selector: []string{}, Statuses: []string{},
		Require: []string{"observed.k:exists"}}
	assert.True(t, Same(a, b))
	b.Require = []string{"observed.k:missing"}
	assert.False(t, Same(a, b))
}

func TestParseRoundTrip(t *testing.T) {
	src := `# SPDX-License-Identifier: AGPL-3.0-only
kind: policy
name: backup-weekly
type: vm
severity: high
statuses: [active, stale]
selector: ["intended.backup_policy:eq:weekly-8w"]
require: ["observed.last_backup_at:ge:now-8d"]
---
kind: policy
name: no-drift
description: Nothing drifts.
require: ["observed.os:exists"]
`
	ps, err := Parse("p.yaml", []byte(src))
	require.NoError(t, err)
	require.Len(t, ps, 2)
	assert.Equal(t, "weekly-8w", ps[0].Selector[0][len("intended.backup_policy:eq:"):])
	assert.Equal(t, "high", ps[0].Severity)
	assert.Equal(t, "medium", ps[1].Severity)

	out, err := MarshalYAML(ps)
	require.NoError(t, err)
	again, err := Parse("again.yaml", out)
	require.NoError(t, err)
	require.Len(t, again, 2)
	for i := range ps {
		assert.True(t, Same(ps[i], again[i]), string(out))
	}
	assert.Contains(t, string(out), "severity: high\n")
	assert.Equal(t, 1, bytes.Count(out, []byte("severity:")), "medium, the default, is left out")
}

func TestParseRejects(t *testing.T) {
	_, err := Parse("p.yaml", []byte("kind: config_context\nname: x\n"))
	assert.ErrorContains(t, err, `kind must be "policy"`)
	_, err = Parse("p.yaml", []byte("kind: policy\nname: x\nrequire: [a:exists]\nmatch: any\n"))
	assert.ErrorContains(t, err, "unknown field")
	_, err = Parse("p.yaml", []byte("kind: policy\nname: x\n"))
	assert.ErrorContains(t, err, "require")
}

func TestExamplePolicies(t *testing.T) {
	ps, err := LoadPaths(filepath.Join("..", "..", "examples", "policies"))
	require.NoError(t, err)
	var names []string
	for _, p := range ps {
		names = append(names, p.Name)
	}
	assert.Equal(t, []string{"agent-on-proxmox-vms", "agent-on-proxmox-nodes", "agent-up-to-date", "backup-policy-set", "backup-daily", "backup-weekly",
		"backup-scheduled", "backup-verified", "backup-datastore-space",
		"endpoint-protection", "server-has-management-controller", "idrac-firmware-minimum",
		"service-principal-credentials", "service-principal-has-dependants"}, names)
}

func TestTypesNormalize(t *testing.T) {
	p := Policy{Name: "x", Types: []string{"vm", " server", "vm"}, Require: []string{"observed.k:exists"}}
	require.NoError(t, p.Check())
	assert.Equal(t, "", p.Type)
	assert.Equal(t, []string{"server", "vm"}, p.Types)
	assert.Equal(t, []string{"server", "vm"}, p.CoveredTypes())
	assert.True(t, p.CoversType("server"))
	assert.False(t, p.CoversType("application"))

	one := Policy{Name: "x", Types: []string{"vm"}, Require: []string{"observed.k:exists"}}
	require.NoError(t, one.Check())
	assert.Equal(t, "vm", one.Type, "a single type is kept in type, so existing files don't change")
	assert.Empty(t, one.Types)
	assert.True(t, Same(one, Policy{Name: "x", Type: "vm", Require: []string{"observed.k:exists"}}))

	both := Policy{Name: "x", Type: "vm", Types: []string{"server"}, Require: []string{"observed.k:exists"}}
	require.NoError(t, both.Check())
	assert.Equal(t, []string{"server", "vm"}, both.Types)

	assert.True(t, Policy{}.CoversType("anything"))
	bad := Policy{Name: "x", Types: []string{"vm", "Server"}, Require: []string{"observed.k:exists"}}
	assert.ErrorContains(t, bad.Check(), `type "Server"`)
}

func TestRequireAnyNormalize(t *testing.T) {
	p := Policy{Name: "x", RequireAny: [][]string{
		{" pkg.falcon-sensor:exists", "pkg.CrowdStrike Windows Sensor:exists", "pkg.falcon-sensor:exists"},
		{"observed.k:exists", ""},
		{"", " "},
	}}
	require.NoError(t, p.Check(), "require_any alone is enough")
	assert.Equal(t, [][]string{{"pkg.falcon-sensor:exists", "pkg.CrowdStrike Windows Sensor:exists"}}, p.RequireAny)
	assert.Equal(t, []string{"observed.k:exists"}, p.Require, "a group of one is a plain requirement")

	q := Policy{Name: "x", Require: []string{"observed.k:exists"},
		RequireAny: [][]string{{"pkg.falcon-sensor:exists", "pkg.CrowdStrike Windows Sensor:exists"}}}
	assert.True(t, Same(p, q))
	q.RequireAny[0] = []string{"pkg.CrowdStrike Windows Sensor:exists", "pkg.falcon-sensor:exists"}
	assert.False(t, Same(p, q), "order is kept as written")

	empty := Policy{Name: "x", RequireAny: [][]string{{""}}}
	assert.ErrorContains(t, empty.Check(), "require")
}

func TestParseRoundTripAnyOf(t *testing.T) {
	src := `kind: policy
name: edr-installed
severity: critical
types: [vm, server]
require_any:
  - ["pkg.falcon-sensor:exists", "pkg.CrowdStrike Windows Sensor:exists"]
`
	ps, err := Parse("p.yaml", []byte(src))
	require.NoError(t, err)
	require.Len(t, ps, 1)
	assert.Equal(t, []string{"server", "vm"}, ps[0].Types)
	assert.Empty(t, ps[0].Require)

	out, err := MarshalYAML(ps)
	require.NoError(t, err)
	assert.Contains(t, string(out), "types: [server, vm]\n")
	assert.Contains(t, string(out), "require_any:\n  - ['pkg.falcon-sensor:exists', 'pkg.CrowdStrike Windows Sensor:exists']\n")
	assert.NotContains(t, string(out), "require:")
	again, err := Parse("again.yaml", out)
	require.NoError(t, err)
	assert.True(t, Same(ps[0], again[0]), string(out))
}
