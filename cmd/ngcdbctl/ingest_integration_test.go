// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/store"
)

// itemsYAML is what a playbook might write: items only, with mode and scope
// given on the command line.
const itemsYAML = `# SPDX-License-Identifier: AGPL-3.0-only
items:
  - type: server
    name: hv-01
    identity: {serial: SN-EXAMPLE-0001, name: hv-01}
    observed: {cpu_cores: 32, role: [hypervisor]}
  - type: vm
    name: app01
    identity: {smbios_uuid: 6f1a2b3c-0000-4000-8000-000000000101}
    observed: {power_state: running, ip_addresses: [192.0.2.11]}
    relationships:
      - type: runs_on
        to: {type: server, identity: {name: hv-01}}
`

// TestIngestCommand: ngcdbctl ingest lets a script act as a collector.
func TestIngestCommand(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	run := func(args ...string) (int, string, error) {
		var out bytes.Buffer
		code, err := run(append([]string{"-url", srv.URL, "-token", testToken}, args...), &out)
		return code, out.String(), err
	}
	dir := t.TempDir()
	file := writeFile(t, dir, "facts.yaml", itemsYAML)

	code, out, err := run("ingest", "-source", "ansible-facts", "-mode", "snapshot", "-scope", "site=dc1", file)
	require.NoError(t, err, out)
	require.Zero(t, code)
	assert.Contains(t, out, "ingest ansible-facts (snapshot): run ")
	assert.Contains(t, out, "received 2, created 2, updated 0, unchanged 0, failed 0")
	assert.Contains(t, out, "relationships created 1,")

	var vms []store.CI
	c.call(http.MethodGet, "/api/v1/cis?type=vm&name=app01", "", http.StatusOK, &vms)
	require.Len(t, vms, 1)
	require.NotNil(t, vms[0].Attributes["power_state"])
	assert.Equal(t, "ansible-facts", vms[0].Attributes["power_state"].Observed.Source)

	// The same request as JSON on stdin, with -json: nothing changes.
	// The JSON shape of the YAML file, plus mode and scope.
	b, err := readIngestRequest(file)
	require.NoError(t, err)
	b.Mode, b.Scope = ingest.ModeSnapshot, map[string]string{"site": "dc1"}
	body, err := json.Marshal(b)
	require.NoError(t, err)
	stdin = bytes.NewReader(body)
	t.Cleanup(func() { stdin = nil })
	code, out, err = run("ingest", "-source", "ansible-facts", "-json", "-")
	require.NoError(t, err, out)
	require.Zero(t, code)
	var resp ingest.Response
	require.NoError(t, json.Unmarshal([]byte(out), &resp), out)
	assert.Equal(t, 2, resp.Counts.Unchanged)

	// A bad value fails that item: exit 1, and the item is named.
	writeFile(t, dir, "facts.yaml", strings.Replace(itemsYAML, "power_state: running", "power_state: on", 1))
	code, out, err = run("ingest", "-source", "ansible-facts", "-mode", "delta", file)
	assert.ErrorContains(t, err, "1 item(s) and 0 relationship(s) failed")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "item 1 (vm app01): error: validation failed: power_state:")

	// A rejected request (a snapshot needs a scope) and a mistyped field.
	code, _, err = run("ingest", "-source", "ansible-facts", "-mode", "snapshot", file)
	assert.Equal(t, 1, code)
	assert.ErrorContains(t, err, "422")
	writeFile(t, dir, "bad.yaml", "mode: delta\nitem: []\n")
	_, _, err = run("ingest", "-source", "x", dir+"/bad.yaml")
	assert.ErrorContains(t, err, `unknown field "item"`)
	code, _, err = run("ingest", file)
	assert.Equal(t, 2, code)
	assert.ErrorContains(t, err, "needs -source")
}
