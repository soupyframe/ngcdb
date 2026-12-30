// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const adminToken = "ngcdb_collect_proxmox_test_token_not_secret"

// ngcdbEnv is a real ngcdb server (API + Postgres) with the infra pack.
type ngcdbEnv struct {
	t     *testing.T
	url   string
	token string // the collector's own token, as the docs say to make it
	dsn   string
}

func newNgcdb(t *testing.T) *ngcdbEnv {
	t.Helper()
	ctx := context.Background()
	st, dsn := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, adminToken)
	require.NoError(t, err)
	a := store.Actor{Name: "token:admin", Source: "api"}
	token, err := st.IssueToken(ctx, a, store.TokenSpec{Name: "collector", Scopes: []string{store.ScopeCollect},
		Grant: &store.Grant{Source: "proxmox", MoreSources: []string{"proxmox-backup"}}})
	require.NoError(t, err)

	pack, err := schema.LoadPaths(filepath.Join("..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, a, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, a, rt, false)
		require.NoError(t, err)
	}
	srv := httptest.NewServer(api.New(st, nil, api.WithStaleAfterRuns(1)))
	t.Cleanup(srv.Close)
	return &ngcdbEnv{t: t, url: srv.URL, token: token, dsn: dsn}
}

func (n *ngcdbEnv) changeLogRows() int {
	n.t.Helper()
	conn, err := pgx.Connect(context.Background(), n.dsn)
	require.NoError(n.t, err)
	defer conn.Close(context.Background())
	var count int
	require.NoError(n.t, conn.QueryRow(context.Background(), `SELECT count(*) FROM change_log`).Scan(&count))
	return count
}

func (n *ngcdbEnv) get(path string, out any) {
	n.t.Helper()
	req, err := http.NewRequest(http.MethodGet, n.url+path, nil)
	require.NoError(n.t, err)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(n.t, err)
	defer resp.Body.Close()
	require.Equal(n.t, http.StatusOK, resp.StatusCode, path)
	require.NoError(n.t, json.NewDecoder(resp.Body).Decode(out))
}

func (n *ngcdbEnv) ci(typ, name string) store.CI {
	n.t.Helper()
	var cis []store.CI
	n.get("/api/v1/cis?type="+typ+"&name="+url.QueryEscape(name), &cis)
	require.Len(n.t, cis, 1, "%s %s", typ, name)
	var full store.CI
	n.get("/api/v1/cis/"+cis[0].ID, &full)
	return full
}

func observed(t *testing.T, c store.CI, key string) string {
	t.Helper()
	av, ok := c.Attributes[key]
	require.True(t, ok, "%s has no %s", c.Name, key)
	require.NotNil(t, av.Observed, "%s.%s observed", c.Name, key)
	assert.Equal(t, "proxmox", av.Observed.Source)
	return string(av.Observed.Value)
}

// collectAndSend runs one cluster the way run does and returns the
// server's answer.
func (n *ngcdbEnv) collectAndSend(f *fakePVE) (collection, ingest.Response) {
	n.t.Helper()
	res, err := collectWith(n.t, f.config("pve-a"))
	require.NoError(n.t, err)
	push := &ingest.Client{BaseURL: n.url, Token: n.token, Source: "proxmox", HTTPClient: &http.Client{Timeout: time.Minute}}
	resp, err := push.Send(context.Background(), res.Request)
	require.NoError(n.t, err)
	require.Empty(n.t, resp.Errors)
	return res, resp
}

func TestCollectorAgainstNgcdb(t *testing.T) {
	n := newNgcdb(t)
	f := newFakePVE(t, "pve-a.json")

	// 1. First run through the real command line path (backups have their
	// own test, TestBackupsAgainstNgcdb).
	env := map[string]string{"NGCDB_URL": n.url, "NGCDB_TOKEN": n.token, "PVE_TOKEN_SECRET_PVE_A": fakeSecret}
	code, _, stderr := runCmd(t, env, "-backup-source", "", "-cluster", f.spec("pve-a"))
	require.Zero(t, code, stderr)
	assert.Contains(t, stderr, "created=7")
	assert.Contains(t, stderr, "edges_created=4")

	app := n.ci("vm", "app01.example.local")
	assert.Equal(t, store.StatusActive, app.Status)
	assert.Equal(t, `"6f1a2b3c-0000-4000-8000-000000000101"`, observed(t, app, "smbios_uuid"))
	assert.JSONEq(t, `["192.0.2.11","198.51.100.11","2001:db8::11"]`, observed(t, app, "ip_addresses"))
	assert.JSONEq(t, `true`, observed(t, app, "guest_agent"))
	var hist []store.Change
	n.get("/api/v1/cis/"+app.ID+"/history", &hist)
	require.NotEmpty(t, hist)
	assert.Equal(t, "token:collector", hist[0].Actor)
	assert.Equal(t, "proxmox", hist[0].Source)

	var rels []store.Relationship
	n.get("/api/v1/cis/"+app.ID+"/relationships", &rels)
	require.Len(t, rels, 1)
	hv1 := n.ci("server", "hv-01")
	assert.Equal(t, "runs_on", rels[0].Type)
	assert.Equal(t, hv1.ID, rels[0].ToCI)
	assert.Equal(t, "proxmox", rels[0].Source)
	assert.JSONEq(t, `"hv-01.example.local"`, observed(t, hv1, "fqdn"))
	assert.JSONEq(t, `"pve-manager/8.2.4"`, observed(t, hv1, "hypervisor_version"))
	assert.JSONEq(t, `["hypervisor"]`, observed(t, hv1, "role"))

	// 2. Idempotent: the same cluster state writes nothing.
	before := n.changeLogRows()
	_, resp := n.collectAndSend(f)
	assert.Equal(t, ingest.Counts{Received: 7, Unchanged: 7}, resp.Counts)
	assert.Equal(t, before, n.changeLogRows(), "a second identical run writes no change_log rows")

	// 3. A VM that can't be read: a delta, so nothing goes stale.
	f.fail("/nodes/hv-02/qemu/103/config", http.StatusInternalServerError)
	res, resp := n.collectAndSend(f)
	assert.Equal(t, ingest.ModeDelta, res.Request.Mode)
	assert.Zero(t, resp.Counts.Stale)
	assert.Equal(t, store.StatusActive, n.ci("vm", "build01").Status)
	delete(f.failures, "/nodes/hv-02/qemu/103/config")

	// 4. A VM removed from the cluster goes stale; the others don't.
	f.hide(103)
	_, resp = n.collectAndSend(f)
	assert.Equal(t, 1, resp.Counts.Stale)
	assert.Equal(t, store.StatusStale, n.ci("vm", "build01").Status)
	assert.Equal(t, store.StatusActive, n.ci("vm", "db01").Status)

	// 5. It comes back (for example restored): active again, same CI.
	stale := n.ci("vm", "build01")
	delete(f.hidden, 103)
	_, resp = n.collectAndSend(f)
	assert.Equal(t, 1, resp.Counts.Revived)
	back := n.ci("vm", "build01")
	assert.Equal(t, stale.ID, back.ID)
	assert.Equal(t, store.StatusActive, back.Status)

	// 6. A restore with a new VMID keeps the CI: identity is the SMBIOS UUID.
	f.data.Configs["203"] = f.data.Configs["103"]
	for _, row := range f.data.Resources {
		if row["vmid"] == float64(103) {
			row["vmid"], row["id"] = float64(203), "qemu/203"
		}
	}
	_, resp = n.collectAndSend(f)
	assert.Equal(t, 1, resp.Counts.Updated)
	assert.Zero(t, resp.Counts.Created)
	moved := n.ci("vm", "build01")
	assert.Equal(t, stale.ID, moved.ID)
	assert.JSONEq(t, `203`, observed(t, moved, "vmid"))

	// 7. What the collector can't read this run keeps its value, although
	// a snapshot removes keys an item leaves out: a node whose status
	// call fails keeps its hardware, a VM that stopped keeps its in-guest
	// IPs, and a token that may not query the agent changes nothing.
	f.fail("/nodes/hv-01/status", http.StatusInternalServerError)
	f.fail("/nodes/hv-02/qemu/102/agent/network-get-interfaces", http.StatusForbidden)
	for _, row := range f.data.Resources {
		if row["vmid"] == float64(101) {
			row["status"] = "stopped"
		}
	}
	db := n.ci("vm", "db01")
	res, resp = n.collectAndSend(f)
	require.Equal(t, ingest.ModeSnapshot, res.Request.Mode)
	assert.Empty(t, resp.Errors)
	hv1 = n.ci("server", "hv-01")
	assert.JSONEq(t, `"pve-manager/8.2.4"`, observed(t, hv1, "hypervisor_version"), "hardware kept")
	app = n.ci("vm", "app01.example.local")
	assert.JSONEq(t, `"stopped"`, observed(t, app, "power_state"))
	assert.JSONEq(t, `["192.0.2.11","198.51.100.11","2001:db8::11"]`, observed(t, app, "ip_addresses"), "IPs kept while stopped")
	assert.JSONEq(t, `true`, observed(t, app, "guest_agent"))
	assert.Equal(t, observed(t, db, "guest_agent"), observed(t, n.ci("vm", "db01"), "guest_agent"), "agent not readable: unchanged")
}

// Backups go through the real command line path as a second request with
// their own source; an unreadable backup storage leaves the last values.
func TestBackupsAgainstNgcdb(t *testing.T) {
	n := newNgcdb(t)
	f := newFakePVE(t, "pve-a.json")
	env := map[string]string{"NGCDB_URL": n.url, "NGCDB_TOKEN": n.token, "PVE_TOKEN_SECRET_PVE_A": fakeSecret}
	code, _, stderr := runCmd(t, env, "-cluster", f.spec("pve-a"))
	require.Zero(t, code, stderr)
	assert.Contains(t, stderr, "source=proxmox-backup")

	backup := func(c store.CI, key string) string {
		t.Helper()
		av, ok := c.Attributes[key]
		require.True(t, ok, "%s has no %s", c.Name, key)
		require.NotNil(t, av.Observed)
		assert.Equal(t, "proxmox-backup", av.Observed.Source)
		return string(av.Observed.Value)
	}
	app := n.ci("vm", "app01.example.local")
	assert.JSONEq(t, `2`, backup(app, "backup_count"))
	assert.JSONEq(t, `"2026-05-08T00:00:00Z"`, backup(app, "last_backup_at"))
	assert.JSONEq(t, `"failed"`, backup(app, "last_backup_verify"))
	assert.JSONEq(t, `"2026-05-07T00:00:00Z"`, backup(app, "last_verified_backup_at"))
	assert.JSONEq(t, `true`, backup(app, "backup_scheduled"))
	assert.JSONEq(t, `[{"id":"backup-daily","schedule":"21:00","storage":"pbs-a","mode":"snapshot","retention":"keep-daily=7,keep-weekly=4"}]`,
		backup(app, "backup_jobs"))
	build := n.ci("vm", "build01")
	assert.JSONEq(t, `0`, backup(build, "backup_count"))
	assert.JSONEq(t, `false`, backup(build, "backup_scheduled"))
	ds := n.ci("backup_datastore", "pbs01.example.local/store1")
	assert.JSONEq(t, `87`, backup(ds, "used_percent"))
	var rels []store.Relationship
	n.get("/api/v1/cis/"+app.ID+"/relationships?type=backed_up_to", &rels)
	require.Len(t, rels, 1)
	assert.Equal(t, ds.ID, rels[0].ToCI)
	assert.Equal(t, "proxmox-backup", rels[0].Source)

	// The same state again writes nothing.
	before := n.changeLogRows()
	code, _, stderr = runCmd(t, env, "-cluster", f.spec("pve-a"))
	require.Zero(t, code, stderr)
	assert.Equal(t, before, n.changeLogRows())

	// The backup storage can't be read: exit 1, the VMs are still sent,
	// and the backup values and edges stay as they were.
	f.fail("/nodes/hv-01/storage/pbs-a/content", http.StatusInternalServerError)
	code, _, stderr = runCmd(t, env, "-cluster", f.spec("pve-a"))
	assert.Equal(t, 1, code, stderr)
	assert.Contains(t, stderr, "backups not sent this run")
	app = n.ci("vm", "app01.example.local")
	assert.JSONEq(t, `2`, backup(app, "backup_count"))
	n.get("/api/v1/cis/"+app.ID+"/relationships?type=backed_up_to", &rels)
	assert.Len(t, rels, 1)
}
