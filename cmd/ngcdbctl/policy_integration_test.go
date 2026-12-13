// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/store"
)

// TestBackupCompliance applies the example backup policies with ngcdbctl
// and checks which VMs they flag: backup compliance is data, with no code
// that knows about backups.
func TestBackupCompliance(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	vm := func(name, intended, observed string) store.CI {
		return c.createCI(fmt.Sprintf(`{"type":"vm","name":%q,"intended":{"environment":"prod"%s},"observed":{%s}}`,
			name, intended, observed))
	}
	daily := `,"backup_policy":"daily-30d"`
	ok := vm("vm-ok", daily, fmt.Sprintf(`"last_backup_at":%q,"last_backup_verify":"ok","last_verified_backup_at":%q,"backup_scheduled":true`,
		ts(2*time.Hour), ts(2*time.Hour)))
	old := vm("vm-old", daily, fmt.Sprintf(`"last_backup_at":%q,"last_backup_verify":"ok","last_verified_backup_at":%q,"backup_scheduled":true`,
		ts(72*time.Hour), ts(72*time.Hour)))
	vm("vm-never", daily, "")
	vm("vm-verify", daily, fmt.Sprintf(`"last_backup_at":%q,"last_backup_verify":"failed"`, ts(time.Hour)))
	vm("vm-exempt", `,"backup_policy":"none-approved"`, "")
	vm("vm-unset", "", "")
	gone := vm("vm-gone", daily, "")
	c.call(http.MethodDelete, "/api/v1/cis/"+gone.ID, "", http.StatusOK, nil) // retired: never checked

	dir := filepath.Join("..", "..", "examples", "policies", "backup.yaml") // the backup set alone
	out := ctl(t, srv, "policy", "apply", dir)
	assert.Contains(t, out, "policy backup-daily: created")
	out = ctl(t, srv, "policy", "apply", dir)
	assert.Contains(t, out, "policy backup-daily: unchanged")
	assert.NotContains(t, out, "created")
	out = ctl(t, srv, "policy", "diff", dir)
	assert.NotContains(t, out, ": changed")
	assert.NotContains(t, out, ": new")

	var rep api.ComplianceReport
	c.call(http.MethodGet, "/api/v1/compliance", "", http.StatusOK, &rep)
	got := map[string]store.PolicyResult{}
	for _, p := range rep.Policies {
		got[p.Policy] = p
	}
	failing := func(p string) map[string][]store.FailedRequirement {
		m := map[string][]store.FailedRequirement{}
		for _, f := range got[p].Failures {
			m[f.CI.Name] = f.Failed
		}
		return m
	}

	set := got["backup-policy-set"]
	assert.Equal(t, []int{6, 5, 1}, []int{set.Checked, set.Passed, set.Failed})
	assert.Contains(t, failing("backup-policy-set"), "vm-unset")

	d := got["backup-daily"]
	assert.Equal(t, []int{4, 1, 3}, []int{d.Checked, d.Passed, d.Failed})
	f := failing("backup-daily")
	require.Len(t, f["vm-old"], 1)
	assert.Equal(t, "observed.last_backup_at:ge:now-26h", f["vm-old"][0].Require)
	assert.JSONEq(t, fmt.Sprintf("%q", ts(72*time.Hour)), string(f["vm-old"][0].Value))
	require.Len(t, f["vm-never"], 2, "no backup and no verification")
	assert.JSONEq(t, "null", string(f["vm-never"][0].Value))
	require.Len(t, f["vm-verify"], 1)
	assert.JSONEq(t, `"failed"`, string(f["vm-verify"][0].Value))
	assert.NotContains(t, f, "vm-exempt")
	assert.NotContains(t, f, "vm-gone")

	assert.Zero(t, got["backup-weekly"].Checked)
	// "none-approved" and unset are not covered; no job takes vm-never or
	// vm-verify.
	sch := got["backup-scheduled"]
	assert.Equal(t, []int{4, 2, 2}, []int{sch.Checked, sch.Passed, sch.Failed})

	// One policy by name.
	c.call(http.MethodGet, "/api/v1/compliance?policy=backup-weekly", "", http.StatusOK, &rep)
	require.Len(t, rep.Policies, 1)
	c.call(http.MethodGet, "/api/v1/compliance?policy=nope", "", http.StatusNotFound, nil)

	// A preview evaluates an unsaved definition like a stored one, and
	// stores nothing (the UI's policy editor shows it as you type).
	var pv api.PolicyPreview
	c.call(http.MethodPost, "/api/v1/compliance/preview",
		`{"type":"vm","selector":["intended.backup_policy:eq:daily-30d"],"require":["observed.last_backup_at:ge:now-26h","observed.last_backup_verify:ne:failed"]}`,
		http.StatusOK, &pv)
	assert.Equal(t, "preview", pv.Result.Policy)
	assert.Equal(t, []int{4, 1, 3}, []int{pv.Result.Checked, pv.Result.Passed, pv.Result.Failed})
	assert.Equal(t, d.Failures, pv.Result.Failures)
	var pe struct{ Details []string }
	c.call(http.MethodPost, "/api/v1/compliance/preview", `{"type":"vm","require":["observed.last_backup_verify:eq:broken"]}`,
		http.StatusUnprocessableEntity, &pe)
	assert.Contains(t, fmt.Sprint(pe.Details), `"broken" is not an allowed value`)
	c.call(http.MethodPost, "/api/v1/compliance/preview", `{"require":[]}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodGet, "/api/v1/policies/preview", "", http.StatusNotFound, nil)

	// Per CI.
	var cc api.CIComplianceReport
	c.call(http.MethodGet, "/api/v1/cis/"+old.ID+"/compliance", "", http.StatusOK, &cc)
	require.Len(t, cc.Policies, 4) // backup-policy-set, -daily, -scheduled, -verified
	assert.Equal(t, "backup-daily", cc.Policies[0].Policy, "most severe first, then by name")
	assert.False(t, cc.Policies[0].Compliant)
	for _, p := range cc.Policies[1:] {
		assert.True(t, p.Compliant, p.Policy)
	}
	c.call(http.MethodGet, "/api/v1/cis/"+ok.ID+"/compliance", "", http.StatusOK, &cc)
	for _, p := range cc.Policies {
		assert.True(t, p.Compliant, p.Policy)
	}

	// The report command, for a scheduled job.
	var buf bytes.Buffer
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "policy", "report", "-exit-code", "backup-daily"}, &buf)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
	assert.Contains(t, buf.String(), "policy backup-daily (high): 4 checked, 1 passed, 3 failed")
	assert.Contains(t, buf.String(), "vm/vm-old [active]: observed.last_backup_at:ge:now-26h (value: ")
	buf.Reset()
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "policy", "report", "-exit-code", "backup-weekly"}, &buf)
	require.NoError(t, err)
	assert.Zero(t, code, buf.String())

	// Fixing the VM fixes the result, with no policy change.
	c.call(http.MethodPost, "/api/v1/cis/"+old.ID+"/attributes",
		fmt.Sprintf(`{"kind":"observed","source":"proxmox-backup","values":{"last_backup_at":%q}}`, ts(time.Hour)), http.StatusOK, nil)
	c.call(http.MethodGet, "/api/v1/cis/"+old.ID+"/compliance", "", http.StatusOK, &cc)
	assert.True(t, cc.Policies[0].Compliant)

	// History and export.
	var h []store.Change
	c.call(http.MethodGet, "/api/v1/policies/backup-daily/history", "", http.StatusOK, &h)
	require.Len(t, h, 1)
	assert.Equal(t, "ngcdbctl", h[0].Source)
	exported := ctl(t, srv, "policy", "export", "backup-daily")
	assert.Contains(t, exported, "kind: policy\nname: backup-daily\n")
	assert.Contains(t, exported, "- observed.last_backup_at:ge:now-26h")

	// Prune: the files hold one policy, so the others go.
	tmp := t.TempDir()
	writeFile(t, tmp, "p.yaml", exported)
	out = ctl(t, srv, "policy", "apply", "-prune", tmp)
	assert.Contains(t, out, "policy backup-weekly: deleted")
	assert.Contains(t, out, "policy backup-policy-set: deleted")
	var ps []json.RawMessage
	c.call(http.MethodGet, "/api/v1/policies", "", http.StatusOK, &ps)
	assert.Len(t, ps, 1)

	// ngcdb is the source of truth: a deleted policy can be restored from
	// change_log, and its history follows the name across delete and restore.
	var deleted []store.DeletedPolicy
	c.call(http.MethodGet, "/api/v1/policies?deleted=true", "", http.StatusOK, &deleted)
	require.Len(t, deleted, 5)
	weekly := deleted[4] // by name: backup-datastore-space, -policy-set, -scheduled, -verified, -weekly
	assert.Equal(t, "backup-weekly", weekly.Definition.Name)
	assert.Equal(t, "vm", weekly.Definition.Type)
	assert.Equal(t, []string{"intended.backup_policy:eq:weekly-8w"}, weekly.Definition.Selector)
	assert.Equal(t, []string{"observed.last_backup_at:ge:now-8d"}, weekly.Definition.Require)
	assert.Equal(t, "ngcdbctl", weekly.Source)
	assert.False(t, weekly.DeletedAt.IsZero())
	c.call(http.MethodGet, "/api/v1/policies/backup-weekly/history", "", http.StatusOK, &h)
	require.Len(t, h, 2, "a deleted policy's history still answers")
	assert.Equal(t, "delete", h[0].Op)

	body, err := json.Marshal(weekly.Definition)
	require.NoError(t, err)
	c.call(http.MethodPut, "/api/v1/policies/backup-weekly", string(body), http.StatusCreated, nil)
	c.call(http.MethodGet, "/api/v1/policies?deleted=true", "", http.StatusOK, &deleted)
	require.Len(t, deleted, 4, "a restored policy is no longer listed as deleted")
	for _, d := range deleted {
		assert.NotEqual(t, "backup-weekly", d.Definition.Name)
	}
	c.call(http.MethodGet, "/api/v1/policies/backup-weekly/history", "", http.StatusOK, &h)
	require.Len(t, h, 3)
	assert.Equal(t, []string{"create", "delete", "create"}, []string{h[0].Op, h[1].Op, h[2].Op})
	assert.NotEqual(t, h[0].EntityID, h[2].EntityID, "the restored policy has a new id")
	c.call(http.MethodGet, "/api/v1/policies/never-existed/history", "", http.StatusNotFound, nil)
}

// TestPolicyValidation checks that a policy whose filters can't mean
// anything is refused with every problem listed.
func TestPolicyValidation(t *testing.T) {
	_, c, _ := newConfigServer(t)
	put := func(body string) string {
		var e struct{ Details []string }
		c.call(http.MethodPut, "/api/v1/policies/p", body, http.StatusUnprocessableEntity, &e)
		b, _ := json.Marshal(e.Details)
		return string(b)
	}
	got := put(`{"type":"vm","selector":["intended.backup_polcy:eq:daily-30d"],
		"require":["observed.last_backup_verify:eq:broken","observed.last_backup_at:ge:now-26x","nonsense"]}`)
	assert.Contains(t, got, `no attribute \"backup_polcy\" on type vm`)
	assert.Contains(t, got, `\"broken\" is not an allowed value of last_backup_verify`)
	assert.Contains(t, got, `\"now-26x\" is not a time`)
	assert.Contains(t, got, `must look like [kind.]key:op[:value]`)

	assert.Contains(t, put(`{"type":"nope","require":["observed.os:exists"]}`), `no CI type \"nope\"`)
	assert.Contains(t, put(`{"require":[]}`), "require needs at least one filter")
	// Without a type, a key any type has is fine.
	c.call(http.MethodPut, "/api/v1/policies/p", `{"require":["observed.os:exists"]}`, http.StatusCreated, nil)
	c.call(http.MethodPut, "/api/v1/policies/q", `{"name":"other","require":["observed.os:exists"]}`, http.StatusBadRequest, nil)
	c.call(http.MethodDelete, "/api/v1/policies/p", "", http.StatusNoContent, nil)
	c.call(http.MethodGet, "/api/v1/policies/p", "", http.StatusNotFound, nil)
}

// TestPolicySeverity checks severities: medium by default, an unknown one
// refused, most severe first for a CI and in the report, which
// -min-severity narrows; YAML leaves the default out.
func TestPolicySeverity(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	vm := c.createCI(`{"type":"vm","name":"vm-01"}`)

	var e struct{ Details []string }
	c.call(http.MethodPut, "/api/v1/policies/p", `{"severity":"urgent","require":["observed.os:exists"]}`,
		http.StatusUnprocessableEntity, &e)
	assert.Contains(t, fmt.Sprint(e.Details), `severity "urgent" must be one of`)

	var p struct{ Severity string }
	c.call(http.MethodPut, "/api/v1/policies/a-vcpus", `{"type":"vm","require":["observed.vcpus:exists"]}`, http.StatusCreated, &p)
	c.call(http.MethodGet, "/api/v1/policies/a-vcpus", "", http.StatusOK, &p)
	assert.Equal(t, "medium", p.Severity)
	c.call(http.MethodPut, "/api/v1/policies/a-vcpus", `{"type":"vm","severity":"low","require":["observed.vcpus:exists"]}`, http.StatusOK, nil)
	c.call(http.MethodPut, "/api/v1/policies/z-antivirus", `{"type":"vm","severity":"critical","require":["observed.os:exists"]}`, http.StatusCreated, nil)

	var h []store.Change
	c.call(http.MethodGet, "/api/v1/policies/a-vcpus/history", "", http.StatusOK, &h)
	require.Len(t, h, 2)
	require.Len(t, h[0].Diff, 1)
	assert.Equal(t, "severity", h[0].Diff[0].Field)

	var cc api.CIComplianceReport
	c.call(http.MethodGet, "/api/v1/cis/"+vm.ID+"/compliance", "", http.StatusOK, &cc)
	require.Len(t, cc.Policies, 2)
	assert.Equal(t, []string{"z-antivirus", "a-vcpus"}, []string{cc.Policies[0].Policy, cc.Policies[1].Policy}, "most severe first")
	assert.Equal(t, "critical", cc.Policies[0].Severity)

	var buf bytes.Buffer
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "policy", "report", "-exit-code"}, &buf)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
	assert.Less(t, bytes.Index(buf.Bytes(), []byte("policy z-antivirus (critical)")), bytes.Index(buf.Bytes(), []byte("policy a-vcpus (low)")))
	buf.Reset()
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "policy", "report", "-exit-code", "-min-severity", "high", "a-vcpus"}, &buf)
	require.NoError(t, err)
	assert.Zero(t, code, "a low policy failing is under -min-severity high")
	assert.Empty(t, buf.String())
	code, _ = run([]string{"-url", srv.URL, "-token", testToken, "policy", "report", "-min-severity", "urgent"}, &buf)
	assert.Equal(t, 2, code)

	exported := ctl(t, srv, "policy", "export")
	assert.Contains(t, exported, "name: z-antivirus\nseverity: critical\n")
	assert.Contains(t, exported, "severity: low\n")
	c.call(http.MethodPut, "/api/v1/policies/a-vcpus", `{"type":"vm","severity":"medium","require":["observed.vcpus:exists"]}`, http.StatusOK, nil)
	assert.NotContains(t, ctl(t, srv, "policy", "export", "a-vcpus"), "severity", "the default goes unsaid")
}

// TestRelationshipCompliance checks rel. filters: "every VM runs on a
// server" is a policy, not a required field, and a filter on a
// relationship the covered types can't have is refused.
func TestRelationshipCompliance(t *testing.T) {
	_, c, _ := newConfigServer(t)
	hv := c.createCI(`{"type":"server","name":"hv-01"}`)
	placed := c.createCI(`{"type":"vm","name":"vm-placed"}`)
	c.createCI(`{"type":"vm","name":"vm-loose"}`)
	c.call(http.MethodPost, "/api/v1/relationships",
		fmt.Sprintf(`{"type":"runs_on","from_ci":%q,"to_ci":%q,"kind":"observed"}`, placed.ID, hv.ID),
		http.StatusCreated, nil)

	c.call(http.MethodPut, "/api/v1/policies/vm-placed",
		`{"name":"vm-placed","type":"vm","require":["rel.runs_on:exists"]}`, http.StatusCreated, nil)
	c.call(http.MethodPut, "/api/v1/policies/hv-hosts",
		`{"name":"hv-hosts","type":"server","require":["observed.rel.hosts:ge:1","rel.hosts:contains:VM-PLACED"]}`, http.StatusCreated, nil)
	c.call(http.MethodPut, "/api/v1/policies/bad",
		`{"name":"bad","type":"server","require":["rel.runs_on:exists"]}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodPut, "/api/v1/policies/bad",
		`{"name":"bad","type":"vm","require":["rel.runs_on:gt:many"]}`, http.StatusUnprocessableEntity, nil)

	var rep api.ComplianceReport
	c.call(http.MethodGet, "/api/v1/compliance", "", http.StatusOK, &rep)
	require.Len(t, rep.Policies, 2)
	hosts, vms := rep.Policies[0], rep.Policies[1]
	assert.Equal(t, []int{1, 1, 0}, []int{hosts.Checked, hosts.Passed, hosts.Failed})
	assert.Equal(t, []int{2, 1, 1}, []int{vms.Checked, vms.Passed, vms.Failed})
	require.Len(t, vms.Failures, 1)
	assert.Equal(t, "vm-loose", vms.Failures[0].CI.Name)
	assert.JSONEq(t, `[]`, string(vms.Failures[0].Failed[0].Value))

	var cc api.CIComplianceReport
	c.call(http.MethodGet, "/api/v1/cis/"+placed.ID+"/compliance", "", http.StatusOK, &cc)
	require.Len(t, cc.Policies, 1)
	assert.True(t, cc.Policies[0].Compliant)

	// The same filter in GET /api/cis, without links in the response.
	var cis []map[string]any
	c.call(http.MethodGet, "/api/v1/cis?type=vm&filter=rel.runs_on:missing", "", http.StatusOK, &cis)
	require.Len(t, cis, 1)
	assert.Equal(t, "vm-loose", cis[0]["name"])
	assert.NotContains(t, cis[0], "relationships")
}

// TestPackageCompliance checks a target version as a policy on packages
// (pkg.<name>), with the versions the hosts report: one is behind, one
// has an old copy beside the new one, one lacks the package.
func TestPackageCompliance(t *testing.T) {
	_, c, _ := newConfigServer(t)
	host := func(name string, versions ...string) string {
		pkgs := []map[string]string{}
		for _, v := range versions {
			pkgs = append(pkgs, map[string]string{"name": "Example Service", "version": v, "arch": "x64"})
		}
		b, _ := json.Marshal(map[string]any{"mode": "snapshot", "scope": map[string]string{"host": name},
			"items": []map[string]any{{"type": "vm", "name": name, "identity": map[string]string{"fqdn": name + ".example.local"}, "packages": pkgs}}})
		return string(b)
	}
	for name, vs := range map[string][]string{"rec01": {"25.2.1"}, "rec02": {"25.1.9"}, "rec03": {"25.1.9", "25.2.1"}, "web01": nil} {
		c.call(http.MethodPost, "/api/v1/ingest/agent", host(name, vs...), http.StatusOK, nil)
	}

	c.call(http.MethodPut, "/api/v1/policies/service-25-2",
		`{"name":"service-25-2","type":"vm","selector":["pkg.example service:exists"],"require":["pkg.Example Service:ge:25.2"]}`, http.StatusCreated, nil)
	c.call(http.MethodPut, "/api/v1/policies/bad",
		`{"name":"bad","type":"vm","require":["pkg.Example Service:ge"]}`, http.StatusUnprocessableEntity, nil)

	var rep api.ComplianceReport
	c.call(http.MethodGet, "/api/v1/compliance", "", http.StatusOK, &rep)
	require.Len(t, rep.Policies, 1)
	p := rep.Policies[0]
	assert.Equal(t, []int{3, 1, 2}, []int{p.Checked, p.Passed, p.Failed}, "web01 lacks the package, so it isn't covered")
	failed := map[string]string{}
	for _, f := range p.Failures {
		failed[f.CI.Name] = string(f.Failed[0].Value)
	}
	assert.JSONEq(t, `["25.1.9"]`, failed["rec02"])
	assert.JSONEq(t, `["25.1.9","25.2.1"]`, failed["rec03"], "every installed copy must meet it")

	var cis []map[string]any
	c.call(http.MethodGet, "/api/v1/cis?type=vm&filter=pkg.Example%20Service:missing", "", http.StatusOK, &cis)
	require.Len(t, cis, 1)
	assert.Equal(t, "web01", cis[0]["name"])
}

// TestAnyOfCompliance checks a policy over several types with a group of
// alternatives: an EDR sensor is installed on every vm and server, under
// its Linux package name or its Windows program name.
func TestAnyOfCompliance(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	host := func(typ, name string, pkg string) {
		pkgs := []map[string]string{}
		if pkg != "" {
			pkgs = append(pkgs, map[string]string{"name": pkg, "version": "7.20.1", "arch": "x64"})
		}
		b, _ := json.Marshal(map[string]any{"mode": "snapshot", "scope": map[string]string{"host": name},
			"items": []map[string]any{{"type": typ, "name": name, "identity": map[string]string{"fqdn": name + ".example.local"}, "packages": pkgs}}})
		c.call(http.MethodPost, "/api/v1/ingest/agent", string(b), http.StatusOK, nil)
	}
	host("vm", "lin01", "falcon-sensor")
	host("server", "win01", "CrowdStrike Windows Sensor")
	host("vm", "bare01", "Example Service")
	c.createCI(`{"type":"application","name":"app01"}`)

	def := `{"severity":"critical","types":["vm","server"],
		"require_any":[["pkg.falcon-sensor:exists","pkg.CrowdStrike Windows Sensor:exists"]]}`
	var put struct {
		Result     string
		Definition struct {
			Type       string
			Types      []string
			Require    []string
			RequireAny [][]string `json:"require_any"`
		}
	}
	c.call(http.MethodPut, "/api/v1/policies/edr-installed", def, http.StatusCreated, &put)
	assert.Equal(t, []string{"server", "vm"}, put.Definition.Types)
	assert.Empty(t, put.Definition.Type)
	assert.Empty(t, put.Definition.Require)
	c.call(http.MethodPut, "/api/v1/policies/edr-installed", def, http.StatusOK, &put)
	assert.Equal(t, "unchanged", put.Result)

	var rep api.ComplianceReport
	c.call(http.MethodGet, "/api/v1/compliance", "", http.StatusOK, &rep)
	require.Len(t, rep.Policies, 1)
	p := rep.Policies[0]
	assert.Equal(t, []string{"server", "vm"}, p.Types)
	assert.Equal(t, []int{3, 2, 1}, []int{p.Checked, p.Passed, p.Failed}, "the application is not covered")
	require.Len(t, p.Failures, 1)
	assert.Equal(t, "bare01", p.Failures[0].CI.Name)
	require.Len(t, p.Failures[0].Failed, 1)
	g := p.Failures[0].Failed[0]
	assert.Equal(t, "pkg.falcon-sensor:exists or pkg.CrowdStrike Windows Sensor:exists", g.Require)
	require.Len(t, g.AnyOf, 2)
	assert.Equal(t, "pkg.CrowdStrike Windows Sensor:exists", g.AnyOf[1].Require)
	assert.JSONEq(t, `[]`, string(g.AnyOf[0].Value), "no installed versions")

	var buf bytes.Buffer
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "policy", "report", "-exit-code"}, &buf)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
	assert.Contains(t, buf.String(), "vm/bare01 [active]: none of: pkg.falcon-sensor:exists (value: []), pkg.CrowdStrike Windows Sensor:exists (value: [])")

	exported := ctl(t, srv, "policy", "export", "edr-installed")
	assert.Contains(t, exported, "types: [server, vm]\n")
	assert.Contains(t, exported, "require_any:\n  - ['pkg.falcon-sensor:exists', 'pkg.CrowdStrike Windows Sensor:exists']\n")

	// The editor's name suggestions: a substring, ignoring case, with how
	// many CIs have each; an exact name first; none for a name no CI has.
	var names []store.PackageName
	c.call(http.MethodGet, "/api/v1/package-names?q=crowdstrike", "", http.StatusOK, &names)
	assert.Equal(t, []store.PackageName{{Name: "CrowdStrike Windows Sensor", CIs: 1}}, names)
	c.call(http.MethodGet, "/api/v1/package-names?q=e&type=vm", "", http.StatusUnprocessableEntity, nil)
	c.call(http.MethodGet, "/api/v1/package-names?q=sensor&type=vm", "", http.StatusOK, &names)
	assert.Equal(t, []store.PackageName{{Name: "falcon-sensor", CIs: 1}}, names, "only on the types asked")
	c.call(http.MethodGet, "/api/v1/package-names?q=CrowdStrike", "", http.StatusOK, &names)
	assert.NotEqual(t, "CrowdStrike", names[0].Name, "no CI has a package named exactly that")
	c.call(http.MethodGet, "/api/v1/package-names?q=50%25", "", http.StatusOK, &names)
	assert.Empty(t, names, "% is a character, not a wildcard")
	c.call(http.MethodGet, "/api/v1/package-names?q=xx&name=a", "", http.StatusUnprocessableEntity, nil)

	// Filters in a group and every type are checked as for require.
	var e struct{ Details []string }
	c.call(http.MethodPut, "/api/v1/policies/bad", `{"types":["vm","nope"],"require":["observed.os:exists"]}`,
		http.StatusUnprocessableEntity, &e)
	assert.Contains(t, fmt.Sprint(e.Details), `no CI type "nope"`)
	c.call(http.MethodPut, "/api/v1/policies/bad", `{"types":["vm","server"],"require_any":[["observed.os:exists","observed.nokey:exists"]]}`,
		http.StatusUnprocessableEntity, &e)
	assert.Contains(t, fmt.Sprint(e.Details), `require_any: "observed.nokey:exists": no attribute "nokey" on types server, vm`)

	// The preview takes the same definition.
	var prev api.PolicyPreview
	c.call(http.MethodPost, "/api/v1/compliance/preview", def, http.StatusOK, &prev)
	assert.Equal(t, []int{3, 2, 1}, []int{prev.Result.Checked, prev.Result.Passed, prev.Result.Failed})

	// change_log: the new fields on create; an older-style policy's edit
	// logs only what changed.
	var h []store.Change
	c.call(http.MethodGet, "/api/v1/policies/edr-installed/history", "", http.StatusOK, &h)
	require.Len(t, h, 1)
	fields := []string{}
	for _, d := range h[0].Diff {
		fields = append(fields, d.Field)
	}
	assert.Contains(t, fields, "types")
	assert.Contains(t, fields, "require_any")
	c.call(http.MethodPut, "/api/v1/policies/plain", `{"type":"vm","require":["observed.os:exists"]}`, http.StatusCreated, nil)
	c.call(http.MethodGet, "/api/v1/policies/plain/history", "", http.StatusOK, &h)
	for _, d := range h[0].Diff {
		assert.NotContains(t, []string{"types", "require_any"}, d.Field)
	}

	// A deleted policy comes back whole for a restore.
	c.call(http.MethodDelete, "/api/v1/policies/edr-installed", "", http.StatusNoContent, nil)
	var deleted []store.DeletedPolicy
	c.call(http.MethodGet, "/api/v1/policies?deleted=true", "", http.StatusOK, &deleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, []string{"server", "vm"}, deleted[0].Definition.Types)
	assert.Equal(t, [][]string{{"pkg.falcon-sensor:exists", "pkg.CrowdStrike Windows Sensor:exists"}}, deleted[0].Definition.RequireAny)
}

// TestManagementControllerCompliance applies the example controller
// policies: coverage through managed_by, and a firmware minimum that
// compares versions (7.9 is older than 7.10), not text.
func TestManagementControllerCompliance(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	hv1 := c.createCI(`{"type":"server","name":"hv-01"}`)
	c.createCI(`{"type":"server","name":"hv-02"}`)
	mc := func(name, product, fw string) store.CI {
		return c.createCI(fmt.Sprintf(`{"type":"management_controller","name":%q,
			"intended":{"address":"192.0.2.21"},
			"observed":{"product":%q,"firmware_version":%q}}`, name, product, fw))
	}
	idrac := mc("hv-01-idrac", "idrac", "7.9.99.00")
	mc("hv-03-idrac", "idrac", "7.10.30.00")
	mc("hv-04-ilo", "ilo", "2.80")
	c.call(http.MethodPost, "/api/v1/relationships",
		fmt.Sprintf(`{"type":"manages","from_ci":%q,"to_ci":%q,"kind":"intended"}`, idrac.ID, hv1.ID),
		http.StatusCreated, nil)

	ctl(t, srv, "policy", "apply", filepath.Join("..", "..", "examples", "policies", "management-controllers.yaml"))
	var rep api.ComplianceReport
	c.call(http.MethodGet, "/api/v1/compliance?policy=server-has-management-controller,idrac-firmware-minimum", "", http.StatusOK, &rep)
	require.Len(t, rep.Policies, 2)
	failed := map[string][]string{}
	for _, p := range rep.Policies {
		for _, f := range p.Failures {
			failed[p.Policy] = append(failed[p.Policy], f.CI.Name)
		}
	}
	assert.Equal(t, []string{"hv-02"}, failed["server-has-management-controller"])
	assert.Equal(t, []string{"hv-01-idrac"}, failed["idrac-firmware-minimum"], "7.9.99 is older than 7.10; the iLO isn't checked")

	// The controller's address is a CI attribute IPAM reads.
	var res struct {
		CIs []struct{ Name string } `json:"cis"`
	}
	c.call(http.MethodGet, "/api/v1/resolve?ip=192.0.2.21", "", http.StatusOK, &res)
	require.NotEmpty(t, res.CIs)
	assert.Equal(t, "hv-01-idrac", res.CIs[0].Name)

	// Sorting the list by firmware compares versions too.
	var list []store.CI
	c.call(http.MethodGet, "/api/v1/cis?type=management_controller&sort=observed.firmware_version", "", http.StatusOK, &list)
	var order []string
	for _, ci := range list {
		order = append(order, ci.Name)
	}
	assert.Equal(t, []string{"hv-04-ilo", "hv-01-idrac", "hv-03-idrac"}, order)
}
