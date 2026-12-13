// SPDX-License-Identifier: AGPL-3.0-only

// Command collect-proxmox reads Proxmox VE clusters with a read-only API
// token and sends one snapshot per cluster to ngcdb (POST
// /api/ingest/proxmox, scope {"cluster": <name>}). It is a dumb collector:
// it reports each node as a server CI with role
// "hypervisor", QEMU VMs, and "vm runs_on server" edges, and the server does
// all matching.
//
//	collect-proxmox -cluster 'name=pve-a,url=https://pve-a.example.local:8006,token-id=ngcdb@pve!collector'
//
// See README.md for token setup and scheduling.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schedule"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// stringList is a repeatable flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, " ") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// run is main without the process: it returns the exit code.
// 0: every cluster was sent; 1: a cluster failed or the server reported
// failed items; 2: bad usage.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("collect-proxmox", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var clusterSpecs stringList
	fs.Var(&clusterSpecs, "cluster", "cluster spec `name=…,url=…,token-id=…[,domain=…][,insecure][,ca-file=…][,secret-file=…]` (repeatable; also PVE_CLUSTERS, ';'-separated)")
	ngcdbURL := fs.String("ngcdb-url", getenv("NGCDB_URL"), "ngcdb base URL (env NGCDB_URL)")
	tokenFile := fs.String("ngcdb-token-file", "", "file holding the ngcdb API token (default: env NGCDB_TOKEN)")
	source := fs.String("source", "proxmox", "ingest source name")
	backupSource := fs.String("backup-source", "proxmox-backup", "ingest source name for backups from Proxmox Backup Server storages (empty: don't collect backups)")
	concurrency := fs.Int("concurrency", 8, "parallel per-VM API calls per cluster")
	timeout := fs.Duration("timeout", 30*time.Second, "timeout per HTTP request")
	dryRun := fs.Bool("dry-run", false, "print the ingest requests as JSON instead of sending them")
	verbose := fs.Bool("v", false, "log warnings for every VM, not just a count")
	every := fs.Duration("every", 0, "run again this often, timed from each run's start, until stopped (at least 1m; a failed run is tried again sooner); 0 runs once")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	usage := func(msg string, a ...any) int {
		fmt.Fprintf(stderr, "collect-proxmox: "+msg+"\n", a...)
		return 2
	}
	if fs.NArg() > 0 {
		return usage("unexpected arguments: %v", fs.Args())
	}

	if *every != 0 && (*every < schedule.MinEvery || *dryRun) {
		return usage("-every must be at least %s, and can't go with -dry-run", schedule.MinEvery)
	}
	if len(clusterSpecs) == 0 {
		clusterSpecs = splitClusterSpecs(getenv("PVE_CLUSTERS"))
	}
	if len(clusterSpecs) == 0 {
		return usage("no clusters: pass -cluster or set PVE_CLUSTERS")
	}
	var clusters []clusterConfig
	seen := map[string]bool{}
	for _, spec := range clusterSpecs {
		c, err := parseCluster(spec, getenv)
		if err != nil {
			return usage("%v", err)
		}
		if seen[c.Name] {
			return usage("cluster %s listed twice", c.Name)
		}
		seen[c.Name] = true
		clusters = append(clusters, c)
	}

	var push, pushBackups *ingest.Client
	if !*dryRun {
		token := getenv("NGCDB_TOKEN")
		if *tokenFile != "" {
			b, err := os.ReadFile(*tokenFile)
			if err != nil {
				return usage("%v", err)
			}
			token = string(b)
		}
		token = strings.TrimSpace(token)
		if *ngcdbURL == "" || token == "" {
			return usage("set -ngcdb-url (or NGCDB_URL) and NGCDB_TOKEN (or -ngcdb-token-file), or use -dry-run")
		}
		push = &ingest.Client{BaseURL: *ngcdbURL, Token: token, Source: *source, UserAgent: "ngcdb-collect-proxmox",
			HTTPClient: &http.Client{Timeout: max(*timeout, 2*time.Minute)}}
		backups := *push
		backups.Source = *backupSource
		pushBackups = &backups
	}

	o := once{log: log, clusters: clusters, push: push, pushBackups: pushBackups, backupSource: *backupSource,
		concurrency: *concurrency, timeout: *timeout, dryRun: *dryRun, verbose: *verbose, stdout: stdout}
	if *every == 0 {
		return o.run(ctx)
	}
	return schedule.Loop(ctx, *every, log, func() int { return o.run(ctx) })
}

// once is one run over every cluster, as the flags set it up.
type once struct {
	log               *slog.Logger
	clusters          []clusterConfig
	push, pushBackups *ingest.Client
	backupSource      string
	concurrency       int
	timeout           time.Duration
	dryRun, verbose   bool
	stdout            io.Writer
}

// run collects and sends every cluster; it returns the exit code.
func (o once) run(ctx context.Context) int {
	log := o.log
	failed := false
	for _, c := range o.clusters {
		l := log.With("cluster", c.Name)
		hc, err := c.httpClient(o.timeout)
		if err != nil {
			l.Error("config", "err", err)
			failed = true
			continue
		}
		col := &collector{cfg: c, pve: newPVEClient(c, hc), concurrency: o.concurrency, backups: o.backupSource != ""}
		start := time.Now()
		res, err := col.collect(ctx)
		if err != nil {
			l.Error("collect failed; nothing sent for this cluster", "err", err)
			failed = true
			continue
		}
		if o.verbose || len(res.Warnings) <= 5 {
			for _, w := range res.Warnings {
				l.Warn(w)
			}
		} else {
			for _, w := range res.Warnings[:5] {
				l.Warn(w)
			}
			l.Warn("more warnings not shown; use -v", "count", len(res.Warnings)-5)
		}
		if res.Degraded {
			l.Warn("some VMs could not be read: sending a delta, so nothing is marked stale this run")
		}
		if col.backups && res.Backups == nil {
			// A backup storage could not be read (the warning says which):
			// the backup values from the last run stay.
			failed = true
		}
		if o.dryRun {
			enc := json.NewEncoder(o.stdout)
			enc.SetIndent("", "  ")
			for _, req := range []*ingest.Request{&res.Request, res.Backups} {
				if req == nil {
					continue
				}
				if err := enc.Encode(req); err != nil {
					l.Error("write", "err", err)
					failed = true
				}
			}
			continue
		}
		if !send(ctx, l, o.push, res.Request, start) {
			failed = true
			continue // backups name the VMs the main request reports
		}
		if res.Backups != nil && !send(ctx, l.With("source", o.backupSource), o.pushBackups, *res.Backups, start) {
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// send posts one request and logs the outcome; false means it failed or
// the server rejected an item or edge.
func send(ctx context.Context, l *slog.Logger, c *ingest.Client, req ingest.Request, start time.Time) bool {
	resp, err := c.Send(ctx, req)
	if err != nil {
		l.Error("send failed", "err", err)
		return false
	}
	if dropped := withoutKeys(&req, resp, newerKeys...); len(dropped) > 0 {
		// A server whose types predate these attributes rejects the items
		// that carry them: send the rest rather than nothing.
		l.Warn("the server's types do not accept some attributes; sent without them (apply the updated schema pack)",
			"attributes", strings.Join(dropped, ", "))
		if resp, err = c.Send(ctx, req); err != nil {
			l.Error("send failed", "err", err)
			return false
		}
	}
	k := resp.Counts
	l.Info("sent", "mode", req.Mode, "items", k.Received, "created", k.Created, "updated", k.Updated,
		"unchanged", k.Unchanged, "failed", k.Failed, "stale", k.Stale, "revived", k.Revived,
		"edges_created", k.RelationshipsCreated, "edges_deleted", k.RelationshipsDeleted,
		"run_id", resp.RunID, "took", time.Since(start).Round(time.Millisecond))
	for _, e := range resp.Errors {
		item := req.Items[e.Index]
		l.Error("item rejected", "type", item.Type, "name", item.Name, "edge", e.Edge, "err", e.Error, "details", e.Details)
	}
	return k.Failed == 0 && len(resp.Errors) == 0
}

// newerKeys are attributes newer than the first schema pack the collector
// ran against: a server without them gets the rest.
var newerKeys = []string{"gpus", "gpu_passthrough",
	"backup_jobs", "backup_scheduled", "last_backup_size_bytes", "last_backup_encrypted", "last_verified_backup_at",
	"total_bytes", "used_percent"}

// withoutKeys removes, from every item the server rejected for one of
// keys (its type has no such attribute, or an older definition of it),
// that key, and returns the keys removed. The items are copied first: the
// request's maps may be shared with the backup request.
func withoutKeys(req *ingest.Request, resp ingest.Response, keys ...string) []string {
	items := slices.Clone(req.Items)
	seen := map[string]bool{}
	var dropped []string
	for _, e := range resp.Errors {
		if e.Edge != nil || e.Index < 0 || e.Index >= len(items) {
			continue
		}
		for _, d := range e.Details {
			for _, k := range keys {
				it := &items[e.Index]
				if _, ok := it.Observed[k]; !ok || !strings.HasPrefix(d, k+": ") {
					continue
				}
				it.Observed = maps.Clone(it.Observed)
				delete(it.Observed, k)
				it.Keep = slices.DeleteFunc(slices.Clone(it.Keep), func(x string) bool { return x == k })
				if !seen[k] {
					seen[k] = true
					dropped = append(dropped, k)
				}
			}
		}
	}
	if len(dropped) > 0 {
		req.Items = items
	}
	return dropped
}
