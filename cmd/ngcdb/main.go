// SPDX-License-Identifier: AGPL-3.0-only

// Command ngcdb is the ngcdb server.
//
//	ngcdb serve                      run migrations, then serve the API and UI (default)
//	ngcdb migrate                    run migrations and exit
//	ngcdb token create -name NAME    create an API token and print it once; with
//	                                 -scopes ingest or enrol, also -source and -types
//	                                 (and -ingest-scope for ingest); with collect
//	                                 (a collector's), report or scan, -source alone
//	ngcdb token list [-all]          list tokens (never their secrets); -all includes revoked ones
//	ngcdb token revoke NAME|ID       revoke a token; it stops working at once
//	ngcdb user list                  list the people who have signed in, and their open sessions
//	ngcdb user disable HANDLE|ID     end a person's sessions and refuse their next sign-in
//	ngcdb user enable HANDLE|ID      let them sign in again
//	ngcdb user sign-out HANDLE|ID    end their sessions; they may sign in again
//	ngcdb version                    print the build's version and commit
//
// Configuration comes from the environment: DATABASE_URL (required),
// NGCDB_LISTEN (default ":8080"), NGCDB_BOOTSTRAP_TOKEN (stored as the
// "admin" token if no token exists yet), NGCDB_STALE_AFTER_RUNS (how many
// consecutive snapshot runs must miss a CI before it goes stale; default 3),
// NGCDB_SOURCE_QUIET_AFTER (how long another source's last report still keeps
// such a CI from going stale; default 36h, 0 forever),
// NGCDB_SCHEMA_DIR (a schema-pack folder the Types page can preview and
// apply; unset turns that off), NGCDB_AGENT_DIR (a folder of ngcdb-agent
// builds hosts may fetch; the image sets it), NGCDB_FAILURE_LEASE (how long a failure
// a monitoring system reported is held unless reported again; default 24h)
// and NGCDB_FAILURE_STORM (new failure reports per minute from one source
// above which a report gets no impact answer; default 60, 0 turns it off).
// Sign-in through an OpenID Connect provider (Entra ID first) is off unless
// NGCDB_OIDC_ISSUER, NGCDB_OIDC_CLIENT_ID, NGCDB_OIDC_CLIENT_SECRET and
// NGCDB_EXTERNAL_URL are all set; NGCDB_SESSION_LENGTH (default 8h) and
// NGCDB_COOKIE_SECURE=false (plain-HTTP localhost only) adjust it.
// The server's metrics are at /metrics (Prometheus text, unauthenticated);
// OTEL_EXPORTER_OTLP_ENDPOINT also pushes traces, metrics and logs over
// OTLP/gRPC (a Zabbix 8 proxy, or an OpenTelemetry Collector), configured
// by OpenTelemetry's own OTEL_* variables (internal/telemetry).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/telemetry"
	"github.com/soupyframe/ngcdb/internal/version"
	"github.com/soupyframe/ngcdb/ui"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(os.Args[1:], log); err != nil {
		fmt.Fprintln(os.Stderr, "ngcdb:", err)
		os.Exit(1)
	}
}

func run(args []string, log *slog.Logger) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if cmd == "version" || cmd == "-version" || cmd == "--version" {
		fmt.Println("ngcdb", version.String())
		return nil
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" && cmd != "help" && cmd != "-h" && cmd != "--help" {
		return errors.New("DATABASE_URL is not set")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "serve":
		return serve(ctx, dsn, log)
	case "migrate":
		return store.MigrateUp(dsn)
	case "token":
		return token(ctx, dsn, args, os.Stdout)
	case "user":
		return user(ctx, dsn, args, os.Stdout)
	case "help", "-h", "--help":
		fmt.Println("usage: ngcdb serve | migrate | token ... | user ... | version\n" + tokenUsage + "\n" + userUsage)
		return nil
	default:
		return fmt.Errorf("unknown command %q (try: serve, migrate, token, user, version)", cmd)
	}
}

func serve(ctx context.Context, dsn string, log *slog.Logger) error {
	staleAfter, err := staleAfterRuns(os.Getenv("NGCDB_STALE_AFTER_RUNS"))
	if err != nil {
		return err
	}
	quietAfter, err := sourceQuietAfter(os.Getenv("NGCDB_SOURCE_QUIET_AFTER"))
	if err != nil {
		return err
	}
	schemaDir, err := dirFromEnv("NGCDB_SCHEMA_DIR", os.Getenv("NGCDB_SCHEMA_DIR"))
	if err != nil {
		return err
	}
	agentDir, err := dirFromEnv("NGCDB_AGENT_DIR", os.Getenv("NGCDB_AGENT_DIR"))
	if err != nil {
		return err
	}
	lease, err := failureLease(os.Getenv("NGCDB_FAILURE_LEASE"))
	if err != nil {
		return err
	}
	storm, err := failureStorm(os.Getenv("NGCDB_FAILURE_STORM"))
	if err != nil {
		return err
	}
	runRetention, err := retention("NGCDB_INGEST_RUN_RETENTION", os.Getenv("NGCDB_INGEST_RUN_RETENTION"), store.DefaultIngestRunRetention)
	if err != nil {
		return err
	}
	observedRetention, err := retention("NGCDB_OBSERVED_CHANGE_RETENTION", os.Getenv("NGCDB_OBSERVED_CHANGE_RETENTION"), store.DefaultObservedChangeRetention)
	if err != nil {
		return err
	}
	limits, err := limitsFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	oidcCfg, err := api.OIDCConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	tel, err := telemetry.Setup(ctx, os.Getenv, log)
	if err != nil {
		return err
	}
	// Flush and stop the exporters. Deferred here for a start-up failure,
	// and again after the store opens so it runs before the pool closes
	// (the last collection reads the pool and the ingest runs).
	stopTelemetry := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tel.Shutdown(ctx); err != nil {
			log.Warn("telemetry shutdown", "err", err)
		}
	}
	defer stopTelemetry()
	log = tel.Logger(log)
	log.Info("starting ngcdb", "version", version.Get().Version, "commit", version.Get().Commit)
	if err := migrateWithRetry(ctx, dsn, log); err != nil {
		return err
	}
	log.Info("ingest settings", "stale_after_runs", staleAfter, "source_quiet_after", quietAfter, "run_retention", runRetention, "observed_change_retention", observedRetention)
	log.Info("token limits", "per_minute", limits.PerMinute, "host_per_minute", limits.HostPerMinute, "host_max_body", limits.HostMaxBody)
	log.Info("telemetry", "metrics", "/metrics", "otlp", tel.Signals.String())
	if oidcCfg != nil {
		log.Info("sign-in on", "issuer", oidcCfg.Issuer, "redirect", oidcCfg.RedirectURL(), "session", oidcCfg.SessionLength)
	}
	if schemaDir != "" {
		log.Info("schema directory", "dir", schemaDir)
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	defer stopTelemetry()
	if err := telemetry.RegisterPool(st.PoolStats); err != nil {
		return err
	}
	if err := telemetry.RegisterIngestAge(st.LastIngestSuccess); err != nil {
		return err
	}

	if boot := os.Getenv("NGCDB_BOOTSTRAP_TOKEN"); boot != "" {
		created, err := st.EnsureBootstrapToken(ctx, boot)
		if err != nil {
			return fmt.Errorf("bootstrap token: %w", err)
		}
		if created {
			log.Info("created bootstrap token", "name", "admin")
		}
	}

	go housekeeping(ctx, st, runRetention, observedRetention, log)

	addr := os.Getenv("NGCDB_LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           ui.With(api.New(st, log, api.WithStaleAfterRuns(staleAfter), api.WithQuietAfter(quietAfter), api.WithSchemaDir(schemaDir), api.WithAgentDir(agentDir), api.WithFailureLease(lease), api.WithFailureStorm(storm), api.WithLimits(limits), api.WithOIDC(oidcCfg), api.WithMetrics(tel.Handler()))), // the UI at /, the API under /api, sign-in under /auth, metrics at /metrics
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", addr)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// dirFromEnv checks a folder setting: empty, or an existing directory.
func dirFromEnv(name, v string) (string, error) {
	if v == "" {
		return "", nil
	}
	info, err := os.Stat(v)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s must be a directory, got %q", name, v)
	}
	return v, nil
}

// staleAfterRuns parses NGCDB_STALE_AFTER_RUNS: a whole number of missed
// snapshot runs, at least 1. Empty means reconcile.DefaultStaleAfterRuns.
func staleAfterRuns(v string) (int, error) {
	if v == "" {
		return reconcile.DefaultStaleAfterRuns, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("NGCDB_STALE_AFTER_RUNS must be a whole number of at least 1, got %q", v)
	}
	return n, nil
}

// sourceQuietAfter parses NGCDB_SOURCE_QUIET_AFTER: hours or days, at least
// an hour, or 0 for a source that stopped sending to count forever. Empty
// means reconcile.DefaultQuietAfter.
func sourceQuietAfter(v string) (time.Duration, error) {
	if v == "" {
		return reconcile.DefaultQuietAfter, nil
	}
	d, ok := store.ParseDuration(v)
	if !ok || d < 0 || (d > 0 && d < time.Hour) {
		return 0, fmt.Errorf("NGCDB_SOURCE_QUIET_AFTER must be a duration of at least 1h (for example 36h or 2d), or 0 to never give up on a source, got %q", v)
	}
	return d, nil
}

// failureLease parses NGCDB_FAILURE_LEASE: a duration of at least a
// minute. Empty means store.DefaultFailureLease.
func failureLease(v string) (time.Duration, error) {
	if v == "" {
		return store.DefaultFailureLease, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Minute {
		return 0, fmt.Errorf("NGCDB_FAILURE_LEASE must be a duration of at least 1m (for example 24h), got %q", v)
	}
	return d, nil
}

// retention parses a retention setting: days ("14d") or a Go duration
// ("336h"), at least an hour; 0 keeps forever. Empty means def.
func retention(name, v string, def time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, ok := store.ParseDuration(v)
	if !ok || (d > 0 && d < time.Hour) {
		return 0, fmt.Errorf("%s must be a duration of at least 1h (for example 14d), or 0 to keep forever, got %q", name, v)
	}
	return d, nil
}

// housekeeping deletes what has outlived its retention (0 keeps it
// forever) a minute after start and then every hour, until ctx ends:
// ingest runs (NGCDB_INGEST_RUN_RETENTION) and change_log rows that only
// record what a collector observed (NGCDB_OBSERVED_CHANGE_RETENTION).
// Every replica may run it: the deletes don't conflict.
func housekeeping(ctx context.Context, st *store.Store, runs, observed time.Duration, log *slog.Logger) {
	if runs <= 0 && observed <= 0 {
		return
	}
	purge := func(what string, keep time.Duration, fn func(context.Context, time.Time) (int64, error)) {
		if keep <= 0 {
			return
		}
		n, err := fn(ctx, time.Now().Add(-keep))
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("purging "+what, "err", err)
		case n > 0:
			log.Info("purged "+what, "deleted", n, "older_than", keep)
		}
	}
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		purge("old ingest runs", runs, st.PurgeIngestRuns)
		purge("old observed changes from change_log", observed, st.PurgeObservedChanges)
	}
}

// failureStorm parses NGCDB_FAILURE_STORM: a whole number of new reports
// per minute from one source, 0 to turn the guard off. Empty means
// store.DefaultFailureStorm.
func failureStorm(v string) (int, error) {
	if v == "" {
		return store.DefaultFailureStorm, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("NGCDB_FAILURE_STORM must be a whole number of reports per minute (0 turns it off), got %q", v)
	}
	return n, nil
}

// limitsFromEnv reads the per-token limits: NGCDB_RATE_LIMIT and
// NGCDB_HOST_RATE_LIMIT (requests a minute, 0 off) and NGCDB_HOST_MAX_BODY
// (MiB, 0 leaves the server-wide cap); unset keeps api.DefaultLimits.
func limitsFromEnv(getenv func(string) string) (api.Limits, error) {
	l := api.DefaultLimits
	for _, v := range []struct {
		name, unit string
		set        func(int)
	}{
		{"NGCDB_RATE_LIMIT", "requests a minute", func(n int) { l.PerMinute = n }},
		{"NGCDB_HOST_RATE_LIMIT", "requests a minute", func(n int) { l.HostPerMinute = n }},
		{"NGCDB_HOST_MAX_BODY", "MiB", func(n int) { l.HostMaxBody = int64(n) << 20 }},
	} {
		s := getenv(v.name)
		if s == "" {
			continue
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 1<<20 {
			return api.Limits{}, fmt.Errorf("%s must be a whole number of %s (0 turns it off), got %q", v.name, v.unit, s)
		}
		v.set(n)
	}
	return l, nil
}

// migrateWithRetry waits for the database to come up (compose starts both at
// once) before applying migrations.
func migrateWithRetry(ctx context.Context, dsn string, log *slog.Logger) error {
	var err error
	for attempt := 1; attempt <= 30; attempt++ {
		if err = store.MigrateUp(dsn); err == nil {
			return nil
		}
		log.Warn("migrate failed, retrying", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return err
}

const tokenUsage = `usage: ngcdb token create -name NAME [-scopes read,write] [-expires DURATION]
       ngcdb token create -name NAME -scopes admin [-expires DURATION]
       ngcdb token create -name NAME -scopes ingest -source SOURCE -ingest-scope K=V[,K=V] -types T[,T] [-expires DURATION]
       ngcdb token create -name NAME -scopes collect -source SOURCE[,SOURCE] [-types T[,T]] [-expires DURATION]
       ngcdb token create -name NAME -scopes enrol -source SOURCE -types T[,T] [-expires DURATION]
       ngcdb token create -name NAME -scopes report -source SOURCE [-expires DURATION]
       ngcdb token create -name NAME -scopes scan -source SOURCE [-expires DURATION]
       ngcdb token list [-all]
       ngcdb token revoke NAME|ID`

// cliActor is the change_log actor for token and user commands, which talk to the
// database directly (there is no API token to name).
var cliActor = store.Actor{Name: "cli", Source: "cli"}

// token runs the token subcommands against the database at dsn, writing
// their output to out.
func token(ctx context.Context, dsn string, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(tokenUsage)
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("token "+sub, flag.ContinueOnError)
	var run func(st *store.Store) error
	switch sub {
	case "create":
		name := fs.String("name", "", "token name (required)")
		scopes := fs.String("scopes", "read,write", "comma-separated scopes: read and write; admin (read, write and managing tokens); or one of collect (a collector), ingest, enrol, report and scan")
		source := fs.String("source", "", "collect, ingest, enrol, report and scan tokens: the only source the token may send or report for (collect: one or more, comma-separated)")
		ingestScope := fs.String("ingest-scope", "", "ingest tokens: the only scope the token may send, as key=value[,key=value]")
		types := fs.String("types", "", "ingest, enrol and collect tokens: the item types the token may send, comma-separated (collect: none means every type)")
		expires := fs.Duration("expires", 0, "expire the token after this long (for example 24h); 0 never expires")
		run = func(st *store.Store) error {
			spec, err := tokenSpec(*name, *scopes, *source, *ingestScope, *types, *expires, time.Now())
			if err != nil {
				return err
			}
			plain, err := st.IssueToken(ctx, cliActor, spec)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, plain)
			return err
		}
	case "list":
		all := fs.Bool("all", false, "include revoked tokens")
		run = func(st *store.Store) error {
			toks, err := st.ListTokens(ctx, *all)
			if err != nil {
				return err
			}
			return printTokens(out, toks, time.Now())
		}
	case "revoke":
		run = func(st *store.Store) error {
			if fs.NArg() != 1 {
				return errors.New("usage: ngcdb token revoke NAME|ID")
			}
			t, err := st.RevokeToken(ctx, cliActor, fs.Arg(0))
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("no active token named or with ID %q (see ngcdb token list)", fs.Arg(0))
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "revoked token %q (%s)\n", t.Name, t.ID)
			return err
		}
	default:
		return errors.New(tokenUsage)
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if sub != "revoke" && fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; %s", fs.Arg(0), tokenUsage)
	}
	if err := store.MigrateUp(dsn); err != nil {
		return err
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	return run(st)
}

// tokenSpec builds a token from the create flags. -source, -ingest-scope
// and -types make a grant; the store checks that it fits the scopes.
func tokenSpec(name, scopes, source, ingestScope, types string, expires time.Duration, now time.Time) (store.TokenSpec, error) {
	spec := store.TokenSpec{Name: name, Scopes: splitList(scopes)}
	if expires < 0 {
		return spec, errors.New("-expires must not be negative")
	}
	if expires > 0 {
		at := now.Add(expires)
		spec.ExpiresAt = &at
	}
	if source == "" && ingestScope == "" && types == "" {
		return spec, nil
	}
	spec.Grant = &store.Grant{Types: splitList(types)}
	if list := splitList(source); len(list) > 0 {
		spec.Grant.Source = list[0]
		if len(list) > 1 {
			spec.Grant.MoreSources = list[1:]
		}
	}
	for _, kv := range splitList(ingestScope) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return spec, fmt.Errorf("-ingest-scope wants key=value pairs, got %q", kv)
		}
		if spec.Grant.Scope == nil {
			spec.Grant.Scope = map[string]string{}
		}
		spec.Grant.Scope[k] = v
	}
	return spec, nil
}

// splitList splits a comma-separated flag value, dropping empty entries.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// grantLabel shows an ingest or enrolment token's grant in one column:
// sources, scope and item types.
func grantLabel(g *store.Grant) string {
	if g == nil {
		return "-"
	}
	parts := []string{strings.Join(g.Sources(), ",")}
	keys := slices.Sorted(maps.Keys(g.Scope))
	for _, k := range keys {
		parts = append(parts, k+"="+g.Scope[k])
	}
	if len(g.Types) == 0 {
		return strings.Join(parts, " ")
	}
	return strings.Join(parts, " ") + " types=" + strings.Join(g.Types, ",")
}

// printTokens writes one row per token: name, scopes, status, created, last
// used, expiry (in UTC) and grant.
func printTokens(out io.Writer, toks []store.TokenInfo, now time.Time) error {
	when := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format("2006-01-02 15:04")
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSCOPES\tSTATUS\tCREATED\tLAST USED\tEXPIRES\tID\tGRANT")
	for _, t := range toks {
		status := "active"
		switch {
		case t.RevokedAt != nil:
			status = "revoked " + when(t.RevokedAt)
		case !t.Active(now):
			status = "expired"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, strings.Join(t.Scopes, ","), status,
			when(&t.CreatedAt), when(t.LastUsedAt), when(t.ExpiresAt), t.ID, grantLabel(t.Grant))
	}
	return tw.Flush()
}
