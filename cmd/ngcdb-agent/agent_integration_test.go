// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

// The agent enrols with an enrolment token, then sends its host as a
// snapshot that lands on the VM Proxmox already reported, ranked between
// proxmox and ansible-facts.
var admin = store.Actor{Name: "test", Source: "api"}

// newServer starts a server with the infra pack and returns an enrolment
// token for source agent.
func newServer(t *testing.T) (*store.Store, *httptest.Server, string) {
	t.Helper()
	ctx := context.Background()
	st, _ := storetest.New(t)
	pack, err := schema.LoadPaths(filepath.Join("..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, admin, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, admin, rt, false)
		require.NoError(t, err)
	}
	enrolSecret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm", "server", "endpoint"}}})
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	return st, srv, enrolSecret
}

func TestAgentEndToEnd(t *testing.T) {
	ctx := context.Background()
	st, srv, enrolSecret := newServer(t)
	var err error

	// Proxmox and Ansible reported the VM first.
	p := &reconcile.Processor{Store: st}
	uuid := "6f1a2b3c-0000-4000-8000-000000000101"
	for _, src := range []string{"proxmox", "ansible-facts"} {
		_, err = p.Process(ctx, store.Actor{Name: "token:" + src, Source: src}, ingest.Request{Mode: ingest.ModeDelta,
			Items: []ingest.Item{{Type: "vm", Name: "app01",
				Identity: map[string]json.RawMessage{"smbios_uuid": json.RawMessage(`"` + uuid + `"`)},
				Observed: map[string]json.RawMessage{"memory_mb": json.RawMessage(map[string]string{"proxmox": "8192", "ansible-facts": "7000"}[src])}}}})
		require.NoError(t, err)
	}

	facts := hostFacts{Hostname: "app01", FQDN: "app01.example.local", ProductUUID: strings.ToUpper(uuid), Virt: "kvm",
		OS: "Rocky Linux 9.4", MemoryMB: 7842, Threads: 4, IPs: []string{"192.0.2.11"},
		Packages: []ingest.Package{{Name: "openssl", Version: "1:3.0.7-27.el9", Arch: "x86_64"}}}
	var stdout, stderr bytes.Buffer
	env := agentEnv{
		gather: func(context.Context) (hostFacts, error) { return facts, nil },
		getenv: func(k string) string { return map[string]string{"NGCDB_ENROL_TOKEN": enrolSecret}[k] },
		stdout: &stdout, stderr: &stderr,
	}
	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	agent := func(args ...string) error { return run(ctx, append(args, "-config", cfgPath), env) }

	require.NoError(t, agent("enrol", "-url", srv.URL))
	assert.Contains(t, stdout.String(), `enrolled "app01.example.local" as token "agent:app01.example.local"`)
	cfg, err := loadConfig(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, "agent", cfg.Source)
	assert.ErrorContains(t, agent("enrol", "-url", srv.URL), "enrolled already")

	require.NoError(t, agent("run", "-once"), stderr.String())
	vms, err := st.ListCIs(ctx, store.CIFilter{Type: "vm"})
	require.NoError(t, err)
	require.Len(t, vms, 1, "the agent found the VM by its SMBIOS UUID")
	vm := vms[0]
	mem := vm.Attributes["memory_mb"]
	require.NotNil(t, mem)
	assert.Equal(t, "proxmox", mem.Observed.Source, "proxmox outranks the agent")
	require.Len(t, mem.Other, 2)
	assert.Equal(t, "agent", mem.Other[0].Source, "the agent outranks ansible-facts")
	assert.Equal(t, "ansible-facts", mem.Other[1].Source)
	assert.JSONEq(t, `"Rocky Linux 9.4"`, string(vm.Attributes["os"].Observed.Value))
	pkgs, err := st.CIPackages(ctx, vm.ID)
	require.NoError(t, err)
	require.Len(t, pkgs, 1)
	assert.Equal(t, "openssl", pkgs[0].Name)

	// Sending the same host again changes nothing.
	stderr.Reset()
	require.NoError(t, agent("run", "-once"))
	assert.Contains(t, stderr.String(), "unchanged=1")

	// show prints the request without sending it.
	stdout.Reset()
	require.NoError(t, agent("show"))
	var req ingest.Request
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &req))
	assert.Equal(t, map[string]string{"host": "app01.example.local"}, req.Scope)

	// Revoking the host's token stops the agent.
	_, err = st.RevokeToken(ctx, admin, "agent:app01.example.local")
	require.NoError(t, err)
	assert.ErrorContains(t, agent("run", "-once"), "revoked")
}

// Two agents: db01 listens on 5432 and app01 connects to db01's address.
// db01's port becomes an endpoint only once app01 is a CI (db01 sees it
// connect in), and app01's connects_to lands on it, found by address on
// the server. The connection stays for the window after it closes, then
// goes.
func TestAgentConnections(t *testing.T) {
	ctx := context.Background()
	st, srv, enrolSecret := newServer(t)
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()

	sock := func(listen bool, local, remote, proc string) socket {
		l := netip.MustParseAddrPort(local)
		s := socket{Listen: listen, LocalAddr: l.Addr(), LocalPort: int(l.Port()), Process: proc}
		if remote != "" {
			r := netip.MustParseAddrPort(remote)
			s.RemoteAddr, s.RemotePort = r.Addr(), int(r.Port())
		}
		return s
	}
	hosts := map[string]*hostFacts{
		"db01": {Hostname: "db01", FQDN: "db01.example.local", Virt: "kvm", IPs: []string{"192.0.2.21"}, TCPRead: true,
			Services: []hostService{{Name: "postgresql.service", Process: "postgres"}},
			TCP:      []socket{sock(true, "0.0.0.0:5432", "", "postgres"), sock(false, "192.0.2.21:5432", "192.0.2.11:41000", "postgres")}},
		"app01": {Hostname: "app01", FQDN: "app01.example.local", Virt: "kvm", IPs: []string{"192.0.2.11"}, TCPRead: true,
			TCP: []socket{sock(false, "192.0.2.11:41000", "192.0.2.21:5432", "java"), sock(false, "192.0.2.11:41001", "192.0.2.99:443", "curl")}},
	}
	agent := func(name string, args ...string) (string, error) {
		var out, errs bytes.Buffer
		env := agentEnv{
			gather: func(context.Context) (hostFacts, error) { return *hosts[name], nil },
			getenv: func(k string) string { return map[string]string{"NGCDB_ENROL_TOKEN": enrolSecret}[k] },
			stdout: &out, stderr: &errs, now: func() time.Time { return now },
		}
		cfg := filepath.Join(dir, name+".json")
		err := run(ctx, append(args, "-config", cfg), env)
		return errs.String(), err
	}
	setState := func(name string) {
		cfg, err := loadConfig(filepath.Join(dir, name+".json"))
		require.NoError(t, err)
		cfg.State = filepath.Join(dir, name+"-state.json")
		require.NoError(t, saveConfig(filepath.Join(dir, name+".json"), cfg))
	}
	for _, h := range []string{"db01", "app01"} {
		_, err := agent(h, "enrol", "-url", srv.URL)
		require.NoError(t, err)
		setState(h)
	}

	ci := func(typ, name string) store.CI {
		t.Helper()
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: typ, Name: name})
		require.NoError(t, err)
		require.Len(t, cis, 1, typ+"/"+name)
		return cis[0]
	}
	endpoints := func() []store.CI {
		t.Helper()
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: "endpoint"})
		require.NoError(t, err)
		return cis
	}

	// db01 first: app01 is no CI yet and no application is named postgres,
	// so its port is not worth a CI yet.
	logs, err := agent("db01", "run", "-once")
	require.NoError(t, err, logs)
	assert.Empty(t, endpoints(), "a port nothing known uses is not written")
	assert.Contains(t, logs, "skipped=1")

	// app01: its connection to db01:5432 has no endpoint to land on yet.
	logs, err = agent("app01", "run", "-once")
	require.NoError(t, err, logs)
	assert.Contains(t, logs, "unknown dependency", "192.0.2.21:5432 has no endpoint yet; 192.0.2.99 is used by no CI")

	// db01 again: its inbound peer 192.0.2.11 is now a CI, so the port is.
	logs, err = agent("db01", "run", "-once")
	require.NoError(t, err, logs)
	endpoint := ci("endpoint", "db01:5432")
	assert.JSONEq(t, `"postgres"`, string(endpoint.Attributes["process_name"].Observed.Value))
	app := ci("vm", "app01")
	consumedBy := func() []store.Relationship {
		t.Helper()
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: endpoint.ID, Type: "consumed_by"})
		require.NoError(t, err)
		return rels
	}
	rels := consumedBy()
	require.Len(t, rels, 1)
	assert.Equal(t, app.ID, rels[0].ToCI, "the peer found by the address it uses")
	assert.Equal(t, "agent", rels[0].Source)
	listens, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: endpoint.ID, Type: "listens_on"})
	require.NoError(t, err)
	require.Len(t, listens, 1)
	assert.Equal(t, ci("vm", "db01").ID, listens[0].ToCI)

	// app01 again: now its connection lands.
	_, err = agent("app01", "run", "-once")
	require.NoError(t, err)
	connections := func() []store.Relationship {
		t.Helper()
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: app.ID, Type: "connects_to"})
		require.NoError(t, err)
		return rels
	}
	rels = connections()
	require.Len(t, rels, 1)
	assert.Equal(t, endpoint.ID, rels[0].ToCI)

	// exposed_by goes by process name: the postgres deployed_on db01, not
	// the one on another host, though the ingest token can't read either.
	exposedBy := func() []store.Relationship {
		t.Helper()
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: endpoint.ID, Type: "exposed_by"})
		require.NoError(t, err)
		return rels
	}
	assert.Empty(t, exposedBy(), "no application CI yet")
	for _, host := range []string{"app01", "db01"} {
		pg, err := st.CreateCI(ctx, admin, store.NewCI{Type: "application", Name: "postgres"})
		require.NoError(t, err)
		_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "deployed_on", FromCI: pg.ID,
			ToCI: ci("vm", host).ID, Kind: schema.Intended}, false)
		require.NoError(t, err)
		if host == "db01" {
			logs, err = agent("db01", "run", "-once")
			require.NoError(t, err, logs)
			rels := exposedBy()
			require.Len(t, rels, 1)
			assert.Equal(t, pg.ID, rels[0].ToCI)
			// And the host keeps the placement a person declared, observed.
			placed, err := st.ListRelationships(ctx, store.RelationshipFilter{ToCI: ci("vm", "db01").ID, Type: "deployed_on", Kind: string(schema.Observed)})
			require.NoError(t, err)
			require.Len(t, placed, 1)
			assert.Equal(t, pg.ID, placed[0].FromCI)
			assert.Equal(t, "agent", placed[0].Source)
		}
	}

	// The connection closes on both sides: it stays for the window, then
	// goes. The endpoint stays, since an application exposes it.
	hosts["app01"].TCP = nil
	hosts["db01"].TCP = hosts["db01"].TCP[:1]
	now = now.Add(23 * time.Hour)
	for _, h := range []string{"app01", "db01"} {
		_, err = agent(h, "run", "-once")
		require.NoError(t, err)
	}
	assert.Len(t, connections(), 1, "still inside the 24h window")
	assert.Len(t, consumedBy(), 1)
	now = now.Add(2 * time.Hour)
	for _, h := range []string{"app01", "db01"} {
		_, err = agent(h, "run", "-once")
		require.NoError(t, err)
	}
	assert.Empty(t, connections(), "out of the window")
	assert.Empty(t, consumedBy())
	assert.Equal(t, store.StatusActive, ci("endpoint", "db01:5432").Status, "still exposed by postgres")
}

// A host's containers are CIs named by Compose service or container name,
// on the host: recreating a container (new name, new ID) updates the same
// CI, and one that is no longer reported goes stale like any other.
func TestAgentContainers(t *testing.T) {
	ctx := context.Background()
	st, srv, _ := newServer(t)
	secret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol-containers", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm", "server", "endpoint", "container"}}})
	require.NoError(t, err)

	facts := hostFacts{Hostname: "app01", FQDN: "app01.example.local", ProductUUID: "6f1a2b3c-0000-4000-8000-000000000201", Virt: "kvm",
		Containers: []hostContainer{
			{Name: "shop-web-1", Project: "shop", Service: "web", Image: "nginx:1.27", State: "running", Ports: []int{8080}},
			{Name: "registry", Image: "registry:2", State: "running"},
		}}
	var stdout, stderr bytes.Buffer
	env := agentEnv{
		gather: func(context.Context) (hostFacts, error) { return facts, nil },
		getenv: func(k string) string { return map[string]string{"NGCDB_ENROL_TOKEN": secret}[k] },
		stdout: &stdout, stderr: &stderr,
	}
	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	agent := func(args ...string) error { return run(ctx, append(args, "-config", cfgPath), env) }
	require.NoError(t, agent("enrol", "-url", srv.URL))
	require.NoError(t, agent("run", "-once"), stderr.String())

	list := func() []store.CI {
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: "container"})
		require.NoError(t, err)
		return cis
	}
	cis := list()
	require.Len(t, cis, 2)
	byRef := map[string]store.CI{}
	for _, c := range cis {
		var ref string
		require.NoError(t, json.Unmarshal(c.Attributes["container_ref"].Observed.Value, &ref))
		byRef[ref] = c
	}
	web := byRef["app01.example.local/shop/web"]
	require.NotEmpty(t, web.ID)
	assert.Equal(t, "app01/web", web.Name)
	assert.JSONEq(t, `[8080]`, string(web.Attributes["published_ports"].Observed.Value))
	rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: web.ID, Type: "container_on"})
	require.NoError(t, err)
	require.Len(t, rels, 1)

	// The service is recreated: another name and image, the same CI.
	facts.Containers[0] = hostContainer{Name: "shop_web_9", Project: "shop", Service: "web", Image: "nginx:1.28", State: "running", Ports: []int{8080}}
	require.NoError(t, agent("run", "-once"), stderr.String())
	cis = list()
	require.Len(t, cis, 2, "a recreated container is not a new CI")
	again, err := st.GetCI(ctx, web.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `"nginx:1.28"`, string(again.Attributes["image"].Observed.Value))

	status := func() map[string]string {
		m := map[string]string{}
		for _, c := range list() {
			m[c.Name] = c.Status
		}
		return m
	}
	runs := func(n int) {
		for range n {
			require.NoError(t, agent("run", "-once"), stderr.String())
		}
	}
	// An engine that can't be read says nothing about its containers, so
	// they don't go stale, and the agent says so.
	all := facts.Containers
	facts.Containers, facts.EngineErr = nil, errors.New("engine: 500")
	runs(4)
	assert.Equal(t, map[string]string{"app01/web": store.StatusActive, "app01/registry": store.StatusActive}, status())
	assert.Contains(t, stderr.String(), "containers could not be read")

	// A container the server refuses fails alone: the other is kept and the
	// run says it failed, rather than dropping every container.
	facts.EngineErr = nil
	facts.Containers = []hostContainer{all[0], {Name: "registry", Image: "registry:2", State: "napping"}}
	stderr.Reset()
	for range 4 {
		require.Error(t, agent("run", "-once"))
	}
	assert.Contains(t, stderr.String(), "rejected part of the snapshot")
	assert.NotContains(t, stderr.String(), "apply the updated schema pack")
	assert.Equal(t, map[string]string{"app01/web": store.StatusActive, "app01/registry": store.StatusActive}, status())

	// One no longer reported goes stale, as does all of a stopped engine's.
	facts.Containers = all[:1]
	runs(3)
	assert.Equal(t, map[string]string{"app01/web": store.StatusActive, "app01/registry": store.StatusStale}, status())
	facts.Containers, facts.EngineErr = nil, errEngineDown
	runs(3)
	assert.Equal(t, map[string]string{"app01/web": store.StatusStale, "app01/registry": store.StatusStale}, status())
}

// A token enrolled before containers has no container type in its grant:
// the agent sends the host without them rather than not at all.
func TestAgentContainersWithoutGrant(t *testing.T) {
	ctx := context.Background()
	st, srv, enrolSecret := newServer(t) // grants vm, server, endpoint
	facts := hostFacts{Hostname: "app02", FQDN: "app02.example.local", ProductUUID: "6f1a2b3c-0000-4000-8000-000000000202", Virt: "kvm",
		Containers: []hostContainer{{Name: "registry", Image: "registry:2", State: "running"}}}
	var stdout, stderr bytes.Buffer
	env := agentEnv{
		gather: func(context.Context) (hostFacts, error) { return facts, nil },
		getenv: func(k string) string { return map[string]string{"NGCDB_ENROL_TOKEN": enrolSecret}[k] },
		stdout: &stdout, stderr: &stderr,
	}
	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	agent := func(args ...string) error { return run(ctx, append(args, "-config", cfgPath), env) }
	require.NoError(t, agent("enrol", "-url", srv.URL))
	require.NoError(t, agent("run", "-once"), stderr.String())
	assert.Contains(t, stderr.String(), "may not send this type")
	assert.Contains(t, stderr.String(), "type=container")
	vms, err := st.ListCIs(ctx, store.CIFilter{Type: "vm"})
	require.NoError(t, err)
	assert.Len(t, vms, 1, "the host itself was sent")
	cs, err := st.ListCIs(ctx, store.CIFilter{Type: "container"})
	require.NoError(t, err)
	assert.Empty(t, cs)
}

// A bare-metal server reports its management controller, which manages
// it; a token without the type still sends the host.
func TestAgentManagementController(t *testing.T) {
	ctx := context.Background()
	st, srv, oldSecret := newServer(t) // grants vm, server, endpoint
	newSecret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol-mc", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm", "server", "endpoint", controllerType}}})
	require.NoError(t, err)
	bmc := &hostBMC{Product: "idrac", Manufacturer: "DELL Inc", Firmware: "7.10", Address: "192.0.2.21", Source: "static", MAC: "00:00:5e:00:53:21"}

	agentFor := func(host, uuid, secret string) (func(...string) error, *bytes.Buffer) {
		facts := hostFacts{Hostname: host, FQDN: host + ".example.local", ProductUUID: uuid, Virt: "none", BMC: bmc}
		var stdout, stderr bytes.Buffer
		env := agentEnv{
			gather: func(context.Context) (hostFacts, error) { return facts, nil },
			getenv: func(k string) string { return map[string]string{"NGCDB_ENROL_TOKEN": secret}[k] },
			stdout: &stdout, stderr: &stderr,
		}
		cfgPath := filepath.Join(t.TempDir(), "agent.json")
		return func(args ...string) error { return run(ctx, append(args, "-config", cfgPath), env) }, &stderr
	}

	agent, stderr := agentFor("hv-01", "6f1a2b3c-0000-4000-8000-000000000301", newSecret)
	require.NoError(t, agent("enrol", "-url", srv.URL))
	require.NoError(t, agent("run", "-once"), stderr.String())
	require.NoError(t, agent("run", "-once"), stderr.String())
	mcs, err := st.ListCIs(ctx, store.CIFilter{Type: controllerType})
	require.NoError(t, err)
	require.Len(t, mcs, 1, "the second run matched the first by MAC")
	mc := mcs[0]
	assert.Equal(t, "hv-01-idrac", mc.Name)
	assert.JSONEq(t, `"192.0.2.21"`, string(mc.Attributes["address"].Observed.Value))
	assert.JSONEq(t, `"7.10"`, string(mc.Attributes["firmware_version"].Observed.Value))
	rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: mc.ID, Type: "manages"})
	require.NoError(t, err)
	require.Len(t, rels, 1)
	servers, err := st.ListCIs(ctx, store.CIFilter{Type: "server"})
	require.NoError(t, err)
	require.Len(t, servers, 1)
	assert.Equal(t, servers[0].ID, rels[0].ToCI)

	// Enrolled before controllers: the host goes, the controller doesn't.
	agent, stderr = agentFor("hv-02", "6f1a2b3c-0000-4000-8000-000000000302", oldSecret)
	require.NoError(t, agent("enrol", "-url", srv.URL))
	require.NoError(t, agent("run", "-once"), stderr.String())
	assert.Contains(t, stderr.String(), "type="+controllerType)
	servers, err = st.ListCIs(ctx, store.CIFilter{Type: "server"})
	require.NoError(t, err)
	assert.Len(t, servers, 2)
	mcs, err = st.ListCIs(ctx, store.CIFilter{Type: controllerType})
	require.NoError(t, err)
	assert.Len(t, mcs, 1)
}
