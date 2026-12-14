// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
)

func collectFake(t *testing.T, f *fakePVE) collection {
	t.Helper()
	res, err := collectWith(t, f.config("pve-a"))
	require.NoError(t, err)
	return res
}

func collectWith(t *testing.T, cfg clusterConfig) (collection, error) {
	t.Helper()
	hc, err := cfg.httpClient(5 * time.Second)
	require.NoError(t, err)
	return (&collector{cfg: cfg, pve: newPVEClient(cfg, hc), concurrency: 4}).collect(context.Background())
}

func itemsByName(req ingest.Request) map[string]ingest.Item {
	m := map[string]ingest.Item{}
	for _, it := range req.Items {
		m[it.Type+"/"+it.Name] = it
	}
	return m
}

func asJSON(t *testing.T, m map[string]json.RawMessage) string {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

func TestCollect(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	res := collectFake(t, f)

	req := res.Request
	assert.False(t, res.Degraded)
	assert.Empty(t, res.Warnings)
	assert.Equal(t, ingest.ModeSnapshot, req.Mode)
	assert.Equal(t, map[string]string{"cluster": "pve-a"}, req.Scope)

	items := itemsByName(req)
	require.Len(t, req.Items, 7, "3 servers and 4 VMs; the template, the container and storage are skipped")
	for _, k := range []string{"server/hv-01", "server/hv-02", "server/hv-03", "vm/app01.example.local", "vm/db01", "vm/build01", "vm/legacy01"} {
		assert.Contains(t, items, k)
	}

	// Nodes are servers with role hypervisor: FQDN identity from the
	// configured domain; hardware from status.
	hv1 := items["server/hv-01"]
	assert.JSONEq(t, `{"fqdn":"hv-01.example.local"}`, asJSON(t, hv1.Identity))
	assert.JSONEq(t, `{
		"role":["hypervisor"],"cluster":"pve-a","hypervisor_status":"online","cpu_model":"Example CPU 9000 @ 2.40GHz",
		"cpu_cores":32,"cpu_sockets":2,"cpu_threads":64,"memory_mb":258048,
		"hypervisor_version":"pve-manager/8.2.4","kernel_version":"Linux 6.8.8-2-pve #1 SMP PREEMPT_DYNAMIC PMX 6.8.8-2"
	}`, asJSON(t, hv1.Observed))
	assert.JSONEq(t, asJSON(t, hv1.Observed), asJSON(t, items["server/hv-02"].Observed), "numeric strings decode like numbers")
	// Offline: reported, without a status call.
	assert.JSONEq(t, `{"role":["hypervisor"],"cluster":"pve-a","hypervisor_status":"offline"}`, asJSON(t, items["server/hv-03"].Observed))
	assert.NotContains(t, f.requests, "/nodes/hv-03/status")

	// A full VM: UUID lower-cased, MAC of net0 as primary_mac, the name as
	// FQDN, agent IPs without loopback and link-local.
	app := items["vm/app01.example.local"]
	assert.JSONEq(t, `{"smbios_uuid":"6f1a2b3c-0000-4000-8000-000000000101","primary_mac":"bc:24:11:00:01:01","fqdn":"app01.example.local"}`, asJSON(t, app.Identity))
	assert.JSONEq(t, `{
		"cluster":"pve-a","vmid":101,"power_state":"running","vcpus":4,"memory_mb":4096,"os_type":"l26",
		"mac_addresses":["bc:24:11:00:01:01","bc:24:11:00:01:02"],"hypervisor_tags":["prod","web"],
		"onboot":true,"ha_state":"started","guest_agent":true,
		"ip_addresses":["192.0.2.11","198.51.100.11","2001:db8::11"]
	}`, asJSON(t, app.Observed))
	require.Len(t, app.Relationships, 1)
	assert.Equal(t, "runs_on", app.Relationships[0].Type)
	assert.Equal(t, "server", app.Relationships[0].To.Type)
	assert.JSONEq(t, `{"fqdn":"hv-01.example.local"}`, asJSON(t, app.Relationships[0].To.Identity))

	// Agent enabled but not answering: guest_agent false, no IPs.
	db := items["vm/db01"]
	assert.JSONEq(t, `{"smbios_uuid":"6f1a2b3c-0000-4000-8000-000000000102","primary_mac":"bc:24:11:00:01:03"}`, asJSON(t, db.Identity))
	assert.JSONEq(t, `false`, string(db.Observed["guest_agent"]))
	assert.NotContains(t, db.Observed, "ip_addresses")
	assert.JSONEq(t, `4`, string(db.Observed["vcpus"]))
	assert.JSONEq(t, `false`, string(db.Observed["onboot"]))
	assert.JSONEq(t, `"none"`, string(db.Observed["ha_state"]))
	assert.JSONEq(t, `[]`, string(db.Observed["hypervisor_tags"]))

	// Stopped: the agent isn't asked, and guest_agent keeps its last value.
	build := items["vm/build01"]
	assert.NotContains(t, build.Observed, "guest_agent")
	assert.JSONEq(t, `2048`, string(build.Observed["memory_mb"]), `memory "current=2048"`)
	assert.JSONEq(t, `["build","ci"]`, string(build.Observed["hypervisor_tags"]))
	assert.JSONEq(t, `"stopped"`, string(build.Observed["power_state"]))
	assert.NotContains(t, f.requests, "/nodes/hv-02/qemu/103/agent/network-get-interfaces")

	// No UUID, no NIC, no dotted name: the CI name is the last resort.
	legacy := items["vm/legacy01"]
	assert.JSONEq(t, `{"name":"legacy01"}`, asJSON(t, legacy.Identity))
	assert.JSONEq(t, `false`, string(legacy.Observed["guest_agent"]), "agent not enabled in the config")
	assert.JSONEq(t, `[]`, string(legacy.Observed["mac_addresses"]))
}

// Every attribute the collector sends must validate against the infra
// schema pack, with the kind ingest writes (observed).
func TestCollectMatchesSchemaPack(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	res := collectFake(t, f)

	pack, err := schema.LoadPaths(filepath.Join("..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	types := map[string]schema.CIType{}
	compiled := map[string]*schema.Compiled{}
	for _, ct := range pack.CITypes {
		c, err := schema.Compile(ct.Name, ct.AttributeSchema)
		require.NoError(t, err)
		types[ct.Name], compiled[ct.Name] = ct, c
	}
	rels := map[string]schema.RelationshipType{}
	for _, rt := range pack.RelationshipTypes {
		rels[rt.Name] = rt
	}

	for _, it := range res.Request.Items {
		c := compiled[it.Type]
		require.NotNil(t, c, it.Type)
		for k, v := range it.Identity {
			assert.Contains(t, types[it.Type].IdentityKeys, k, "%s %s: identity key", it.Type, it.Name)
			if k != schema.IdentityName {
				assert.NoError(t, c.ValidateValue(k, schema.Observed, v), "%s %s: %s", it.Type, it.Name, k)
			}
		}
		for k, v := range it.Observed {
			assert.NoError(t, c.ValidateValue(k, schema.Observed, v), "%s %s: %s=%s", it.Type, it.Name, k, v)
		}
		for _, e := range it.Relationships {
			rt, ok := rels[e.Type]
			require.True(t, ok, e.Type)
			assert.Contains(t, rt.FromTypes, it.Type)
			assert.Contains(t, rt.ToTypes, e.To.Type)
		}
	}
}

func TestCollectDegradesToDeltaWhenAVMIsUnreadable(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	f.fail("/nodes/hv-02/qemu/102/config", http.StatusInternalServerError)
	res := collectFake(t, f)

	assert.True(t, res.Degraded)
	assert.Equal(t, ingest.ModeDelta, res.Request.Mode, "a snapshot would mark db01 stale")
	assert.NotContains(t, itemsByName(res.Request), "vm/db01")
	assert.Len(t, res.Request.Items, 6)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "vm 102 (db01)")
}

func TestCollectNodeStatusFailureKeepsTheNode(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	f.fail("/nodes/hv-02/status", http.StatusInternalServerError)
	res := collectFake(t, f)

	assert.False(t, res.Degraded)
	assert.Equal(t, ingest.ModeSnapshot, res.Request.Mode)
	assert.JSONEq(t, `{"role":["hypervisor"],"cluster":"pve-a","hypervisor_status":"online"}`, asJSON(t, itemsByName(res.Request)["server/hv-02"].Observed))
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "node hv-02")
}

func TestCollectAgentForbiddenSaysNothing(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	f.fail("/nodes/hv-01/qemu/101/agent/network-get-interfaces", http.StatusForbidden)
	res := collectFake(t, f)

	app := itemsByName(res.Request)["vm/app01.example.local"]
	assert.NotContains(t, app.Observed, "guest_agent", "a missing privilege is not a missing agent")
	assert.NotContains(t, app.Observed, "ip_addresses")
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "not readable with this token")
}

func TestCollectFailsWithoutResources(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	cfg := f.config("pve-a")
	cfg.Secret = "wrong"
	_, err := collectWith(t, cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")

	// A token that sees no nodes must not produce an empty snapshot.
	f.data.Resources = nil
	_, err = collectWith(t, f.config("pve-a"))
	assert.ErrorContains(t, err, "no nodes")
}

func TestCollectWithoutDomainUsesNodeName(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	cfg := f.config("pve-a")
	cfg.Domain = ""
	res, err := collectWith(t, cfg)
	require.NoError(t, err)
	items := itemsByName(res.Request)
	assert.JSONEq(t, `{"name":"hv-01"}`, asJSON(t, items["server/hv-01"].Identity))
	assert.JSONEq(t, `{"name":"hv-01"}`, asJSON(t, items["vm/app01.example.local"].Relationships[0].To.Identity))
	// Each node identified by name is a warning: an agent on it would make
	// a second server CI.
	for _, node := range []string{"hv-01", "hv-02", "hv-03"} {
		assert.True(t, slices.ContainsFunc(res.Warnings, func(w string) bool {
			return strings.HasPrefix(w, "node "+node+": no domain=")
		}), "%s: %v", node, res.Warnings)
	}
}

func TestCollectWithoutDomainUsesDNSSearchDomain(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	cfg := f.config("pve-a")
	cfg.Domain = ""
	f.data.DNS = map[string]json.RawMessage{
		"hv-01": json.RawMessage(`{"search":"Example.Local.","dns1":"192.0.2.53"}`),
		"hv-02": json.RawMessage(`{"search":"site2.example.local"}`),
	}
	res, err := collectWith(t, cfg)
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)
	items := itemsByName(res.Request)
	assert.JSONEq(t, `{"fqdn":"hv-01.example.local"}`, asJSON(t, items["server/hv-01"].Identity))
	assert.JSONEq(t, `{"fqdn":"hv-02.site2.example.local"}`, asJSON(t, items["server/hv-02"].Identity))
	// hv-03 is offline, so its DNS isn't asked; it takes the domain most
	// nodes have (here a tie, broken by name), not its bare name.
	assert.NotContains(t, f.requests, "/nodes/hv-03/dns")
	assert.JSONEq(t, `{"fqdn":"hv-03.example.local"}`, asJSON(t, items["server/hv-03"].Identity))
	assert.JSONEq(t, `{"fqdn":"hv-01.example.local"}`, asJSON(t, items["vm/app01.example.local"].Relationships[0].To.Identity))

	// A node with no search domain takes the others' one too.
	f.data.DNS["hv-02"] = json.RawMessage(`{"search":""}`)
	res, err = collectWith(t, cfg)
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)
	assert.JSONEq(t, `{"fqdn":"hv-02.example.local"}`, asJSON(t, itemsByName(res.Request)["server/hv-02"].Identity))
}

func TestCollectWithDomainSkipsDNS(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	f.data.DNS = map[string]json.RawMessage{"hv-01": json.RawMessage(`{"search":"other.example.com"}`)}
	res := collectFake(t, f)
	assert.NotContains(t, f.requests, "/nodes/hv-01/dns")
	assert.JSONEq(t, `{"fqdn":"hv-01.example.local"}`, asJSON(t, itemsByName(res.Request)["server/hv-01"].Identity))
}

func TestParseCluster(t *testing.T) {
	env := map[string]string{"PVE_TOKEN_SECRET_PVE_A": " s3cret \n"}
	getenv := func(k string) string { return env[k] }

	c, err := parseCluster("name=pve-a, url=https://pve-a.example.local:8006/ ,token-id=ngcdb@pve!collector,domain=.example.local.,insecure", getenv)
	require.NoError(t, err)
	assert.Equal(t, clusterConfig{Name: "pve-a", URL: "https://pve-a.example.local:8006", TokenID: "ngcdb@pve!collector",
		Secret: "s3cret", Insecure: true, Domain: "example.local"}, c)

	secretFile := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secretFile, []byte("from-file\n"), 0o600))
	c, err = parseCluster("name=pve-b,url=http://192.0.2.10:8006,token-id=a@pve!b,insecure=false,secret-file="+secretFile, getenv)
	require.NoError(t, err)
	assert.Equal(t, "from-file", c.Secret)
	assert.False(t, c.Insecure)

	for spec, want := range map[string]string{
		"url=https://x.example.local,token-id=a@pve!b":                     "name must match",
		"name=pve-a,url=ftp://x,token-id=a@pve!b":                          "url must be",
		"name=pve-a,url=https://x.example.local,token-id=a@pve":            "token-id",
		"name=pve-c,url=https://x.example.local,token-id=a@pve!b":          "PVE_TOKEN_SECRET_PVE_C",
		"name=pve-a,url=https://x.example.local,token-id=a@pve!b,s=1":      "unknown key",
		"name=pve-a,url=https://x.example.local,token-id=a@pve!b,secret=x": "must not contain the secret",
	} {
		_, err := parseCluster(spec, getenv)
		assert.ErrorContains(t, err, want, spec)
	}
	assert.Equal(t, "PVE_TOKEN_SECRET_PVE_1_EXAMPLE", secretEnv("pve-1.example"))
	assert.Equal(t, []string{"a=1", "b=2", "c=3"}, splitClusterSpecs("a=1; b=2\n\nc=3;"))
}

func TestAgentIPsLeaveOutBridges(t *testing.T) {
	var ifaces []agentInterface
	require.NoError(t, json.Unmarshal([]byte(`[
		{"name": "lo", "ip-addresses": [{"ip-address": "127.0.0.1"}]},
		{"name": "eth0", "ip-addresses": [{"ip-address": "192.0.2.10"}, {"ip-address": "fe80::1"}]},
		{"name": "docker0", "ip-addresses": [{"ip-address": "198.51.100.1"}]},
		{"name": "br-0123456789ab", "ip-addresses": [{"ip-address": "198.51.100.17"}]},
		{"name": "veth1a2b3c"},
		{"name": "Ethernet 2", "ip-addresses": [{"ip-address": "203.0.113.5"}]},
		{"name": "vEthernet (WSL)", "ip-addresses": [{"ip-address": "198.51.100.33"}]}
	]`), &ifaces))
	assert.Equal(t, []string{"192.0.2.10", "203.0.113.5"}, agentIPs(ifaces))
}

func TestIsFQDN(t *testing.T) {
	for s, want := range map[string]bool{
		"app01.example.local": true,
		"hv-01.example.com":   true,
		"app01.x1":            true,
		"app01":               false,
		"app01-192.0.2.10":    false, // a name holding an address
		"app01.192.0.2.10":    false,
		"vm-1.5":              false,
		"app01.example.":      false,
		"app 01.example.com":  false,
	} {
		assert.Equal(t, want, isFQDN(s), s)
	}
}

func TestVMHelpers(t *testing.T) {
	cfg := vmConfig{
		"net2":  json.RawMessage(`"virtio=BC:24:11:00:00:03,bridge=vmbr0"`),
		"net0":  json.RawMessage(`"model=virtio,macaddr=BC:24:11:00:00:01"`),
		"net10": json.RawMessage(`"e1000=BC:24:11:00:00:0A"`),
		"netx":  json.RawMessage(`"virtio=BC:24:11:00:00:FF"`),
		"vcpus": json.RawMessage(`"3"`), "cores": json.RawMessage(`4`),
	}
	assert.Equal(t, []string{"bc:24:11:00:00:01", "bc:24:11:00:00:03", "bc:24:11:00:00:0a"}, vmMACs(cfg))
	assert.Equal(t, int64(3), vmVCPUs(cfg), "vcpus (hotplug) wins over cores × sockets")
	assert.Equal(t, int64(1), vmVCPUs(vmConfig{}))
	assert.Equal(t, "pve-manager/8.2.4", pveManagerVersion("pve-manager/8.2.4/faa83925c9641325"))
	assert.Equal(t, "", powerState("prelaunch"))
}

// fakeNgcdb records ingest requests and answers with resp.
func fakeNgcdb(t *testing.T, resp func(ingest.Request) (int, any)) (*httptest.Server, *[]ingest.Request) {
	t.Helper()
	var got []ingest.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method != http.MethodPost || (path != "/api/v1/ingest/proxmox" && path != "/api/v1/ingest/proxmox-backup") || r.Header.Get("Authorization") != "Bearer ngcdb_test" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var req ingest.Request
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if path == "/api/v1/ingest/proxmox-backup" {
			// Mark backup requests so tests can tell the two apart.
			req.Scope["source"] = "proxmox-backup"
		}
		got = append(got, req)
		status, body := resp(req)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func runCmd(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, func(k string) string { return env[k] }, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRunSendsOneSnapshotPerCluster(t *testing.T) {
	a, b := newFakePVE(t, "pve-a.json"), newFakePVE(t, "pve-a.json")
	srv, got := fakeNgcdb(t, func(req ingest.Request) (int, any) {
		return http.StatusOK, ingest.Response{RunID: "r1", Counts: ingest.Counts{Received: len(req.Items)}}
	})
	env := map[string]string{
		"NGCDB_URL": srv.URL, "NGCDB_TOKEN": "ngcdb_test",
		"PVE_TOKEN_SECRET_PVE_A": fakeSecret, "PVE_TOKEN_SECRET_PVE_B": fakeSecret,
		"PVE_CLUSTERS": a.spec("pve-a") + ";" + b.spec("pve-b"),
	}
	code, _, stderr := runCmd(t, env)
	assert.Zero(t, code, stderr)
	require.Len(t, *got, 4, "per cluster: the snapshot, then its backups")
	for i, want := range []map[string]string{
		{"cluster": "pve-a"}, {"cluster": "pve-a", "source": "proxmox-backup"},
		{"cluster": "pve-b"}, {"cluster": "pve-b", "source": "proxmox-backup"},
	} {
		assert.Equal(t, want, (*got)[i].Scope, i)
	}
	assert.Contains(t, stderr, "msg=sent")

	// -backup-source "" turns backups off.
	*got = nil
	code, _, stderr = runCmd(t, env, "-backup-source", "")
	assert.Zero(t, code, stderr)
	assert.Len(t, *got, 2)
}

func TestRunReportsFailures(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	env := map[string]string{"NGCDB_TOKEN": "ngcdb_test", "PVE_TOKEN_SECRET_PVE_A": fakeSecret}

	// The server rejects an item: exit 1, and the item is named.
	srv, _ := fakeNgcdb(t, func(req ingest.Request) (int, any) {
		return http.StatusOK, ingest.Response{Counts: ingest.Counts{Failed: 1},
			Errors: []ingest.ItemError{{Index: 0, Error: "validation failed", Details: []string{"cpu_cores: bad"}}}}
	})
	env["NGCDB_URL"] = srv.URL
	code, _, stderr := runCmd(t, env, "-cluster", f.spec("pve-a"))
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "item rejected")
	assert.Contains(t, stderr, "name=hv-01")

	// The server refuses the request.
	srv, _ = fakeNgcdb(t, func(req ingest.Request) (int, any) {
		return http.StatusUnprocessableEntity, map[string]any{"error": "validation failed", "details": []string{"bad scope"}}
	})
	env["NGCDB_URL"] = srv.URL
	code, _, stderr = runCmd(t, env, "-cluster", f.spec("pve-a"))
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "bad scope")

	// The cluster can't be read: nothing is sent.
	srv, got := fakeNgcdb(t, func(req ingest.Request) (int, any) { return http.StatusOK, ingest.Response{} })
	env["NGCDB_URL"] = srv.URL
	f.fail("/cluster/resources", http.StatusServiceUnavailable)
	code, _, stderr = runCmd(t, env, "-cluster", f.spec("pve-a"))
	assert.Equal(t, 1, code)
	assert.Empty(t, *got)
	assert.Contains(t, stderr, "nothing sent")
}

func TestRunDryRunAndUsage(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	env := map[string]string{"PVE_TOKEN_SECRET_PVE_A": fakeSecret}

	code, stdout, stderr := runCmd(t, env, "-dry-run", "-cluster", f.spec("pve-a"))
	require.Zero(t, code, stderr)
	var req ingest.Request
	require.NoError(t, json.NewDecoder(strings.NewReader(stdout)).Decode(&req))
	assert.Len(t, req.Items, 7)

	for args, want := range map[string]string{
		"":                            "no clusters",
		"-cluster " + f.spec("pve-a"): "NGCDB_TOKEN",
		"-cluster name=x":             "url must be",
		"-every 10s":                  "at least 1m",
		"-every 1h -dry-run":          "-dry-run",
		"-cluster " + f.spec("pve-a") + " -cluster " + f.spec("pve-a"): "listed twice",
	} {
		code, _, stderr := runCmd(t, env, strings.Fields(args)...)
		assert.Equal(t, 2, code, args)
		assert.Contains(t, stderr, want, args)
	}
}

func TestSharedIdentitiesPutsTheOneToKeepFirst(t *testing.T) {
	item := func(name, uuid, mac string) *ingest.Item {
		return &ingest.Item{Type: "vm", Name: name, Identity: map[string]json.RawMessage{
			"smbios_uuid": raw(uuid), "primary_mac": raw(mac)}}
	}
	ids := func(vms []vmRead) []int64 {
		var out []int64
		for _, v := range vms {
			out = append(out, v.vmid)
		}
		return out
	}

	// The old copy (lower VMID, stopped) and the restored one (running).
	vms := []vmRead{
		{vmid: 101, created: 100, item: item("app01", "u-1", "02:00:00:00:00:01")},
		{vmid: 102, item: item("app02", "u-2", "02:00:00:00:00:02")},
		{vmid: 2101, created: 200, running: true, item: item("app01", "u-1", "02:00:00:00:00:01")},
	}
	got, warns := sharedIdentities(vms)
	assert.Equal(t, []int64{102, 2101, 101}, ids(got))
	require.Len(t, warns, 1)
	assert.Contains(t, warns[0], `vm 2101 (app01) shares smbios_uuid "u-1", primary_mac "02:00:00:00:00:01" with vm 101`)
	assert.Contains(t, warns[0], "it records vm 2101 (running)")

	// Neither running: the newest, wherever its VMID falls.
	vms[2].running = false
	got, warns = sharedIdentities(vms)
	assert.Equal(t, []int64{102, 2101, 101}, ids(got))
	assert.Contains(t, warns[0], "it records vm 2101 (the newest)")

	// No creation times: the lowest VMID.
	vms[0].created, vms[2].created = 0, 0
	got, warns = sharedIdentities(vms)
	assert.Equal(t, []int64{101, 102, 2101}, ids(got))
	assert.Contains(t, warns[0], "it records vm 101 (the lowest VMID)")

	// Linked through different keys: one set.
	chain := []vmRead{
		{vmid: 1, item: item("a", "u-1", "m-1")},
		{vmid: 2, item: item("b", "u-1", "m-2")},
		{vmid: 3, running: true, item: item("c", "u-3", "m-2")},
	}
	got, warns = sharedIdentities(chain)
	assert.Equal(t, []int64{3, 1, 2}, ids(got))
	require.Len(t, warns, 1)
	assert.Contains(t, warns[0], "with vm 1, vm 2")

	got, warns = sharedIdentities(chain[:1])
	assert.Len(t, got, 1)
	assert.Empty(t, warns)
}
