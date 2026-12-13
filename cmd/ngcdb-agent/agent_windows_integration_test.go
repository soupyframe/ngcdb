// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration && windows

package main

import (
	"bytes"
	"context"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/soupyframe/ngcdb/internal/store"
)

// The agent on the Windows machine running the test, reading the real
// host: it enrols, sends a snapshot, and the server holds the host CI with
// its facts and programs, and an endpoint for a port this test listens on.
func TestAgentOnWindows(t *testing.T) {
	ctx := context.Background()
	st, srv, enrolSecret := newServer(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	var stdout, stderr bytes.Buffer
	env := agentEnv{gather: gatherHost, stdout: &stdout, stderr: &stderr, now: time.Now,
		getenv: func(k string) string { return map[string]string{"NGCDB_ENROL_TOKEN": enrolSecret}[k] }}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.json")
	agent := func(args ...string) error { return run(ctx, append(args, "-config", cfgPath), env) }

	require.NoError(t, agent("enrol", "-url", srv.URL), stderr.String())
	cfg, err := loadConfig(cfgPath)
	require.NoError(t, err)
	cfg.State = filepath.Join(dir, "state.json")
	require.NoError(t, saveConfig(cfgPath, cfg))

	sd, err := windows.GetNamedSecurityInfo(cfgPath, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	require.NoError(t, err)
	control, _, err := sd.Control()
	require.NoError(t, err)
	assert.NotZero(t, control&windows.SE_DACL_PROTECTED, "the token file inherits no access from its folder")
	assert.NotContains(t, sd.String(), ";BU)", "users get no access")

	require.NoError(t, agent("run", "-once"), stderr.String())

	f, err := gatherHost(ctx)
	require.NoError(t, err)
	typ := hostType(f, "")
	hosts, err := st.ListCIs(ctx, store.CIFilter{Type: typ})
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	host := hosts[0]
	assert.True(t, strings.HasPrefix(string(host.Attributes["os"].Observed.Value), `"Windows`), string(host.Attributes["os"].Observed.Value))
	assert.NotNil(t, host.Attributes["memory_mb"])
	if f.ProductUUID != "" {
		assert.NotNil(t, host.Attributes[map[string]string{"vm": "smbios_uuid", "server": "dmi_uuid"}[typ]], "SMBIOS UUID as identity")
	}
	pkgs, err := st.CIPackages(ctx, host.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, pkgs, "installed programs")

	ref := strings.ToLower(f.Hostname)
	if fq := strings.ToLower(f.FQDN); strings.Contains(fq, ".") {
		ref = fq
	}
	endpointName := f.Hostname + ":" + strconv.Itoa(port)
	eps, err := st.ListCIs(ctx, store.CIFilter{Type: "endpoint", Name: endpointName})
	require.NoError(t, err)
	assert.Empty(t, eps, "a port no application exposes and no known host uses is not written")

	// An application named like this test's process makes its port an
	// endpoint on the next run.
	process := ""
	for _, s := range f.TCP {
		if s.Listen && s.LocalPort == port {
			process = s.Process
		}
	}
	require.NotEmpty(t, process, "the listener's process is named")
	_, err = st.CreateCI(ctx, admin, store.NewCI{Type: "application", Name: process})
	require.NoError(t, err)
	require.NoError(t, agent("run", "-once"), stderr.String())
	eps, err = st.ListCIs(ctx, store.CIFilter{Type: "endpoint", Name: endpointName})
	require.NoError(t, err)
	require.Len(t, eps, 1, "this test's listener is an endpoint once an application exposes it")
	assert.JSONEq(t, `"`+ref+`/tcp/`+strconv.Itoa(port)+`"`, string(eps[0].Attributes["endpoint_ref"].Observed.Value))
	assert.NotNil(t, eps[0].Attributes["process_name"], "named from the process snapshot")
	rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: eps[0].ID, Type: "listens_on"})
	require.NoError(t, err)
	require.Len(t, rels, 1)
	assert.Equal(t, host.ID, rels[0].ToCI)
}
