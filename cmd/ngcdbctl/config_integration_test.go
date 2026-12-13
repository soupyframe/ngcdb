// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/config"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// newConfigServer starts an API server on a fresh database with the infra
// schema pack applied through ngcdbctl.
func newConfigServer(t *testing.T) (*httptest.Server, apiClient, *store.Store) {
	t.Helper()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(context.Background(), testToken)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	ctl(t, srv, "schema", "apply", filepath.Join("..", "..", "schema-packs", "infra"))
	return srv, apiClient{t: t, base: srv.URL}, st
}

// ctl runs ngcdbctl against srv and requires success.
func ctl(t *testing.T, srv *httptest.Server, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	code, err := run(append([]string{"-url", srv.URL, "-token", testToken}, args...), &out)
	require.NoError(t, err, out.String())
	require.Zero(t, code, out.String())
	return out.String()
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func (c apiClient) createCI(body string) store.CI {
	c.t.Helper()
	var ci store.CI
	c.call(http.MethodPost, "/api/v1/cis", body, http.StatusCreated, &ci)
	return ci
}

type inventoryDoc map[string]json.RawMessage

func (c apiClient) inventory(path string) inventoryDoc {
	c.t.Helper()
	var inv inventoryDoc
	c.call(http.MethodGet, path, "", http.StatusOK, &inv)
	return inv
}

func (inv inventoryDoc) group(t *testing.T, name string) config.Group {
	t.Helper()
	var g config.Group
	raw, ok := inv[name]
	require.True(t, ok, "group %s missing", name)
	require.NoError(t, json.Unmarshal(raw, &g))
	return g
}

func (inv inventoryDoc) meta(t *testing.T) config.Meta {
	t.Helper()
	var m config.Meta
	require.NoError(t, json.Unmarshal(inv["_meta"], &m))
	return m
}

const contextsYAML = `# SPDX-License-Identifier: AGPL-3.0-only
kind: config_context
name: global-base
scope_kind: global
data:
  ntp:
    servers: [ntp1.example.local, ntp2.example.local]
    iburst: true
  motd: Managed by ngcdb
---
kind: config_context
name: env-prod
scope_kind: environment
scope_value: prod
data:
  ntp:
    servers: [ntp-prod.example.local]
  log_level: warn
---
kind: config_context
name: role-web
scope_kind: role
scope_value: web
data:
  nginx: {workers: 4}
---
kind: config_context
name: tag-pci
scope_kind: tag
scope_value: pci
weight: 10
data:
  log_level: info
`

func TestConfigContextsAndInventory(t *testing.T) {
	srv, c, st := newConfigServer(t)

	app := c.createCI(`{"type":"vm","name":"app01","tags":["pci"],"intended":{"environment":"prod","role":["web"],"fqdn":"app01.example.local","vcpus":2}}`)
	db := c.createCI(`{"type":"vm","name":"db01","intended":{"environment":"prod","role":["db"]},"observed":{"ip_addresses":["192.0.2.20"]}}`)
	c.createCI(`{"type":"server","name":"hv-01","intended":{"environment":"dev"}}`)
	c.createCI(`{"type":"vm","name":"old01","status":"retired","intended":{"environment":"prod"}}`)
	c.createCI(`{"type":"certificate","name":"www.example.com"}`)

	// Apply contexts from YAML; applying again changes nothing.
	dir := t.TempDir()
	writeFile(t, dir, "contexts.yaml", contextsYAML)
	assert.Equal(t, "config_context global-base: created\nconfig_context env-prod: created\n"+
		"config_context role-web: created\nconfig_context tag-pci: created\n", ctl(t, srv, "context", "apply", dir))
	assert.Equal(t, "config_context global-base: unchanged\nconfig_context env-prod: unchanged\n"+
		"config_context role-web: unchanged\nconfig_context tag-pci: unchanged\n", ctl(t, srv, "context", "apply", dir))

	var hist []store.Change
	c.call(http.MethodGet, "/api/v1/config-contexts/env-prod/history", "", http.StatusOK, &hist)
	require.Len(t, hist, 1, "re-applying the same YAML must not write change_log")
	assert.Equal(t, store.OpCreate, hist[0].Op)
	assert.Equal(t, "ngcdbctl", hist[0].Source)
	assert.Equal(t, "token:admin", hist[0].Actor)

	// CRUD over the API.
	var cc config.Context
	c.call(http.MethodPost, "/api/v1/config-contexts",
		fmt.Sprintf(`{"name":"app01-only","scope_kind":"ci","scope_value":%q,"data":{"nginx":{"workers":16}}}`, app.ID),
		http.StatusCreated, &cc)
	assert.NotEmpty(t, cc.ID)
	assert.Equal(t, config.ScopeInstance, cc.ScopeKind, `the old scope kind "ci" is stored as "instance"`)
	c.call(http.MethodPost, "/api/v1/config-contexts", `{"name":"app01-only","scope_kind":"global"}`, http.StatusConflict, nil)
	c.call(http.MethodPost, "/api/v1/config-contexts", `{"name":"bad","scope_kind":"region","scope_value":"eu"}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodPost, "/api/v1/config-contexts", `{"name":"bad","scope_kind":"global","data":{"ngcdb":1}}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodPost, "/api/v1/config-contexts", `{"name":"bad","scope_kind":"global","bogus":1}`, http.StatusBadRequest, nil)
	c.call(http.MethodPost, "/api/v1/config-contexts",
		`{"name":"bad","scope_kind":"instance","scope_value":"00000000-0000-0000-0000-000000000000"}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodPut, "/api/v1/config-contexts/other", `{"name":"role-web","scope_kind":"global"}`, http.StatusBadRequest, nil)

	var put api.PutResult[config.Context]
	c.call(http.MethodPut, "/api/v1/config-contexts/role-db", `{"scope_kind":"role","scope_value":"db","data":{"postgres":{"max_connections":200}}}`,
		http.StatusCreated, &put)
	assert.Equal(t, store.Created, put.Result)
	c.call(http.MethodPut, "/api/v1/config-contexts/role-db", `{"scope_kind":"role","scope_value":"db","data":{"postgres":{"max_connections":300}}}`,
		http.StatusOK, &put)
	assert.Equal(t, store.Updated, put.Result)
	c.call(http.MethodGet, "/api/v1/config-contexts/role-db/history", "", http.StatusOK, &hist)
	require.Len(t, hist, 2)
	require.Len(t, hist[0].Diff, 1)
	assert.Equal(t, "data", hist[0].Diff[0].Field)
	assert.JSONEq(t, `{"postgres":{"max_connections":200}}`, string(hist[0].Diff[0].Old))

	var list []config.Context
	c.call(http.MethodGet, "/api/v1/config-contexts", "", http.StatusOK, &list)
	var names []string
	for _, x := range list {
		names = append(names, x.Name)
	}
	assert.Equal(t, []string{"global-base", "env-prod", "role-db", "role-web", "tag-pci", "app01-only"}, names, "merge order")
	c.call(http.MethodGet, "/api/v1/config-contexts?scope_kind=role", "", http.StatusOK, &list)
	assert.Len(t, list, 2)
	c.call(http.MethodGet, "/api/v1/config-contexts?scope_kind=ci", "", http.StatusOK, &list)
	require.Len(t, list, 1, `filtering on the old name "ci" finds instance contexts`)
	assert.Equal(t, "app01-only", list[0].Name)

	// A CI-scoped context shows up in that CI's history.
	c.call(http.MethodGet, "/api/v1/cis/"+app.ID+"/history", "", http.StatusOK, &hist)
	assert.Equal(t, store.EntityConfigContext, hist[0].Entity)

	// Rendered config with provenance.
	var cfg api.CIConfig
	c.call(http.MethodGet, "/api/v1/cis/"+app.ID+"/config", "", http.StatusOK, &cfg)
	assert.Equal(t, "app01", cfg.CI.Name)
	meta := cfg.Vars["ngcdb"].(map[string]any)
	delete(cfg.Vars, "ngcdb")
	assert.Equal(t, app.ID, meta["id"])
	b, _ := json.Marshal(cfg.Vars)
	assert.JSONEq(t, `{
		"ntp": {"servers": ["ntp-prod.example.local"], "iburst": true},
		"motd": "Managed by ngcdb",
		"log_level": "info",
		"nginx": {"workers": 16},
		"environment": "prod", "role": ["web"], "fqdn": "app01.example.local", "vcpus": 2
	}`, string(b))
	assert.Equal(t, "context:env-prod", cfg.Provenance["/ntp/servers"])
	assert.Equal(t, "context:global-base", cfg.Provenance["/ntp/iburst"])
	assert.Equal(t, "context:tag-pci", cfg.Provenance["/log_level"])
	assert.Equal(t, "context:app01-only", cfg.Provenance["/nginx/workers"])
	assert.Equal(t, "intended:api", cfg.Provenance["/fqdn"])
	require.Len(t, cfg.Contexts, 5)
	assert.Equal(t, "app01-only", cfg.Contexts[4].Name)
	c.call(http.MethodGet, "/api/v1/cis/00000000-0000-0000-0000-000000000000/config", "", http.StatusNotFound, nil)

	// The inventory.
	var inv inventoryDoc
	inv = c.inventory("/api/v1/inventory")
	assert.Equal(t, []string{"app01", "db01"}, inv.group(t, "type_vm").Hosts, "retired CIs are left out")
	assert.Equal(t, []string{"hv-01"}, inv.group(t, "type_server").Hosts)
	assert.Equal(t, []string{"app01", "db01"}, inv.group(t, "environment_prod").Hosts)
	assert.Equal(t, []string{"hv-01"}, inv.group(t, "environment_dev").Hosts)
	assert.Equal(t, []string{"app01"}, inv.group(t, "role_web").Hosts)
	assert.Equal(t, []string{"db01"}, inv.group(t, "role_db").Hosts)
	assert.Equal(t, []string{"app01"}, inv.group(t, "tag_pci").Hosts)
	assert.NotContains(t, inv, "type_certificate", "certificate is not an inventory host type")
	assert.ElementsMatch(t, []string{"environment_dev", "environment_prod", "role_db", "role_web", "tag_pci", "type_server", "type_vm"},
		inv.group(t, "all").Children)

	hv := inv.meta(t).HostVars
	require.Len(t, hv, 3)
	b, _ = json.Marshal(hv["app01"])
	b2, _ := json.Marshal(cfg.Vars)
	var appVars map[string]any
	require.NoError(t, json.Unmarshal(b, &appVars))
	delete(appVars, "ngcdb")
	b, _ = json.Marshal(appVars)
	assert.JSONEq(t, string(b2), string(b), "inventory hostvars equal the rendered config")
	assert.Equal(t, map[string]any{"max_connections": float64(300)}, hv["db01"]["postgres"])
	dbMeta := hv["db01"]["ngcdb"].(map[string]any)
	assert.Equal(t, db.ID, dbMeta["id"])
	assert.Equal(t, map[string]any{"ip_addresses": []any{"192.0.2.20"}}, dbMeta["observed"])
	assert.Equal(t, "dev", hv["hv-01"]["environment"])
	assert.Equal(t, []any{"ntp1.example.local", "ntp2.example.local"}, hv["hv-01"]["ntp"].(map[string]any)["servers"])

	// Filters: types, statuses, group_by, observed.
	inv = c.inventory("/api/v1/inventory?type=certificate&group_by=")
	assert.Equal(t, []string{"www.example.com"}, inv.group(t, "type_certificate").Hosts)
	assert.Equal(t, []string{"type_certificate"}, inv.group(t, "all").Children)
	inv = c.inventory("/api/v1/inventory?status=active,retired&group_by=role&observed=false")
	assert.Equal(t, []string{"app01", "db01", "old01"}, inv.group(t, "type_vm").Hosts)
	assert.NotContains(t, inv, "environment_prod")
	assert.NotContains(t, inv.meta(t).HostVars["db01"]["ngcdb"], "observed")
	c.call(http.MethodGet, "/api/v1/inventory?group_by=Bad-Key", "", http.StatusUnprocessableEntity, nil)

	// Delete: the row goes, its last definition stays in change_log.
	// ?source= is recorded (the UI sends "ui"); a bad one is rejected first.
	c.call(http.MethodDelete, "/api/v1/config-contexts/app01-only?source=Bad!", "", http.StatusUnprocessableEntity, nil)
	c.call(http.MethodDelete, "/api/v1/config-contexts/app01-only?source=ui", "", http.StatusNoContent, nil)
	c.call(http.MethodGet, "/api/v1/config-contexts/app01-only", "", http.StatusNotFound, nil)
	c.call(http.MethodDelete, "/api/v1/config-contexts/app01-only", "", http.StatusNotFound, nil)
	changes, err := st.EntityHistory(context.Background(), store.EntityConfigContext, cc.ID, 10)
	require.NoError(t, err)
	require.Len(t, changes, 2)
	assert.Equal(t, store.OpDelete, changes[0].Op)
	assert.Equal(t, "ui", changes[0].Source)
	c.call(http.MethodGet, "/api/v1/cis/"+app.ID+"/config", "", http.StatusOK, &cfg)
	assert.Equal(t, map[string]any{"workers": float64(4)}, cfg.Vars["nginx"])
}

// TestNewFieldReachesInventory is MVP success criterion 1: a new field (and
// a new type) go from YAML to the API and the Ansible inventory with no
// restart of the server.
func TestNewFieldReachesInventory(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	app := c.createCI(`{"type":"vm","name":"app01","intended":{"environment":"prod"}}`)

	// Before: the field is unknown to the vm type.
	c.call(http.MethodPut, "/api/v1/cis/"+app.ID+"/attributes/patch_window",
		`{"kind":"intended","value":"daily"}`, http.StatusUnprocessableEntity, nil)

	// Add the field in YAML and apply it to the running server.
	data, err := os.ReadFile(filepath.Join("..", "..", "schema-packs", "infra", "vm.yaml"))
	require.NoError(t, err)
	edited := strings.Replace(string(data), "  properties:\n",
		"  properties:\n    patch_window:\n      type: string\n      enum: [none, daily, hourly]\n", 1)
	require.NotEqual(t, string(data), edited)
	dir := t.TempDir()
	// vm.yaml uses the pack's shared definitions, so they are applied with it.
	defs, err := os.ReadFile(filepath.Join("..", "..", "schema-packs", "infra", "definitions.yaml"))
	require.NoError(t, err)
	azureDefs, err := os.ReadFile(filepath.Join("..", "..", "schema-packs", "infra", "azure", "definitions.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "ci_type vm: updated\n", ctl(t, srv, "schema", "apply",
		writeFile(t, dir, "definitions.yaml", string(defs)), writeFile(t, dir, "azure-definitions.yaml", string(azureDefs)),
		writeFile(t, dir, "vm.yaml", edited)))

	c.call(http.MethodPut, "/api/v1/cis/"+app.ID+"/attributes/patch_window",
		`{"kind":"intended","value":"daily"}`, http.StatusOK, nil)
	c.call(http.MethodPut, "/api/v1/cis/"+app.ID+"/attributes/patch_window",
		`{"kind":"intended","value":"weekly"}`, http.StatusUnprocessableEntity, nil)

	// A brand-new host type, also from YAML.
	ctl(t, srv, "schema", "apply", writeFile(t, dir, "lxc.yaml", `# SPDX-License-Identifier: AGPL-3.0-only
kind: ci_type
name: lxc
identity_keys: [fqdn]
attribute_schema:
  type: object
  x-ngcdb-inventory: true
  properties:
    fqdn: {type: string}
    environment: {type: string}
`))
	c.createCI(`{"type":"lxc","name":"ct01","intended":{"environment":"prod","fqdn":"ct01.example.local"}}`)

	var inv inventoryDoc
	inv = c.inventory("/api/v1/inventory")
	hv := inv.meta(t).HostVars
	assert.Equal(t, "daily", hv["app01"]["patch_window"])
	assert.Equal(t, "ct01.example.local", hv["ct01"]["fqdn"])
	assert.Equal(t, []string{"ct01"}, inv.group(t, "type_lxc").Hosts)
	assert.Equal(t, []string{"app01", "ct01"}, inv.group(t, "environment_prod").Hosts)
}

// TestInventoryScale renders an estate of 700 hosts (< 5 s p95).
func TestInventoryScale(t *testing.T) {
	_, c, _ := newConfigServer(t)
	const hosts = 700
	envs := []string{"prod", "staging", "dev", "lab"}
	// The infra pack's example roles; each host gets two.
	roles := []string{"web", "db", "hypervisor", "backup", "docker_host", "dns", "ntp", "monitoring", "monitoring_proxy", "load_balancer", "jump_host"}
	req := ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"cluster": "pve-a"}}
	for i := range hosts {
		req.Items = append(req.Items, ingest.Item{
			Type:     "vm",
			Name:     fmt.Sprintf("vm%03d", i),
			Identity: map[string]json.RawMessage{"fqdn": json.RawMessage(fmt.Sprintf(`"vm%03d.example.local"`, i))},
			Observed: map[string]json.RawMessage{
				"environment":  json.RawMessage(fmt.Sprintf("%q", envs[i%len(envs)])),
				"role":         json.RawMessage(fmt.Sprintf(`[%q, %q]`, roles[i%len(roles)], roles[(i+3)%len(roles)])),
				"vcpus":        json.RawMessage(`2`),
				"memory_mb":    json.RawMessage(`4096`),
				"ip_addresses": json.RawMessage(fmt.Sprintf(`["198.51.100.%d"]`, i%250+1)),
			},
		})
	}
	body, err := json.Marshal(req)
	require.NoError(t, err)
	var resp ingest.Response
	c.call(http.MethodPost, "/api/v1/ingest/proxmox", string(body), http.StatusOK, &resp)
	require.Equal(t, hosts, resp.Counts.Created, resp.Errors)

	for i := range 30 {
		kind, value := config.ScopeRole, roles[i%len(roles)]
		if i >= 20 {
			kind, value = config.ScopeEnvironment, envs[i%len(envs)]
		}
		c.call(http.MethodPost, "/api/v1/config-contexts", fmt.Sprintf(
			`{"name":"ctx%02d","scope_kind":%q,"scope_value":%q,"weight":%d,"data":{"k%d":{"a":[1,2,3],"b":{"c":"%s"}},"shared":{"v%d":true}}}`,
			i, kind, value, i, i, value, i), http.StatusCreated, nil)
	}
	c.call(http.MethodPost, "/api/v1/config-contexts", `{"name":"global","scope_kind":"global","data":{"ntp":{"servers":["ntp1.example.local"]}}}`,
		http.StatusCreated, nil)

	var worst time.Duration
	for range 5 {
		start := time.Now()
		inv := c.inventory("/api/v1/inventory")
		worst = max(worst, time.Since(start))
		require.Len(t, inv.meta(t).HostVars, hosts)
	}
	t.Logf("inventory for %d hosts: worst of 5 = %s", hosts, worst)
	assert.Less(t, worst, 5*time.Second)
}

// Roles and classification: the infra pack's shared definitions
// land in every type that uses them, schema diff is clean after apply, an
// attribute scope selects config by any attribute, and a scope value no type
// allows is refused.
func TestSharedDefinitionsAndAttributeScopes(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	pack := filepath.Join("..", "..", "schema-packs", "infra")

	// One definition, inlined into both types; nothing left to apply.
	var vm, server schema.CIType
	c.call(http.MethodGet, "/api/v1/types/vm", "", http.StatusOK, &vm)
	c.call(http.MethodGet, "/api/v1/types/server", "", http.StatusOK, &server)
	envOf := func(ct schema.CIType) string {
		var s struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(ct.AttributeSchema, &s))
		return string(s.Properties["environment"])
	}
	assert.JSONEq(t, envOf(vm), envOf(server))
	assert.Contains(t, envOf(vm), `"x-ngcdb-labels"`)
	assert.NotContains(t, string(vm.AttributeSchema), "x-ngcdb-use")
	var out bytes.Buffer
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "schema", "diff", "-exit-code", pack}, &out)
	require.NoError(t, err)
	assert.Zero(t, code, "schema diff after apply: %s", out.String())

	// The server never accepts an unresolved reference.
	c.call(http.MethodPost, "/api/v1/types", `{"name":"gizmo","attribute_schema":{"type":"object","properties":{"role":{"x-ngcdb-use":"role"}}}}`,
		http.StatusUnprocessableEntity, nil)

	// Scope values are checked against what types allow.
	c.call(http.MethodPut, "/api/v1/config-contexts/env-prd", `{"scope_kind":"environment","scope_value":"prd"}`,
		http.StatusUnprocessableEntity, nil)
	var e struct {
		Details []string `json:"details"`
	}
	c.call(http.MethodPut, "/api/v1/config-contexts/env-prd", `{"scope_kind":"environment","scope_value":"prd"}`,
		http.StatusUnprocessableEntity, &e)
	require.Len(t, e.Details, 1)
	assert.Contains(t, e.Details[0], `"prd" is not an allowed value of environment on any CI type (allowed: dev, lab, prod, staging)`)
	c.call(http.MethodPut, "/api/v1/config-contexts/attr-typo", `{"scope_kind":"attribute","scope_key":"db_engin","scope_value":"postgres"}`,
		http.StatusUnprocessableEntity, &e)
	assert.Contains(t, e.Details[0], `scope_key: no CI type has an attribute "db_engin"`)
	c.call(http.MethodPut, "/api/v1/config-contexts/env-staging", `{"scope_kind":"environment","scope_value":"staging"}`, http.StatusCreated, nil)
	c.call(http.MethodPut, "/api/v1/config-contexts/role-anything", `{"scope_kind":"role","scope_value":"web"}`, http.StatusCreated, nil)

	// An attribute scope on an attribute only one type has (server rack).
	hv := c.createCI(`{"type":"server","name":"hv-01","intended":{"rack":"r12/u20","role":["hypervisor"]}}`)
	var put api.PutResult[config.Context]
	c.call(http.MethodPut, "/api/v1/config-contexts/rack-r12",
		`{"scope_kind":"attribute","scope_key":"rack","scope_value":"r12/u20","data":{"pdu":"pdu-r12"}}`, http.StatusCreated, &put)
	assert.Equal(t, "rack", put.Definition.ScopeKey)
	var cfg api.CIConfig
	c.call(http.MethodGet, "/api/v1/cis/"+hv.ID+"/config", "", http.StatusOK, &cfg)
	assert.Equal(t, "pdu-r12", cfg.Vars["pdu"])
	assert.Equal(t, "context:rack-r12", cfg.Provenance["/pdu"])
	var applied *config.Applied
	for i := range cfg.Contexts {
		if cfg.Contexts[i].Name == "rack-r12" {
			applied = &cfg.Contexts[i]
		}
	}
	require.NotNil(t, applied)
	assert.Equal(t, "rack", applied.ScopeKey)

	// scope_key is recorded and diffed in change_log.
	c.call(http.MethodPut, "/api/v1/config-contexts/rack-r12",
		`{"scope_kind":"attribute","scope_key":"site","scope_value":"dc1","data":{"pdu":"pdu-r12"}}`, http.StatusOK, nil)
	var hist []store.Change
	c.call(http.MethodGet, "/api/v1/config-contexts/rack-r12/history", "", http.StatusOK, &hist)
	require.Len(t, hist, 2)
	fields := map[string]bool{}
	for _, d := range hist[0].Diff {
		fields[d.Field] = true
	}
	assert.Equal(t, map[string]bool{"scope_key": true, "scope_value": true}, fields)
}

// TestRelationshipsReachAnsible checks that a CI's relationships appear in
// the ngcdb hostvar (inventory and rendered config) and, on request, in
// GET /api/cis, which the ngcdb.cmdb.cis lookup reads.
func TestRelationshipsReachAnsible(t *testing.T) {
	_, c, _ := newConfigServer(t)

	app := c.createCI(`{"type":"vm","name":"app01","intended":{"fqdn":"app01.example.local"}}`)
	cert := c.createCI(`{"type":"certificate","name":"www.example.com","intended":{"domains":["www.example.com"]}}`)
	c.call(http.MethodPost, "/api/v1/relationships",
		fmt.Sprintf(`{"type":"secured_by","from_ci":%q,"to_ci":%q,"kind":"intended","attributes":{"port":443}}`, app.ID, cert.ID),
		http.StatusCreated, nil)

	link := func(id, typ, name string) string {
		return fmt.Sprintf(`{"id":%q,"type":%q,"name":%q,"status":"active","intended":{"port":443}}`, id, typ, name)
	}
	appLinks := `{"secured_by":[` + link(cert.ID, "certificate", "www.example.com") + `]}`

	// The inventory hostvar, and the rendered config (the same thing).
	inv := c.inventory("/api/v1/inventory")
	b, _ := json.Marshal(inv.meta(t).HostVars["app01"]["ngcdb"].(map[string]any)["relationships"])
	assert.JSONEq(t, appLinks, string(b))
	var cfg api.CIConfig
	c.call(http.MethodGet, "/api/v1/cis/"+app.ID+"/config", "", http.StatusOK, &cfg)
	b, _ = json.Marshal(cfg.Vars["ngcdb"].(map[string]any)["relationships"])
	assert.JSONEq(t, appLinks, string(b))
	inv = c.inventory("/api/v1/inventory?relationships=false")
	assert.NotContains(t, inv.meta(t).HostVars["app01"]["ngcdb"], "relationships")

	// GET /api/cis: only on request, with or without attribute queries.
	var cis []map[string]json.RawMessage
	c.call(http.MethodGet, "/api/v1/cis?type=certificate", "", http.StatusOK, &cis)
	require.Len(t, cis, 1)
	assert.NotContains(t, cis[0], "relationships")
	certLinks := `{"secures":[` + link(app.ID, "vm", "app01") + `]}`
	for _, q := range []string{"/api/v1/cis?type=certificate&relationships=true", "/api/v1/cis?type=certificate&filter=intended.domains:exists&relationships=true"} {
		c.call(http.MethodGet, q, "", http.StatusOK, &cis)
		require.Len(t, cis, 1, q)
		assert.JSONEq(t, certLinks, string(cis[0]["relationships"]), q)
	}
	var one map[string]json.RawMessage
	c.call(http.MethodGet, "/api/v1/cis/"+cert.ID+"?relationships=true", "", http.StatusOK, &one)
	assert.JSONEq(t, certLinks, string(one["relationships"]))

	// A CI with no relationships gets an empty map, not null.
	db := c.createCI(`{"type":"vm","name":"db01"}`)
	c.call(http.MethodGet, "/api/v1/cis/"+db.ID+"?relationships=true", "", http.StatusOK, &one)
	assert.JSONEq(t, `{}`, string(one["relationships"]))
}

// TestContextDiffExportPrune is the Git workflow for config contexts: YAML
// in Git is the source of truth; diff shows edits made on the server, export
// brings them back as YAML, apply -prune removes what Git no longer has.
func TestContextDiffExportPrune(t *testing.T) {
	srv, c, st := newConfigServer(t)
	run := func(args ...string) (int, string, error) {
		var out bytes.Buffer
		code, err := run(append([]string{"-url", srv.URL, "-token", testToken}, args...), &out)
		return code, out.String(), err
	}
	dir := t.TempDir()
	writeFile(t, dir, "contexts.yaml", contextsYAML)
	ctl(t, srv, "context", "apply", dir)

	code, out, err := run("context", "diff", "-exit-code", dir)
	require.NoError(t, err)
	assert.Zero(t, code, out)
	assert.Equal(t, 4, strings.Count(out, ": unchanged\n"), out)

	// Someone edits a context in the UI and adds another.
	c.call(http.MethodPut, "/api/v1/config-contexts/role-web",
		`{"scope_kind":"role","scope_value":"web","data":{"nginx":{"workers":8}},"source":"ui"}`, http.StatusOK, nil)
	c.call(http.MethodPut, "/api/v1/config-contexts/ui-only",
		`{"scope_kind":"tag","scope_value":"canary","data":{"log_level":"debug"},"source":"ui"}`, http.StatusCreated, nil)

	code, out, err = run("context", "diff", "-exit-code", dir)
	require.NoError(t, err)
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "config_context role-web: changed\n")
	assert.Contains(t, out, "  -     workers: 8\n", "server side")
	assert.Contains(t, out, "  +     workers: 4\n", "file side")
	assert.Contains(t, out, "config_context ui-only: only on server")
	code, _, err = run("context", "diff", dir)
	require.NoError(t, err)
	assert.Zero(t, code, "without -exit-code, differences are not an error")

	// Export: everything, or by name; the output parses as contexts.
	code, out, err = run("context", "export")
	require.NoError(t, err)
	require.Zero(t, code)
	assert.True(t, strings.HasPrefix(out, "# Exported from ngcdb by ngcdbctl context export.\n"))
	all, err := config.Parse("export", []byte(out))
	require.NoError(t, err, out)
	assert.Len(t, all, 5)
	code, out, err = run("context", "export", "ui-only")
	require.NoError(t, err)
	require.Zero(t, code)
	one, err := config.Parse("export", []byte(out))
	require.NoError(t, err, out)
	require.Len(t, one, 1)
	assert.Equal(t, "ui-only", one[0].Name)
	_, _, err = run("context", "export", "nope")
	assert.ErrorContains(t, err, `no config context named "nope"`)

	// Keep the new one: commit its export. Revert the edit: apply -prune
	// with role-web as Git has it, after dropping tag-pci from Git.
	var tagPCI config.Context
	c.call(http.MethodGet, "/api/v1/config-contexts/tag-pci", "", http.StatusOK, &tagPCI)
	writeFile(t, dir, "ui-only.yaml", out)
	writeFile(t, dir, "contexts.yaml", strings.Split(contextsYAML, "---\nkind: config_context\nname: tag-pci")[0])
	code, out, err = run("context", "apply", "-prune", dir)
	require.NoError(t, err, out)
	require.Zero(t, code)
	assert.Contains(t, out, "config_context role-web: updated\n")
	assert.Contains(t, out, "config_context ui-only: unchanged\n")
	assert.Contains(t, out, "config_context tag-pci: deleted\n")
	code, out, err = run("context", "diff", "-exit-code", dir)
	require.NoError(t, err)
	assert.Zero(t, code, out)

	hist, err := st.EntityHistory(context.Background(), store.EntityConfigContext, tagPCI.ID, 10)
	require.NoError(t, err)
	require.NotEmpty(t, hist)
	assert.Equal(t, store.OpDelete, hist[0].Op)
	assert.Equal(t, "ngcdbctl", hist[0].Source)

	// Pruning against files with no contexts (a wrong path) deletes nothing.
	empty := t.TempDir()
	_, _, err = run("context", "apply", "-prune", empty)
	assert.ErrorContains(t, err, "refusing to prune")
	var list []config.Context
	c.call(http.MethodGet, "/api/v1/config-contexts", "", http.StatusOK, &list)
	assert.Len(t, list, 4)
}

// TestInstanceContextByName: a context file names an instance context's CI
// by type and name; apply and diff resolve it to the UUID the server stores,
// export writes it back by name, and an ambiguous name is refused.
func TestInstanceContextByName(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	run := func(args ...string) (int, string, error) {
		var out bytes.Buffer
		code, err := run(append([]string{"-url", srv.URL, "-token", testToken}, args...), &out)
		return code, out.String(), err
	}
	c.createCI(`{"type":"vm","name":"app01","status":"retired"}`) // an old box, replaced
	app := c.createCI(`{"type":"vm","name":"app01","intended":{"environment":"prod"}}`)
	web := c.createCI(`{"type":"vm","name":"web01"}`)
	dir := t.TempDir()
	file := writeFile(t, dir, "app01.yaml", `# SPDX-License-Identifier: AGPL-3.0-only
kind: config_context
name: app01-workers
scope_kind: instance
scope_ci: {type: vm, name: app01}
data: {workers: 8}
`)

	out := ctl(t, srv, "context", "apply", dir)
	assert.Contains(t, out, "config_context app01-workers: created\n")
	var cc config.Context
	c.call(http.MethodGet, "/api/v1/config-contexts/app01-workers", "", http.StatusOK, &cc)
	assert.Equal(t, app.ID, cc.ScopeValue, "stored as the live CI's id")
	assert.Nil(t, cc.ScopeCI)
	var cfg api.CIConfig
	c.call(http.MethodGet, "/api/v1/cis/"+app.ID+"/config", "", http.StatusOK, &cfg)
	assert.EqualValues(t, 8, cfg.Vars["workers"])

	code, out, err := run("context", "diff", "-exit-code", dir)
	require.NoError(t, err)
	assert.Zero(t, code, out)
	assert.Contains(t, out, "config_context app01-workers: unchanged\n")
	out = ctl(t, srv, "context", "apply", dir)
	assert.Contains(t, out, "config_context app01-workers: unchanged\n")

	// Export names the CI; the output applies again unchanged.
	out = ctl(t, srv, "context", "export")
	assert.Contains(t, out, "scope_ci: {type: vm, name: app01}\n")
	assert.NotContains(t, out, app.ID)
	writeFile(t, dir, "app01.yaml", out)
	assert.Contains(t, ctl(t, srv, "context", "apply", dir), "config_context app01-workers: unchanged\n")

	// Moved to another CI in the UI: diff shows the names, not UUIDs.
	c.call(http.MethodPut, "/api/v1/config-contexts/app01-workers",
		`{"scope_kind":"instance","scope_value":"`+web.ID+`","data":{"workers":8},"source":"ui"}`, http.StatusOK, nil)
	code, out, err = run("context", "diff", "-exit-code", dir)
	require.NoError(t, err)
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "  - scope_ci: {type: vm, name: web01}\n")
	assert.Contains(t, out, "  + scope_ci: {type: vm, name: app01}\n")

	// A second live app01 makes the name ambiguous: export keeps the UUID,
	// apply and diff refuse the file rather than guess.
	c.call(http.MethodPut, "/api/v1/config-contexts/app01-workers",
		`{"scope_kind":"instance","scope_value":"`+app.ID+`","data":{"workers":8},"source":"ui"}`, http.StatusOK, nil)
	c.createCI(`{"type":"vm","name":"app01"}`)
	out = ctl(t, srv, "context", "export", "app01-workers")
	assert.Contains(t, out, "scope_value: "+app.ID+"\n")
	assert.NotContains(t, out, "scope_ci")
	code, out, err = run("context", "apply", dir)
	assert.Error(t, err)
	assert.Equal(t, 1, code)
	assert.Contains(t, out, `2 vm CIs are named "app01"`)
	_, out, err = run("context", "diff", dir)
	assert.ErrorContains(t, err, "could not be compared")
	assert.Contains(t, out, "config_context app01-workers: error:")

	// A name that matches nothing.
	writeFile(t, dir, "app01.yaml", "kind: config_context\nname: app01-workers\nscope_kind: instance\nscope_ci: {type: vm, name: nope01}\n")
	_, out, err = run("context", "apply", file)
	assert.Error(t, err)
	assert.Contains(t, out, `no vm CI named "nope01"`)

	// The server only takes UUIDs.
	c.call(http.MethodPut, "/api/v1/config-contexts/by-name",
		`{"scope_kind":"instance","scope_ci":{"type":"vm","name":"web01"},"data":{}}`, http.StatusUnprocessableEntity, nil)
}
