// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

func collectBackups(t *testing.T, f *fakePVE) collection {
	t.Helper()
	cfg := f.config("pve-a")
	hc, err := cfg.httpClient(5 * time.Second)
	require.NoError(t, err)
	res, err := (&collector{cfg: cfg, pve: newPVEClient(cfg, hc), concurrency: 4, backups: true}).collect(context.Background())
	require.NoError(t, err)
	return res
}

func TestBackups(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	res := collectBackups(t, f)
	require.NotNil(t, res.Backups)
	req := *res.Backups
	assert.Equal(t, ingest.ModeSnapshot, req.Mode)
	assert.Equal(t, map[string]string{"cluster": "pve-a"}, req.Scope)
	items := itemsByName(req)

	ds := items["backup_datastore/pbs01.example.local/store1"]
	assert.JSONEq(t, `{"datastore_ref":"pbs01.example.local/store1"}`, asJSON(t, ds.Identity))
	assert.JSONEq(t, `{"server":"pbs01.example.local","datastore":"store1",
		"total_bytes":1000000000000,"used_percent":87}`, asJSON(t, ds.Observed))
	assert.Empty(t, ds.Keep)
	assert.NotContains(t, items, "backup_datastore/pbs01.example.local/store2", "a disabled storage is not read")
	assert.NotContains(t, f.requests, "/nodes/hv-01/storage/pbs-old/content")

	// app01 was created on 2026-01-01: the 2025 backup of VMID 101 belongs
	// to an earlier VM. The newest backup's verification failed; the one
	// before passed. The daily job (all) takes it.
	app := items["vm/app01.example.local"]
	assert.Equal(t, itemsByName(res.Request)["vm/app01.example.local"].Identity, app.Identity, "same identity as the main request")
	assert.JSONEq(t, `{"backup_count":2,"last_backup_at":"2026-05-08T00:00:00Z","oldest_backup_at":"2026-05-07T00:00:00Z","last_backup_verify":"failed",
		"last_verified_backup_at":"2026-05-07T00:00:00Z","last_backup_size_bytes":1073741824,"last_backup_encrypted":true,
		"backup_scheduled":true,"backup_jobs":[{"id":"backup-daily","schedule":"21:00","storage":"pbs-a","mode":"snapshot","retention":"keep-daily=7,keep-weekly=4"}]}`,
		asJSON(t, app.Observed))
	require.Len(t, app.Relationships, 1)
	assert.Equal(t, "backed_up_to", app.Relationships[0].Type)
	assert.JSONEq(t, `{"datastore_ref":"pbs01.example.local/store1"}`, asJSON(t, app.Relationships[0].To.Identity))
	assert.JSONEq(t, `{"storages":["pbs-a"]}`, string(app.Relationships[0].Attributes))

	// No meta ctime: every backup of the VMID counts. Two jobs take it
	// (all, and by VMID); a job's prune object is written as a string.
	assert.JSONEq(t, `{"backup_count":1,"last_backup_at":"2026-05-07T00:00:00Z","oldest_backup_at":"2026-05-07T00:00:00Z","last_backup_verify":"none",
		"last_backup_encrypted":false,"backup_scheduled":true,"backup_jobs":[
		{"id":"backup-daily","schedule":"21:00","storage":"pbs-a","mode":"snapshot","retention":"keep-daily=7,keep-weekly=4"},
		{"id":"backup-db","schedule":"sat 02:00","storage":"pbs-a","retention":"keep-last=3,keep-weekly=8"}]}`,
		asJSON(t, items["vm/db01"].Observed))
	// Excluded from "all", in no other job (the disabled one doesn't count),
	// no backups: a count of 0 and no edges (an empty list clears old ones).
	build := items["vm/build01"]
	assert.JSONEq(t, `{"backup_count":0,"backup_scheduled":false}`, asJSON(t, build.Observed))
	assert.NotNil(t, build.Relationships)
	assert.Empty(t, build.Relationships)
	assert.NotContains(t, items, "vm/ct01", "containers are not collected")
	// Excluded from "all", taken by its pool's job on its node.
	assert.JSONEq(t, `{"backup_count":0,"backup_scheduled":true,"backup_jobs":[{"id":"backup-legacy","schedule":"sun 03:00","storage":"pbs-a","mode":"stop"}]}`,
		asJSON(t, items["vm/legacy01"].Observed))
}

func TestBackupJobCovers(t *testing.T) {
	off := pveNumber(0)
	v := vmRead{vmid: 101, node: "hv-01", pool: "web"}
	for name, tc := range map[string]struct {
		job  backupJob
		want bool
	}{
		"all":                 {backupJob{All: 1}, true},
		"all, excluded":       {backupJob{All: 1, Exclude: "100, 101"}, false},
		"all, other node":     {backupJob{All: 1, Node: "hv-02"}, false},
		"disabled":            {backupJob{All: 1, Enabled: &off}, false},
		"by vmid":             {backupJob{VMID: "100,101"}, true},
		"by vmid, not it":     {backupJob{VMID: "1010"}, false},
		"vmid wins over all":  {backupJob{VMID: "102", All: 1}, false},
		"pool":                {backupJob{Pool: "web"}, true},
		"other pool":          {backupJob{Pool: "db"}, false},
		"pool wins over vmid": {backupJob{Pool: "web", VMID: "102"}, true},
		"nothing selected":    {backupJob{}, false},
	} {
		assert.Equal(t, tc.want, tc.job.covers(v), name)
	}
}

// Jobs or a datastore's size that can't be read keep their last values;
// the rest is sent.
func TestBackupsPartlyUnreadable(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	f.fail("/cluster/backup", http.StatusForbidden)
	f.fail("/nodes/hv-01/storage/pbs-a/status", http.StatusInternalServerError)
	res := collectBackups(t, f)
	require.NotNil(t, res.Backups)
	items := itemsByName(*res.Backups)
	ds := items["backup_datastore/pbs01.example.local/store1"]
	assert.Equal(t, datastoreStatusKeys, ds.Keep)
	assert.NotContains(t, ds.Observed, "used_percent")
	app := items["vm/app01.example.local"]
	assert.Equal(t, backupJobKeys, app.Keep)
	assert.NotContains(t, app.Observed, "backup_scheduled")
	assert.Contains(t, app.Observed, "last_backup_at")
	assert.True(t, slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.HasPrefix(w, "backup jobs not read: ") }), res.Warnings)
	assert.True(t, slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "datastore pbs01.example.local/store1: size not read")
	}), res.Warnings)
}

func TestBackupsUnreadable(t *testing.T) {
	f := newFakePVE(t, "pve-a.json")
	f.fail("/nodes/hv-01/storage/pbs-a/content", http.StatusInternalServerError)
	res := collectBackups(t, f)
	assert.Nil(t, res.Backups, "nothing is sent, so the last values stay")
	assert.Equal(t, ingest.ModeSnapshot, res.Request.Mode, "the main snapshot is unaffected")
	assert.True(t, slices.ContainsFunc(res.Warnings, func(w string) bool {
		return w == "backups not sent this run: storage pbs-a: GET /nodes/hv-01/storage/pbs-a/content?content=backup: 500 injected failure"
	}), res.Warnings)

	// A degraded main run sends the backups as a delta too.
	f = newFakePVE(t, "pve-a.json")
	f.fail("/nodes/hv-02/qemu/103/config", http.StatusInternalServerError)
	res = collectBackups(t, f)
	require.NotNil(t, res.Backups)
	assert.Equal(t, ingest.ModeDelta, res.Backups.Mode)
	assert.NotContains(t, itemsByName(*res.Backups), "vm/build01")
}

// Proxmox VE leaves out backups a token may not access, without an error:
// with PVEAuditor's privileges alone every storage looks empty, so the
// collector refuses to report every VM without backups.
func TestBackupsPrivileges(t *testing.T) {
	auditor := []string{"Datastore.Audit", "VM.Audit", "Sys.Audit"}
	f := newFakePVE(t, "pve-a.json")
	f.grant("/storage/pbs-a", auditor...)
	f.grant("/vms", auditor...)
	res := collectBackups(t, f)
	assert.Nil(t, res.Backups, "nothing is sent, so the last values stay")
	assert.NotContains(t, f.requests, "/nodes/hv-01/storage/pbs-a/content")
	assert.True(t, slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "backups not sent this run: storage pbs-a: no Datastore.AllocateSpace on /storage/pbs-a: the token would see no backups")
	}), res.Warnings)

	f = newFakePVE(t, "pve-a.json")
	f.grant("/storage/pbs-a", "Datastore.AllocateSpace", "Datastore.Audit")
	f.grant("/vms", auditor...)
	res = collectBackups(t, f)
	assert.Nil(t, res.Backups)
	assert.True(t, slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "backups not sent this run: storage pbs-a: no VM.Backup on /vms: ")
	}), res.Warnings)

	// Datastore.Allocate on the storage is enough on its own.
	f = newFakePVE(t, "pve-a.json")
	f.grant("/storage/pbs-a", "Datastore.Allocate")
	f.grant("/vms", auditor...)
	require.NotNil(t, collectBackups(t, f).Backups)

	// The backup role alone on /vms replaces PVEAuditor there: no VM.Audit,
	// so no VMs would be seen, and nothing is sent at all.
	f = newFakePVE(t, "pve-a.json")
	f.grant("/vms", "VM.Backup", "Datastore.AllocateSpace")
	cfg := f.config("pve-a")
	hc, err := cfg.httpClient(5 * time.Second)
	require.NoError(t, err)
	_, err = (&collector{cfg: cfg, pve: newPVEClient(cfg, hc), concurrency: 4, backups: true}).collect(context.Background())
	assert.ErrorContains(t, err, "no VM.Audit on /vms")

	// Privileges that can't be read don't stop the listing.
	f = newFakePVE(t, "pve-a.json")
	f.fail("/access/permissions", http.StatusForbidden)
	require.NotNil(t, collectBackups(t, f).Backups)
}

func TestVMCreatedAt(t *testing.T) {
	assert.Equal(t, int64(1700000000), vmCreatedAt(vmConfig{"meta": json.RawMessage(`"creation-qemu=8.1.2,ctime=1700000000"`)}))
	assert.Equal(t, int64(0), vmCreatedAt(vmConfig{"meta": json.RawMessage(`"creation-qemu=8.1.2"`)}))
	assert.Equal(t, int64(0), vmCreatedAt(vmConfig{}))
}
