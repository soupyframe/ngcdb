// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The network sweep: a prefix in ngcdb may name a host whose
// agent scans it ("Scanned by"). The agent asks the server which prefixes
// are its own (GET /api/scan-jobs, with its ingest token), pings each one's
// addresses, reads its ARP table, and reports what responded
// (POST /api/seen-addresses/{source}). IPv4 only; a sweep sends at most
// pingRate echo requests a second.

const (
	// defaultScanInterval is how often a prefix is swept, counted from
	// when the server says it last was.
	defaultScanInterval = time.Hour
	// scanCheck is how often the agent asks for its scan jobs.
	scanCheck = 10 * time.Minute
	// maxSweep is the largest prefix swept (a /16).
	maxSweep = 1 << 16
	// pingRate caps echo requests a second; pingWait is how long replies
	// are awaited after the last one.
	pingRate = 500
	pingWait = 2 * time.Second
)

// sighting is one responding address, as the server takes it.
type sighting struct {
	Address string   `json:"address"`
	Methods []string `json:"methods"`
}

// scanJob is a prefix to sweep, as GET /api/scan-jobs lists it.
type scanJob struct {
	ID        string     `json:"id"`
	Prefix    string     `json:"prefix"`
	ScannedAt *time.Time `json:"scanned_at"`
}

// scanInterval is how often a prefix is swept; 0 when scanning is off
// ("off").
func (c config) scanInterval() (time.Duration, error) {
	switch c.ScanInterval {
	case "":
		return defaultScanInterval, nil
	case "off":
		return 0, nil
	}
	d, err := time.ParseDuration(c.ScanInterval)
	if err != nil || d < 10*time.Minute {
		return 0, fmt.Errorf("scan_interval %q must be a duration of at least 10m, or off", c.ScanInterval)
	}
	return d, nil
}

// hosts lists the addresses of p that a sweep pings: all but the network
// and broadcast addresses (both are kept in a /31 or /32).
func hosts(p netip.Prefix) []netip.Addr {
	p = p.Masked()
	var out []netip.Addr
	for a := p.Addr(); a.IsValid() && p.Contains(a); a = a.Next() {
		out = append(out, a)
	}
	if p.Bits() < 31 && len(out) > 2 {
		out = out[1 : len(out)-1]
	}
	return out
}

// sweepWith pings the addresses of p and reads the ARP table, merging the
// two into sightings in address order. An ARP read that fails is left out
// (the ping results stand); a ping that can't start fails the sweep.
func sweepWith(ctx context.Context, p netip.Prefix, ping func(context.Context, []netip.Addr) (map[netip.Addr]bool, error), arp func() ([]netip.Addr, error)) ([]sighting, error) {
	if !p.Addr().Is4() {
		return nil, fmt.Errorf("%s: only IPv4 prefixes are swept", p)
	}
	if p.Bits() < 32-16 {
		return nil, fmt.Errorf("%s: larger than a /16, not swept", p)
	}
	targets := hosts(p)
	inRange := map[netip.Addr]bool{}
	for _, a := range targets {
		inRange[a] = true
	}
	methods := map[netip.Addr][]string{}
	up, err := ping(ctx, targets)
	if err != nil {
		return nil, err
	}
	for a := range up {
		if inRange[a] {
			methods[a] = append(methods[a], "icmp")
		}
	}
	// Pinging the prefix first fills the ARP table for the scanner's own
	// subnet, so hosts that drop ICMP still show up here.
	if arp != nil {
		if neigh, err := arp(); err == nil {
			for _, a := range neigh {
				if inRange[a] && !slices.Contains(methods[a], "arp") {
					methods[a] = append(methods[a], "arp")
				}
			}
		}
	}
	addrs := make([]netip.Addr, 0, len(methods))
	for a := range methods {
		addrs = append(addrs, a)
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	out := make([]sighting, len(addrs))
	for i, a := range addrs {
		ms := methods[a]
		slices.Sort(ms)
		out[i] = sighting{Address: a.String(), Methods: ms}
	}
	return out, nil
}

// sweepHost sweeps p with this platform's ping and ARP table.
func sweepHost(ctx context.Context, p netip.Prefix) ([]sighting, error) {
	return sweepWith(ctx, p, pingAll, readARP)
}

// apiCall sends a JSON request to the server with the host's token and
// decodes a 200 reply into out. Other statuses are an *httpStatus error.
func apiCall(ctx context.Context, cfg config, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(cfg.URL, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent())
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &httpStatus{code: resp.StatusCode, body: strings.TrimSpace(string(data))}
	}
	return json.Unmarshal(data, out)
}

type httpStatus struct {
	code int
	body string
}

func (e *httpStatus) Error() string {
	return fmt.Sprintf("%d %s: %s", e.code, http.StatusText(e.code), e.body)
}

// scanOnce sweeps the prefixes assigned to this host that are due (never
// swept, or longer ago than every), and reports each.
func scanOnce(ctx context.Context, env agentEnv, cfg config, every time.Duration, log *slog.Logger) error {
	var jobs []scanJob
	if err := apiCall(ctx, cfg, http.MethodGet, "/api/v1/scan-jobs", nil, &jobs); err != nil {
		var hs *httpStatus
		if errors.As(err, &hs) && (hs.code == http.StatusNotFound || hs.code == http.StatusForbidden) {
			return nil // a server without the sweep
		}
		return fmt.Errorf("scan jobs: %w", err)
	}
	for _, j := range jobs {
		if j.ScannedAt != nil && env.now().Sub(*j.ScannedAt) < every {
			continue
		}
		p, err := netip.ParsePrefix(j.Prefix)
		if err != nil {
			continue
		}
		start := env.now()
		found, err := env.sweep(ctx, p)
		if err != nil {
			log.Warn("prefix not swept", "prefix", j.Prefix, "err", err)
			continue
		}
		var res struct{ New, Seen int }
		body := map[string]any{"prefix": j.Prefix, "addresses": found}
		if err := apiCall(ctx, cfg, http.MethodPost, "/api/v1/seen-addresses/"+url.PathEscape(cfg.Source), body, &res); err != nil {
			log.Warn("sweep not reported", "prefix", j.Prefix, "err", err)
			continue
		}
		log.Info("prefix swept", "prefix", j.Prefix, "responding", len(found), "new", res.New, "took", env.now().Sub(start).Round(time.Second))
	}
	return nil
}

// scanLoop runs scanOnce every scanCheck until ctx ends.
func scanLoop(ctx context.Context, env agentEnv, cfg config, log *slog.Logger) {
	every, err := cfg.scanInterval()
	if err != nil {
		log.Error("network sweep off", "err", err)
		return
	}
	if every == 0 || env.sweep == nil {
		return
	}
	for {
		if err := scanOnce(ctx, env, cfg, every, log); err != nil && ctx.Err() == nil {
			log.Warn("network sweep", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(scanCheck):
		}
	}
}

// scanCommand is `ngcdb-agent scan -prefix CIDR`: sweep a prefix now and
// print what responded, sending nothing (to try the sweep on a host).
func scanCommand(ctx context.Context, env agentEnv, prefix string) error {
	p, err := netip.ParsePrefix(prefix)
	if err != nil {
		return fmt.Errorf("-prefix %q is not an IP prefix", prefix)
	}
	found, err := env.sweep(ctx, p.Masked())
	if err != nil {
		return err
	}
	enc := json.NewEncoder(env.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(found)
}
