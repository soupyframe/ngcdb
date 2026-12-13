// SPDX-License-Identifier: AGPL-3.0-only

// Command ngcdb-agent is ngcdb's collector on every host. It
// reads the host's identity, facts and installed packages and sends them
// as one ingest snapshot (scope {"host": <host>}) with the host's own
// ingest token, which can write nothing else.
//
//	NGCDB_ENROL_TOKEN=<enrolment token> ngcdb-agent enrol -url https://ngcdb.example.local
//	ngcdb-agent run              send a snapshot now and every interval (a service)
//	ngcdb-agent run -once        send one snapshot and exit
//	ngcdb-agent show             print the snapshot it would send, without sending
//	ngcdb-agent scan -prefix P   sweep a prefix now and print what responds
//
// enrol writes the config file (default /etc/ngcdb-agent/agent.json, on
// Windows %ProgramData%\ngcdb-agent\agent.json, or -config, or
// NGCDB_AGENT_CONFIG), which holds the host's token. On Windows,
// "ngcdb-agent service install" then runs it as a service. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/version"
)

func main() {
	if ok, code := runAsService(); ok {
		os.Exit(code)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	env := agentEnv{gather: gatherHost, getenv: os.Getenv, stdout: os.Stdout, stderr: os.Stderr, now: time.Now, sweep: sweepHost}
	if err := run(ctx, os.Args[1:], env); err != nil {
		fmt.Fprintln(os.Stderr, "ngcdb-agent:", err)
		os.Exit(1)
	}
}

// agentEnv is what the commands need from the outside, so tests can fake
// the host.
type agentEnv struct {
	gather func(context.Context) (hostFacts, error)
	getenv func(string) string
	stdout io.Writer
	stderr io.Writer
	now    func() time.Time
	// sweep pings a prefix and reads the ARP table (the network sweep);
	// nil turns the sweep off.
	sweep func(context.Context, netip.Prefix) ([]sighting, error)
}

const usage = `usage:
  NGCDB_ENROL_TOKEN=<token> ngcdb-agent enrol -url URL [-host HOST] [-type vm|server] [-config FILE] [-force]
  ngcdb-agent run [-once] [-config FILE]
  ngcdb-agent show [-config FILE]
  ngcdb-agent scan -prefix CIDR    (sweep a prefix now and print what responds; sends nothing)
  ngcdb-agent service install [-config FILE] | uninstall    (Windows)
  ngcdb-agent version`

func run(ctx context.Context, args []string, env agentEnv) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(env.stderr)
	configPath := fs.String("config", defaultConfigPath(env.getenv), "agent config file (holds the host's token)")
	switch cmd {
	case "enrol":
		baseURL := fs.String("url", "", "ngcdb server URL (required)")
		host := fs.String("host", "", "this host's agent ID (default: its FQDN, else its name)")
		typ := fs.String("type", "", "report the host as this CI type instead of detecting vm or server")
		force := fs.Bool("force", false, "replace an existing config file")
		if err := fs.Parse(args); err != nil {
			return err
		}
		return enrol(ctx, env, *configPath, *baseURL, *host, *typ, *force)
	case "run":
		once := fs.Bool("once", false, "send one snapshot and exit")
		if err := fs.Parse(args); err != nil {
			return err
		}
		cfg, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		log := slog.New(slog.NewTextHandler(env.stderr, nil))
		if *once {
			return sendOnce(ctx, env, cfg, log)
		}
		return loop(ctx, env, cfg, log)
	case "show":
		if err := fs.Parse(args); err != nil {
			return err
		}
		cfg, err := loadConfig(*configPath)
		if errors.Is(err, os.ErrNotExist) {
			cfg, err = config{}, nil // not enrolled yet: show what would be sent
		}
		if err != nil {
			return err
		}
		req, engineErr, err := snapshot(ctx, env, cfg, false)
		if err != nil {
			return err
		}
		if engineErr != nil {
			fmt.Fprintln(env.stderr, "containers not read:", engineErr)
		}
		enc := json.NewEncoder(env.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(req)
	case "scan":
		prefix := fs.String("prefix", "", "IPv4 prefix to sweep, at most a /16 (required)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if env.sweep == nil {
			return errors.New("the network sweep is not available")
		}
		return scanCommand(ctx, env, *prefix)
	case "service":
		return serviceCommand(args, env, defaultConfigPath(env.getenv))
	case "version":
		_, err := fmt.Fprintf(env.stdout, "ngcdb-agent %s (%s/%s)\n", version.String(), runtime.GOOS, runtime.GOARCH)
		return err
	default:
		return errors.New(usage)
	}
}

// config is the agent's config file, written by enrol.
type config struct {
	URL    string `json:"url"`
	Host   string `json:"host"`
	Token  string `json:"token"`
	Source string `json:"source"`
	// Type, if set, is the CI type to report instead of vm or server.
	Type string `json:"type,omitempty"`
	// Interval between snapshots (Go duration); default 10m.
	Interval string `json:"interval,omitempty"`
	// State is where the agent keeps its connection window; default
	// /var/lib/ngcdb-agent/state.json.
	State string `json:"state,omitempty"`
	// Window is how long a connection counts after it was last seen (Go
	// duration); default 24h.
	Window string `json:"window,omitempty"`
	// IncludePublic also reports connections to internet addresses.
	IncludePublic bool `json:"include_public,omitempty"`
	// ApplicationType is the CI type an endpoint is exposed_by, named like
	// its process; default application, "none" sends no exposed_by edges.
	ApplicationType string `json:"application_type,omitempty"`
	// ServicesInclude and ServicesExclude are globs of service names
	// (a systemd unit with or without ".service"): include reports a
	// service the agent takes for the operating system's (Linux),
	// exclude leaves one out.
	ServicesInclude []string `json:"services_include,omitempty"`
	ServicesExclude []string `json:"services_exclude,omitempty"`
	// ContainersExclude are globs of container names or Compose service
	// names to leave out.
	ContainersExclude []string `json:"containers_exclude,omitempty"`
	// ScanInterval is how often a prefix this host scans is swept (Go
	// duration, at least 10m; default 1h); "off" never sweeps, whatever
	// the server assigns.
	ScanInterval string `json:"scan_interval,omitempty"`
}

// applicationType is the type endpoints are exposed_by, or "" for none.
func (c config) applicationType() string {
	switch c.ApplicationType {
	case "":
		return "application"
	case "none":
		return ""
	}
	return c.ApplicationType
}

func (c config) window() (time.Duration, error) {
	if c.Window == "" {
		return defaultWindow, nil
	}
	d, err := time.ParseDuration(c.Window)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("window %q must be a duration such as 24h", c.Window)
	}
	return d, nil
}

func (c config) statePath() string {
	if c.State != "" {
		return c.State
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("ProgramData"), "ngcdb-agent", "state.json")
	}
	return "/var/lib/ngcdb-agent/state.json"
}

// defaultInterval is how often a running agent sends a snapshot.
const defaultInterval = 10 * time.Minute

func (c config) interval() (time.Duration, error) {
	if c.Interval == "" {
		return defaultInterval, nil
	}
	d, err := time.ParseDuration(c.Interval)
	if err != nil || d < time.Minute {
		return 0, fmt.Errorf("interval %q must be a duration of at least 1m", c.Interval)
	}
	return d, nil
}

func defaultConfigPath(getenv func(string) string) string {
	if p := getenv("NGCDB_AGENT_CONFIG"); p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(getenv("ProgramData"), "ngcdb-agent", "agent.json")
	}
	return "/etc/ngcdb-agent/agent.json"
}

func loadConfig(path string) (config, error) {
	var c config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("read config (enrol first?): %w", err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.URL == "" || c.Host == "" || c.Token == "" || c.Source == "" {
		return c, fmt.Errorf("%s: url, host, token and source are required", path)
	}
	if _, err := c.interval(); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := c.window(); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	for _, g := range c.ContainersExclude {
		if _, err := pathpkg.Match(g, ""); err != nil {
			return c, fmt.Errorf("%s: container glob %q: %w", path, g, err)
		}
	}
	for _, g := range append(slices.Clone(c.ServicesInclude), c.ServicesExclude...) {
		if _, err := pathpkg.Match(g, ""); err != nil {
			return c, fmt.Errorf("%s: service glob %q: %w", path, g, err)
		}
	}
	return c, nil
}

// saveConfig writes the config readable by its owner only, since it holds
// the token.
func saveConfig(path string, c config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := restrictFile(tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("restrict access to %s: %w", tmp, err)
	}
	return os.Rename(tmp, path)
}

// enrol trades the enrolment token in NGCDB_ENROL_TOKEN for this host's
// ingest token and writes the config file.
func enrol(ctx context.Context, env agentEnv, path, baseURL, host, typ string, force bool) error {
	if baseURL == "" {
		return errors.New("enrol needs -url")
	}
	secret := env.getenv("NGCDB_ENROL_TOKEN")
	if secret == "" {
		return errors.New("set NGCDB_ENROL_TOKEN to an enrolment token (ngcdb token create -scopes enrol ...)")
	}
	if _, err := os.Stat(path); err == nil && !force {
		return fmt.Errorf("%s exists: this host is enrolled already (-force replaces it)", path)
	}
	if host == "" {
		f, err := env.gather(ctx)
		if err != nil {
			return fmt.Errorf("read host name (or pass -host): %w", err)
		}
		host = strings.ToLower(f.FQDN)
		if host == "" {
			host = f.Hostname
		}
	}
	c := &ingest.Client{BaseURL: baseURL, Token: secret, UserAgent: userAgent()}
	e, err := c.Enrol(ctx, host)
	if err != nil {
		return err
	}
	cfg := config{URL: baseURL, Host: host, Token: e.Token, Source: e.Grant.Source, Type: typ}
	if err := saveConfig(path, cfg); err != nil {
		return fmt.Errorf("enrolled as %q but could not save the token (revoke it and enrol again): %w", e.Name, err)
	}
	_, err = fmt.Fprintf(env.stdout, "enrolled %q as token %q (source %s, types %s); config in %s\n",
		host, e.Name, e.Grant.Source, strings.Join(e.Grant.Types, ","), path)
	return err
}

func userAgent() string { return "ngcdb-agent/" + version.Get().Version }

// snapshot builds this host's ingest request: the host, its endpoints and
// its connections within the window. With remember set it saves the
// window; show leaves it alone. engineErr is why the host's containers
// could not be read. An engine that is down runs none, so the snapshot has
// none; one that could not be read may run any, so the request is a delta,
// which marks nothing stale.
func snapshot(ctx context.Context, env agentEnv, cfg config, remember bool) (req ingest.Request, engineErr, err error) {
	f, err := env.gather(ctx)
	if err != nil {
		return ingest.Request{}, nil, err
	}
	host := cfg.Host
	if host == "" {
		host = strings.ToLower(f.FQDN)
	}
	f.Services = filterServices(f.Services, cfg.ServicesInclude, cfg.ServicesExclude)
	item := buildItem(f, cfg.Type)
	items := []ingest.Item{item}
	if f.TCPRead {
		window, err := cfg.window()
		if err != nil {
			return ingest.Request{}, nil, err
		}
		now := env.now()
		listen, seen, seenIn := splitSockets(f.TCP, now)
		state, err := loadState(cfg.statePath())
		if err != nil {
			return ingest.Request{}, nil, fmt.Errorf("read state: %w", err)
		}
		state.Connections = mergeWindow(state.Connections, seen, now, window)
		state.Inbound = mergeWindow(state.Inbound, seenIn, now, window)
		if remember {
			if err := saveState(cfg.statePath(), state); err != nil {
				return ingest.Request{}, nil, fmt.Errorf("save state: %w", err)
			}
		}
		items = append(items, socketItems(&items[0], f, listen, state.Connections, state.Inbound, cfg.IncludePublic, cfg.applicationType())...)
	}
	placementEdges(&items[0], f, cfg.applicationType())
	items = append(items, containerItems(items[0], f, cfg.ContainersExclude)...)
	items = append(items, controllerItem(items[0], f)...)
	mode := ingest.ModeSnapshot
	if f.EngineErr != nil && !errors.Is(f.EngineErr, errEngineDown) {
		mode = ingest.ModeDelta
	}
	return ingest.Request{Mode: mode, Scope: map[string]string{"host": host}, Items: items}, f.EngineErr, nil
}

// sendOnce gathers and sends one snapshot. A response with failed items
// is an error too, after logging them.
func sendOnce(ctx context.Context, env agentEnv, cfg config, log *slog.Logger) error {
	req, engineErr, err := snapshot(ctx, env, cfg, true)
	if err != nil {
		return fmt.Errorf("read host: %w", err)
	}
	if engineErr != nil {
		log.Warn("the host's containers could not be read; sent without them", "mode", req.Mode, "error", engineErr)
	}
	c := &ingest.Client{BaseURL: cfg.URL, Token: cfg.Token, Source: cfg.Source, UserAgent: userAgent()}
	resp, err := c.Send(ctx, req)
	if oldServer(err) && withoutPlacement(&req) {
		log.Warn("the server predates edges into a host; sent without the applications deployed on it (upgrade the server)")
		resp, err = c.Send(ctx, req)
	}
	var ae *ingest.APIError
	if errors.As(err, &ae) && ae.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("the server refused this host's token (revoked? enrol again): %w", err)
	}
	// A token enrolled before containers or controllers has no such type
	// in its grant: drop the newest first, and send the rest.
	for i := len(optionalTypes) - 1; i >= 0 && errors.As(err, &ae) && ae.StatusCode == http.StatusForbidden; i-- {
		if len(withoutTypes(&req, optionalTypes[i])) > 0 {
			log.Warn("this host's token may not send this type; sent without it (enrol the host again with it)", "type", optionalTypes[i])
			resp, err = c.Send(ctx, req)
		}
	}
	if err != nil {
		return err
	}
	if missing := unknownTypes(req, resp, optionalTypes...); len(missing) > 0 {
		log.Warn("the server lacks some CI types; sent without them (apply the updated schema pack)",
			"types", strings.Join(missing, ", "))
		withoutTypes(&req, missing...)
		if resp, err = c.Send(ctx, req); err != nil {
			return err
		}
	}
	if dropped := withoutKeys(&req, resp, "services", "gpus"); len(dropped) > 0 {
		// A server whose host types predate an attribute (services, gpus)
		// rejects the host item for it: send the rest rather than nothing.
		log.Warn("the server's host type does not accept some of this agent's attributes; sent without them (apply the updated schema pack)",
			"attributes", strings.Join(dropped, ", "))
		if resp, err = c.Send(ctx, req); err != nil {
			return err
		}
	}
	k := resp.Counts
	log.Info("sent snapshot", "run", resp.RunID, "created", k.Created, "updated", k.Updated,
		"unchanged", k.Unchanged, "skipped", k.Skipped, "packages_added", k.PackagesAdded, "packages_removed", k.PackagesRemoved,
		"edges_created", k.RelationshipsCreated, "edges_deleted", k.RelationshipsDeleted, "unknown_dependencies", k.RelationshipsUnresolved)
	for _, e := range resp.Errors {
		log.Error("ngcdb rejected part of the snapshot", "error", e.Error, "details", strings.Join(e.Details, "; "))
	}
	for _, u := range resp.Unresolved {
		log.Info("unknown dependency", "relationship", u.Relationship, "address", u.Address, "port", string(u.Match["port"]), "reason", u.Reason)
	}
	if !resp.OK() {
		return errors.New("some of the snapshot was rejected")
	}
	return nil
}

// withoutKeys removes from the host item each of keys the server rejected
// it for (its type has no such attribute, or an older definition of it
// without keys this agent sends) and returns those removed.
func withoutKeys(req *ingest.Request, resp ingest.Response, keys ...string) []string {
	if len(req.Items) == 0 {
		return nil
	}
	item := &req.Items[0]
	var dropped []string
	for _, e := range resp.Errors {
		if e.Index != 0 || e.Edge != nil {
			continue
		}
		for _, d := range e.Details {
			for _, k := range keys {
				if item.Observed[k] != nil && strings.HasPrefix(d, k+": ") {
					delete(item.Observed, k)
					item.Keep = slices.DeleteFunc(item.Keep, func(x string) bool { return x == k })
					dropped = append(dropped, k)
				}
			}
		}
	}
	return dropped
}

// loop sends a snapshot now and then every interval (with up to 10%
// jitter, so a fleet started together spreads out) until ctx ends. A
// failed send is logged and tried again next time.
func loop(ctx context.Context, env agentEnv, cfg config, log *slog.Logger) error {
	every, err := cfg.interval()
	if err != nil {
		return err
	}
	log.Info("ngcdb-agent started", "version", version.String(), "host", cfg.Host, "server", cfg.URL, "interval", every)
	go scanLoop(ctx, env, cfg, log)
	for {
		if err := sendOnce(ctx, env, cfg, log); err != nil && ctx.Err() == nil {
			log.Error("snapshot not sent", "err", err)
		}
		wait := every + time.Duration(rand.Int64N(int64(every/10)+1))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}
