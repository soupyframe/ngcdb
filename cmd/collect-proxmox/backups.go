// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
)

// Backups are read through Proxmox VE, not from the backup
// server: each cluster's Proxmox Backup Server storages list the backups,
// and the collector already knows every VM's identity, so a backup is
// matched to its VM by VMID within the cluster. A VMID can be reused after
// a VM is deleted, so only backups made after the VM was created (the
// "meta: ctime=" of its config) count.

const (
	typeBackupDatastore = "backup_datastore"
	relBackedUpTo       = "backed_up_to"
)

// Keys the backup request sometimes can't read: listed in Keep then, so
// their last values stay.
var (
	backupJobKeys       = []string{"backup_jobs", "backup_scheduled"}
	datastoreStatusKeys = []string{"total_bytes", "used_percent"}
)

// vmRead is a VM the main request reported, for the backup request.
type vmRead struct {
	item    *ingest.Item
	vmid    int64
	node    string
	pool    string
	created int64 // Unix seconds; 0 if the config has no meta ctime
	running bool
}

// splitIDs splits a comma-separated VMID list ("101,102").
func splitIDs(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// covers reports whether an enabled backup job takes the VM, as vzdump
// picks guests: its pool's members, else the job's vmid list, else every
// guest less exclude when all is set; and only on the job's node if it
// names one.
func (j backupJob) covers(v vmRead) bool {
	if j.Enabled != nil && *j.Enabled == 0 {
		return false
	}
	if j.Node != "" && j.Node != v.node {
		return false
	}
	id := strconv.FormatInt(v.vmid, 10)
	switch {
	case j.Pool != "":
		return j.Pool == v.pool
	case j.VMID != "":
		return slices.Contains(splitIDs(j.VMID), id)
	case j.All != 0:
		return !slices.Contains(splitIDs(j.Exclude), id)
	}
	return false
}

// retention is a job's prune-backups setting as "keep-daily=7,keep-last=3"
// (keys sorted), or "" when the job keeps the storage's own.
func (j backupJob) retention() string {
	var s string
	if json.Unmarshal(j.Prune, &s) == nil {
		return s
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(j.Prune, &m) != nil || len(m) == 0 {
		return ""
	}
	keys := slices.Sorted(maps.Keys(m))
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+strings.Trim(string(m[k]), `"`))
	}
	return strings.Join(parts, ",")
}

// jobEntry is a VM's backup_jobs entry for a job.
func (j backupJob) entry() map[string]string {
	e := map[string]string{"id": j.ID, "schedule": j.Schedule, "storage": j.Storage}
	if j.Mode != "" {
		e["mode"] = j.Mode
	}
	if r := j.retention(); r != "" {
		e["retention"] = r
	}
	return e
}

// vmCreatedAt returns the creation time from a VM config's meta property
// ("creation-qemu=8.1.2,ctime=1700000000"), or 0.
func vmCreatedAt(cfg vmConfig) int64 {
	s, ok := cfg.str("meta")
	if !ok {
		return 0
	}
	_, props := propertyString(s)
	ct, err := strconv.ParseInt(props["ctime"], 10, 64)
	if err != nil || ct < 0 {
		return 0
	}
	return ct
}

// errBackupPrivileges explains why a storage would list no backups.
// Proxmox VE lists a backup only to a token holding Datastore.Allocate on
// the storage, or Datastore.AllocateSpace on it and VM.Backup on the VM
// (PVE::Storage::check_volume_access); others are left out without an
// error, so a PVEAuditor token sees every storage empty.
const errBackupPrivileges = "the token would see no backups: Proxmox VE lists a backup only with " +
	"Datastore.AllocateSpace on the storage and VM.Backup on the VM (or Datastore.Allocate on the storage); " +
	"grant them (README, \"Backups\") or turn backups off with -backup-source \"\""

// canListBackups checks, before a storage is listed, that the token may
// see its backups, so a missing privilege is an error instead of every VM
// reporting none. VM.Backup is checked on /vms, where the README grants
// it. If the privileges can't be read, the listing goes ahead.
func (c *collector) canListBackups(ctx context.Context, st storage, vmsOK *bool) error {
	privs, err := c.pve.privileges(ctx, "/storage/"+st.Storage)
	if err != nil {
		return nil
	}
	switch {
	case privs["Datastore.Allocate"]:
		return nil
	case !privs["Datastore.AllocateSpace"]:
		return fmt.Errorf("no Datastore.AllocateSpace on /storage/%s: %s", st.Storage, errBackupPrivileges)
	case vmsOK != nil && !*vmsOK:
		return fmt.Errorf("no VM.Backup on /vms: %s", errBackupPrivileges)
	}
	return nil
}

// datastoreRef names a backup datastore across clusters: server/datastore.
func datastoreRef(st storage) string {
	return strings.ToLower(st.Server) + "/" + st.Datastore
}

// backupRequest lists the backups on every enabled Proxmox Backup Server
// storage and builds the backup request: one item per datastore, with its
// size, and one per VM with its backup attributes, the scheduled jobs that
// take it and backed_up_to edges. Every VM gets an item, so one without
// backups reports backup_count 0. An error means a storage could not be
// read, and nothing should be sent; the warnings are reads that failed but
// whose last values stay (jobs, a datastore's size).
func (c *collector) backupRequest(ctx context.Context, nodes []resource, vms []vmRead) (ingest.Request, []string, error) {
	req := ingest.Request{Scope: map[string]string{"cluster": c.cfg.Name}}
	var warns []string
	all, err := c.pve.storages(ctx)
	if err != nil {
		return req, nil, err
	}
	online := map[string]bool{}
	var onlineNodes []string
	for _, n := range nodes {
		if n.Status == "online" {
			online[n.Node] = true
			onlineNodes = append(onlineNodes, n.Node)
		}
	}

	type found struct {
		ctime     int64
		verified  string // ok, failed or "" (not verified)
		size      int64
		encrypted bool
		ref       string
		storage   string
	}
	byVMID := map[int64][]found{}
	var vmsOK *bool // VM.Backup on /vms; nil if it can't be read
	if privs, err := c.pve.privileges(ctx, "/vms"); err == nil {
		ok := privs["VM.Backup"]
		vmsOK = &ok
	}
	datastores := map[string]storage{}
	readFrom := map[string]string{} // datastore ref → a node that reads it
	for _, st := range all {
		if st.Type != "pbs" || st.Disable != 0 {
			continue
		}
		node := ""
		for _, n := range onlineNodes {
			if st.Nodes == "" || slices.Contains(strings.Split(st.Nodes, ","), n) {
				node = n
				break
			}
		}
		if node == "" {
			return req, nil, fmt.Errorf("storage %s: no online node can read it", st.Storage)
		}
		if err := c.canListBackups(ctx, st, vmsOK); err != nil {
			return req, nil, fmt.Errorf("storage %s: %w", st.Storage, err)
		}
		entries, err := c.pve.backups(ctx, node, st.Storage)
		if err != nil {
			return req, nil, fmt.Errorf("storage %s: %w", st.Storage, err)
		}
		ref := datastoreRef(st)
		if _, ok := datastores[ref]; !ok {
			datastores[ref] = st
			readFrom[ref] = node
		}
		for _, e := range entries {
			if e.Subtype != "" && e.Subtype != "qemu" {
				continue // containers are not collected
			}
			f := found{ctime: int64(e.CTime), size: int64(e.Size), encrypted: e.Encrypted != "", ref: ref, storage: st.Storage}
			if e.Verification != nil {
				f.verified = e.Verification.State
			}
			byVMID[int64(e.VMID)] = append(byVMID[int64(e.VMID)], f)
		}
	}

	refs := make([]string, 0, len(datastores))
	for ref := range datastores {
		refs = append(refs, ref)
	}
	slices.Sort(refs)
	for _, ref := range refs {
		st := datastores[ref]
		it := ingest.Item{
			Type: typeBackupDatastore, Name: ref,
			Identity: map[string]json.RawMessage{"datastore_ref": raw(ref)},
			Observed: map[string]json.RawMessage{"server": raw(strings.ToLower(st.Server)), "datastore": raw(st.Datastore)},
		}
		// The datastore's size, through one storage that uses it (every
		// namespace on it reports the same). Used space only as a whole
		// percentage: bytes change every run and would fill change_log.
		if ss, err := c.pve.storageStatus(ctx, readFrom[ref], st.Storage); err != nil {
			warns = append(warns, fmt.Sprintf("datastore %s: size not read (storage %s): %v", ref, st.Storage, err))
			it.Keep = datastoreStatusKeys
		} else if ss.Total > 0 {
			it.Observed["total_bytes"] = raw(int64(ss.Total))
			it.Observed["used_percent"] = raw(int64(ss.Used) * 100 / int64(ss.Total))
		}
		req.Items = append(req.Items, it)
	}

	// Scheduled jobs: which VMs a job takes, so a VM no job backs up shows
	// before its last backup gets old.
	jobs, jobsErr := c.pve.backupJobs(ctx)
	if jobsErr != nil {
		warns = append(warns, "backup jobs not read: "+jobsErr.Error())
	}

	for _, v := range vms {
		var mine []found
		for _, f := range byVMID[v.vmid] {
			if f.ctime >= v.created { // a reused VMID's older backups belong to another VM
				mine = append(mine, f)
			}
		}
		obs := map[string]json.RawMessage{"backup_count": raw(int64(len(mine)))}
		var keep []string
		if jobsErr != nil {
			keep = backupJobKeys
		} else {
			var entries []map[string]string
			for _, j := range jobs {
				if j.covers(v) {
					entries = append(entries, j.entry())
				}
			}
			obs["backup_scheduled"] = raw(len(entries) > 0)
			if len(entries) > 0 {
				obs["backup_jobs"] = raw(entries)
			}
		}
		edges := []ingest.Edge{}
		if len(mine) > 0 {
			slices.SortFunc(mine, func(a, b found) int { return int(a.ctime - b.ctime) })
			newest := mine[len(mine)-1]
			obs["last_backup_at"] = raw(time.Unix(newest.ctime, 0).UTC().Format(time.RFC3339))
			obs["oldest_backup_at"] = raw(time.Unix(mine[0].ctime, 0).UTC().Format(time.RFC3339))
			verify := newest.verified
			if verify == "" {
				verify = "none"
			}
			obs["last_backup_verify"] = raw(verify)
			if newest.size > 0 {
				obs["last_backup_size_bytes"] = raw(newest.size)
			}
			obs["last_backup_encrypted"] = raw(newest.encrypted)
			for i := len(mine) - 1; i >= 0; i-- {
				if mine[i].verified == "ok" {
					obs["last_verified_backup_at"] = raw(time.Unix(mine[i].ctime, 0).UTC().Format(time.RFC3339))
					break
				}
			}

			storages := map[string][]string{}
			for _, f := range mine {
				if !slices.Contains(storages[f.ref], f.storage) {
					storages[f.ref] = append(storages[f.ref], f.storage)
				}
			}
			for _, ref := range refs {
				if s, ok := storages[ref]; ok {
					slices.Sort(s)
					attrs, _ := json.Marshal(map[string]any{"storages": s})
					edges = append(edges, ingest.Edge{Type: relBackedUpTo, Attributes: attrs,
						To: ingest.Ref{Type: typeBackupDatastore, Identity: map[string]json.RawMessage{"datastore_ref": raw(ref)}}})
				}
			}
		}
		req.Items = append(req.Items, ingest.Item{
			Type: v.item.Type, Name: v.item.Name, Identity: v.item.Identity,
			Observed: obs, Keep: keep, Relationships: edges,
		})
	}
	return req, warns, nil
}
