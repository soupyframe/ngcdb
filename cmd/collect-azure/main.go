// SPDX-License-Identifier: AGPL-3.0-only

// Command collect-azure reads Azure through Resource Graph with a
// read-only service principal and sends one snapshot per subscription to
// ngcdb (POST /api/ingest/azure, scope {"subscription": <id>}):
// VMs, App Service sites and plans, AKS clusters and storage
// accounts, each identified by its ARM resource ID, with "site runs_on
// plan" edges and, with -app-settings, "function app depends_on storage
// account".
//
//	AZURE_TENANT_ID=… AZURE_CLIENT_ID=… AZURE_CLIENT_SECRET=… collect-azure -dry-run
//
// See README.md for the role to grant and scheduling.
package main

import (
	"bufio"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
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

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// envKeys are the variables an -env-file may set.
var envKeys = []string{"AZURE_TENANT_ID", "AZURE_CLIENT_ID", "AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH", "NGCDB_URL", "NGCDB_TOKEN"}

// run is main without the process: it returns the exit code.
// 0: every subscription was sent; 1: a subscription failed, was read only
// in part, or the server rejected items; 2: bad usage.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("collect-azure", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "file of KEY=VALUE lines setting "+strings.Join(envKeys, ", ")+" (the environment wins)")
	var subFlags stringList
	fs.Var(&subFlags, "subscription", "collect only this subscription `ID` (repeatable; default: every subscription the principal sees)")
	loginURL := fs.String("login-url", "https://login.microsoftonline.com", "Microsoft Entra ID authority (another cloud's for sovereign clouds)")
	armURL := fs.String("arm-url", "https://management.azure.com", "Azure Resource Manager endpoint")
	ngcdbURL := fs.String("ngcdb-url", "", "ngcdb base URL (env NGCDB_URL)")
	tokenFile := fs.String("ngcdb-token-file", "", "file holding the ngcdb API token (default: env NGCDB_TOKEN)")
	source := fs.String("source", "azure", "ingest source name")
	appSettings := fs.Bool("app-settings", false, "read function apps' app settings for their storage account (needs Microsoft.Web/sites/config/list/action; see README)")
	concurrency := fs.Int("concurrency", 8, "parallel app settings and Cosmos DB calls")
	entra := fs.Bool("entra", false, "also read the tenant's app registrations and service principals from Microsoft Graph (needs Application.Read.All; see README)")
	graphURL := fs.String("graph-url", "https://graph.microsoft.com", "Microsoft Graph endpoint (with -entra)")
	var entraPrefixes stringList
	fs.Var(&entraPrefixes, "entra-prefix", "with -entra, only app registrations whose name starts with this `PREFIX` (repeatable; ignoring case)")
	timeout := fs.Duration("timeout", time.Minute, "timeout per HTTP request")
	dryRun := fs.Bool("dry-run", false, "print the ingest requests as JSON instead of sending them")
	every := fs.Duration("every", 0, "run again this often, timed from each run's start, until stopped (at least 1m; a failed run is tried again sooner); 0 runs once")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	usage := func(msg string, a ...any) int {
		fmt.Fprintf(stderr, "collect-azure: "+msg+"\n", a...)
		return 2
	}
	if fs.NArg() > 0 {
		return usage("unexpected arguments: %v", fs.Args())
	}
	if *every != 0 && (*every < schedule.MinEvery || *dryRun) {
		return usage("-every must be at least %s, and can't go with -dry-run", schedule.MinEvery)
	}
	if *envFile != "" {
		vars, err := readEnvFile(*envFile)
		if err != nil {
			return usage("%v", err)
		}
		base := getenv
		getenv = func(k string) string {
			if v := base(k); v != "" {
				return v
			}
			return vars[k]
		}
	}
	if *ngcdbURL == "" {
		*ngcdbURL = getenv("NGCDB_URL")
	}

	cred, err := newCredential(getenv, *loginURL, *armURL, *timeout)
	if err != nil {
		return usage("%v", err)
	}
	if len(entraPrefixes) > 0 && !*entra {
		return usage("-entra-prefix needs -entra")
	}
	var ent *entraCollector
	if *entra {
		if !guidPattern.MatchString(cred.Tenant) {
			return usage("-entra needs AZURE_TENANT_ID as the tenant's ID (a GUID), the snapshot's scope")
		}
		// The same principal, with a token for Microsoft Graph.
		gcred, err := newCredential(getenv, *loginURL, *graphURL, *timeout)
		if err != nil {
			return usage("%v", err)
		}
		ent = &entraCollector{tenant: strings.ToLower(cred.Tenant), prefixes: entraPrefixes, now: time.Now,
			graph: &armClient{BaseURL: *graphURL, Creds: gcred, HTTP: &http.Client{Timeout: *timeout},
				// $count with $filter on servicePrincipals is an advanced query.
				Headers: map[string]string{"ConsistencyLevel": "eventual"}}}
	}
	var want []string
	for _, s := range subFlags {
		if !guidPattern.MatchString(s) {
			return usage("-subscription %q is not a subscription ID", s)
		}
		want = append(want, strings.ToLower(s))
	}

	var push *ingest.Client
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
		push = &ingest.Client{BaseURL: *ngcdbURL, Token: token, Source: *source, UserAgent: "ngcdb-collect-azure",
			HTTPClient: &http.Client{Timeout: max(*timeout, 2*time.Minute)}}
	}

	arm := &armClient{BaseURL: *armURL, Creds: cred, HTTP: &http.Client{Timeout: *timeout}}
	cycle := func() int {
		return collectOnce(ctx, log, arm, ent, push, want, *appSettings, *concurrency, *dryRun, stdout)
	}
	if *every == 0 {
		return cycle()
	}
	return schedule.Loop(ctx, *every, log, cycle)
}

// collectOnce reads every subscription (or those in want) and sends each
// one's request, or prints it for a dry run; it returns the exit code.
func collectOnce(ctx context.Context, log *slog.Logger, arm *armClient, ent *entraCollector, push *ingest.Client, want []string,
	appSettings bool, concurrency int, dryRun bool, stdout io.Writer) int {
	start := time.Now()
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	failed := !collectSubscriptions(ctx, log, arm, push, want, appSettings, concurrency, dryRun, enc, start)
	if ent != nil {
		l := log.With("tenant", ent.tenant)
		req, err := ent.collect(ctx)
		switch {
		case err != nil:
			l.Error("entra: nothing sent", "err", err)
			failed = true
		case dryRun:
			if err := enc.Encode(req); err != nil {
				l.Error("write", "err", err)
				failed = true
			}
		case !send(ctx, l, push, req, start):
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// collectSubscriptions reads every subscription (or those in want) and
// sends each one's request; false if any failed.
func collectSubscriptions(ctx context.Context, log *slog.Logger, arm *armClient, push *ingest.Client, want []string,
	appSettings bool, concurrency int, dryRun bool, enc *json.Encoder, start time.Time) bool {
	subs, err := arm.subscriptions(ctx)
	if err != nil {
		log.Error("nothing sent", "err", err)
		return false
	}
	failed := false
	if len(want) > 0 {
		var picked []subscription
		for _, id := range want {
			i := slices.IndexFunc(subs, func(s subscription) bool { return s.ID == id })
			if i < 0 {
				log.Error("subscription not visible to the principal (no role on it?)", "subscription", id)
				failed = true
				continue
			}
			picked = append(picked, subs[i])
		}
		subs = picked
	}
	if len(subs) == 0 {
		log.Error("no subscriptions to collect: give the principal Reader on them")
		return false
	}

	col := &collector{arm: arm, appSettings: appSettings, concurrency: concurrency}
	results, err := col.collect(ctx, subs)
	if err != nil {
		log.Error("collect failed; nothing sent", "err", err)
		return false
	}
	for _, res := range results {
		l := log.With("subscription", res.Sub.ID, "name", res.Sub.Name)
		for _, w := range res.Warnings {
			l.Warn(w)
		}
		if res.Degraded {
			l.Warn("some app settings could not be read: sending a delta, so nothing is marked stale this run")
			failed = true
		}
		if dryRun {
			if err := enc.Encode(res.Request); err != nil {
				l.Error("write", "err", err)
				failed = true
			}
			if err := enc.Encode(res.Prefixes); err != nil {
				l.Error("write", "err", err)
				failed = true
			}
			continue
		}
		if !send(ctx, l, push, res.Request, start) {
			failed = true
		}
		// The VNets were read in full even when the CIs were not, so their
		// prefixes are sent either way.
		if !putPrefixes(ctx, l, push, res.Prefixes) {
			failed = true
		}
	}
	return !failed
}

// newCredential builds the service principal's credential from the
// environment: a tenant, a client ID and a secret or a certificate.
func newCredential(getenv func(string) string, loginURL, armURL string, timeout time.Duration) (*credential, error) {
	tenant := strings.TrimSpace(getenv("AZURE_TENANT_ID"))
	clientID := strings.TrimSpace(getenv("AZURE_CLIENT_ID"))
	secret := strings.TrimSpace(getenv("AZURE_CLIENT_SECRET"))
	certPath := strings.TrimSpace(getenv("AZURE_CLIENT_CERTIFICATE_PATH"))
	if tenant == "" || clientID == "" {
		return nil, fmt.Errorf("set AZURE_TENANT_ID and AZURE_CLIENT_ID (or -env-file)")
	}
	if !guidPattern.MatchString(clientID) {
		return nil, fmt.Errorf("AZURE_CLIENT_ID must be the application (client) ID, a GUID")
	}
	if (secret == "") == (certPath == "") {
		return nil, fmt.Errorf("set one of AZURE_CLIENT_SECRET and AZURE_CLIENT_CERTIFICATE_PATH")
	}
	c := &credential{LoginURL: loginURL, Tenant: tenant, ClientID: clientID, Secret: secret,
		Scope: strings.TrimRight(armURL, "/") + "/.default", HTTP: &http.Client{Timeout: timeout}}
	if certPath != "" {
		var cert *x509.Certificate
		var key *rsa.PrivateKey
		var err error
		if cert, key, err = loadCertificate(certPath); err != nil {
			return nil, err
		}
		c.Cert, c.Key = cert, key
	}
	return c, nil
}

// readEnvFile reads KEY=VALUE lines (blank lines and # comments skipped,
// an optional "export ", values optionally quoted). Only envKeys are
// accepted, so a typo is an error rather than a silently missing value.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !slices.Contains(envKeys, k) {
			return nil, fmt.Errorf("%s:%d: want one of %s as KEY=VALUE", path, n, strings.Join(envKeys, ", "))
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out, sc.Err()
}

// send posts one request and logs the outcome; false means it failed or
// the server rejected an item or edge.
func send(ctx context.Context, l *slog.Logger, c *ingest.Client, req ingest.Request, start time.Time) bool {
	resp, err := c.Send(ctx, req)
	if err != nil {
		l.Error("send failed", "err", err)
		return false
	}
	k := resp.Counts
	l.Info("sent", "mode", req.Mode, "items", k.Received, "created", k.Created, "updated", k.Updated,
		"unchanged", k.Unchanged, "failed", k.Failed, "stale", k.Stale, "revived", k.Revived,
		"edges_created", k.RelationshipsCreated, "edges_deleted", k.RelationshipsDeleted,
		"edges_unresolved", k.RelationshipsUnresolved,
		"run_id", resp.RunID, "took", time.Since(start).Round(time.Millisecond))
	for _, e := range resp.Errors {
		item := req.Items[e.Index]
		l.Error("item rejected", "type", item.Type, "name", item.Name, "edge", e.Edge, "err", e.Error, "details", e.Details)
	}
	return resp.OK()
}
