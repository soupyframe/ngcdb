// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package bench_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

// Targets a release must meet at the seeded scale.
const (
	targetInventory = 5 * time.Second
	targetImpact    = 500 * time.Millisecond
	targetAgentRun  = 5 * time.Second // an unchanged run; the agent sends one every 10 minutes
)

// scale is what the benchmark seeds. The defaults are the scale ngcdb is
// built for; NGCDB_BENCH_HOSTS scales every count with the hosts.
type scale struct {
	hosts       int // servers and VMs, each with an agent
	hypervisors int // servers the VMs run on, in clusters of 10
	packages    int // installed per host
	catalogue   int // distinct package names
	endpoints   int // listening ports per host
	apps        int // applications, each deployed on 2-4 VMs
	services    int // services, each depending on 4 applications
	records     int // IPAM address records, besides the hosts' own addresses
	conns       int // outbound connections per host, to other hosts' ports
	shared      int // servers every host talks to (DNS, logs, a proxy): two of each host's connections
	svcs        int // services per host
}

func scaleFor(hosts int) scale {
	f := func(n int) int { return max(1, n*hosts/1000) }
	return scale{hosts: hosts, hypervisors: f(50), packages: 400, catalogue: 3000, endpoints: 4,
		apps: f(300), services: f(60), records: f(19000), conns: min(30, hosts/2), shared: 5, svcs: 40}
}

// TestScale seeds a server through its API at release scale and checks the
// targets: inventory, impact at depth 10 and an unchanged agent run. It is
// skipped unless NGCDB_BENCH=1 (scripts/bench.sh), as it takes minutes:
//
//	NGCDB_BENCH=1 go test -tags=integration -run TestScale -timeout 60m -v ./internal/bench
//
// Addresses are from 198.18.0.0/15, the range set aside for benchmarks
// (RFC 2544), as the documentation ranges are too small; past 128,000
// addresses (6,400 hosts) they are from 10.0.0.0/8.
func TestScale(t *testing.T) {
	if os.Getenv("NGCDB_BENCH") != "1" {
		t.Skip("set NGCDB_BENCH=1 to run the benchmark (scripts/bench.sh)")
	}
	sc := scaleFor(1000)
	if v := os.Getenv("NGCDB_BENCH_HOSTS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err, "NGCDB_BENCH_HOSTS")
		require.GreaterOrEqual(t, n, 20, "NGCDB_BENCH_HOSTS")
		sc = scaleFor(n)
	}
	b := newBench(t)
	started := time.Now()
	b.seed(sc)
	t.Logf("seeded %d hosts (%d hypervisors), %d connections, %d package installs, %d applications, %d services, %d addresses in %s",
		sc.hosts, sc.hypervisors, sc.hosts*sc.conns, sc.hosts*sc.packages, sc.apps, sc.services, sc.hosts+sc.records, time.Since(started).Round(time.Second))

	// The impact being timed is real: a hypervisor takes its VMs, their
	// applications and services with it.
	var answer impact.Response
	b.must("GET", "/api/impact?depth=10&ci="+b.ids[b.hypervisors[0]], b.token, nil, &answer)
	reached := map[string]int{}
	for _, c := range answer.Impacted {
		reached[c.CI.Type]++
	}
	t.Logf("a hypervisor's impact reaches %v", reached)
	require.Positive(t, reached["vm"], "a hypervisor's impact reaches its VMs")
	require.Positive(t, reached["application"], "and applications on them")

	var results []result
	add := func(r result) { results = append(results, r); t.Log(r) }

	add(b.measure("inventory", 10, targetInventory, func(int) string { return "/api/inventory" }))
	starts := slices.Concat(b.hypervisors, b.hosts[:min(50, len(b.hosts))])
	add(b.measure("impact, depth 10", len(starts), targetImpact, func(i int) string {
		return "/api/impact?depth=10&ci=" + b.ids[starts[i]]
	}))
	add(b.agentRuns(sc, 50))
	add(b.agentsAtOnce(sc, 400, 8))
	add(b.measure("list VMs", 10, 0, func(int) string { return "/api/cis?type=vm" }))
	add(b.measure("package query", 10, 0, func(i int) string { return "/api/packages?name=" + pkgName(i*97%sc.catalogue) }))
	add(b.measure("prefixes", 10, 0, func(int) string { return "/api/prefixes" }))
	add(b.measure("audit log", 10, 0, func(int) string { return "/api/audit-log?limit=100" }))
	add(b.measure("impact by name", 10, 0, func(i int) string { return "/api/impact?name=" + b.hosts[i*31%len(b.hosts)] }))
	add(b.measure("edge drift of one CI", 10, 0, func(i int) string {
		return "/api/cis/" + b.ids[b.hosts[i*31%len(b.hosts)]] + "/edge-drift"
	}))
	add(b.sharedRuns(sc, 10))

	var out strings.Builder
	fmt.Fprintf(&out, "\n| Measure | Runs | p50 | p95 | Max | Target |\n|---|---|---|---|---|---|\n")
	for _, r := range results {
		target := "-"
		if r.target > 0 {
			target = "< " + r.target.String()
			if r.p95 >= r.target {
				target += " **missed**"
			}
		}
		fmt.Fprintf(&out, "| %s | %d | %s | %s | %s | %s |\n", r.name, r.runs, ms(r.p50), ms(r.p95), ms(r.max), target)
	}
	t.Log(out.String())
	for _, r := range results {
		if r.target > 0 {
			assert.Less(t, r.p95, r.target, "%s p95", r.name)
		}
	}
}

type bench struct {
	t       *testing.T
	srv     *httptest.Server
	token   string
	enrol   string
	ids     map[string]string // fqdn → CI id
	secrets map[string]string // fqdn → the host's ingest token
	mu      sync.Mutex

	hypervisors []string // fqdns
	hosts       []string // every host's fqdn, hypervisors first
	snapshots   map[string]ingest.Request
}

const token = "ngcdb_bench_bootstrap_token_0123456789"

func newBench(t *testing.T) *bench {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "bench", Source: "bench"}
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
	enrol, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent-enrol", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"vm", "server", "endpoint"}}})
	require.NoError(t, err)
	// No rate limits: the seeding is one client sending as fast as it can.
	srv := httptest.NewServer(api.New(st, slog.New(slog.DiscardHandler), api.WithLimits(api.Limits{})))
	t.Cleanup(srv.Close)
	return &bench{t: t, srv: srv, token: token, enrol: enrol,
		ids: map[string]string{}, secrets: map[string]string{}, snapshots: map[string]ingest.Request{}}
}

// call sends one request and returns the status, body and time taken. It
// may run on any goroutine.
func (b *bench) call(method, path, tok string, body any) (int, []byte, time.Duration, error) {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, nil, 0, err
		}
		rd = bytes.NewReader(buf)
	}
	req, err := http.NewRequest(method, b.srv.URL+path, rd)
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", "ngcdb-agent/v1.0.0")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, 0, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, time.Since(start), err
}

// fetch sends a request that has to succeed and decodes its answer into v.
// It may run on any goroutine.
func (b *bench) fetch(method, path, tok string, body, v any) error {
	code, out, _, err := b.call(method, path, tok, body)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if code >= 300 {
		return fmt.Errorf("%s %s: %d %s", method, path, code, out)
	}
	if v != nil {
		if err := json.Unmarshal(out, v); err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return nil
}

// must is fetch on the test's goroutine.
func (b *bench) must(method, path, tok string, body, v any) {
	b.t.Helper()
	require.NoError(b.t, b.fetch(method, path, tok, body, v))
}

// parallel runs fn for 0..n-1 on 8 workers and fails the test with the
// first error (the rest of the work still runs).
func (b *bench) parallel(n int, fn func(i int) error) {
	b.t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	next := make(chan int)
	for range 8 {
		wg.Go(func() {
			for i := range next {
				if err := fn(i); err != nil {
					mu.Lock()
					if first == nil {
						first = err
					}
					mu.Unlock()
				}
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	require.NoError(b.t, first)
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func pkgName(i int) string { return fmt.Sprintf("pkg-%04d", i) }

// network is the range a scale's addresses are from: the benchmark range,
// or 10.0.0.0/8 when that is too small.
func (sc scale) network() netip.Prefix {
	if sc.blocks() <= 128 {
		return netip.MustParsePrefix("198.18.0.0/15")
	}
	return netip.MustParsePrefix("10.0.0.0/8")
}

// blocks is how many /22s the addresses fill, 1,000 in each.
func (sc scale) blocks() int { return (sc.hosts + sc.records + 999) / 1000 }

// at is the nth address of the scale's network.
func (sc scale) at(n int) string {
	a := sc.network().Addr().As4()
	binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(a[:])+uint32(n))
	return netip.AddrFrom4(a).String()
}

// addr is host i's address: the tenth of the first /22 onwards, 1,000 to a /22.
func (sc scale) addr(i int) string { return sc.at((i/1000)*1024 + 10 + i%1000) }

// ports are the ports hosts listen on; a scale's endpoints are the first few.
var ports = []int{22, 443, 9100, 5432, 8080, 8443}

// conn is one end of a connection: a host, by index, and its port.
type conn struct{ host, port int }

// connections draws each host's outbound connections, two to the shared
// servers (the first VMs) and the rest to any host, and lists the hosts
// that connect in to each port.
func (sc scale) connections() (out [][]conn, in map[conn][]int) {
	rng := rand.New(rand.NewPCG(3, 4))
	out, in = make([][]conn, sc.hosts), map[conn][]int{}
	for i := range out {
		for tries := 0; len(out[i]) < sc.conns && tries < 100*sc.conns; tries++ {
			c := conn{rng.IntN(sc.hosts), ports[rng.IntN(sc.endpoints)]}
			if len(out[i]) < 2 {
				c = conn{sc.hypervisors + rng.IntN(sc.shared), 443}
			}
			if c.host == i || slices.Contains(out[i], c) {
				continue
			}
			out[i] = append(out[i], c)
			if !slices.Contains(in[c], i) {
				in[c] = append(in[c], i)
			}
		}
	}
	return out, in
}

func (b *bench) seed(sc scale) {
	t := b.t
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range sc.hosts {
		kind := "vm"
		if i < sc.hypervisors {
			kind = "server"
		}
		b.hosts = append(b.hosts, fmt.Sprintf("%s%04d.example.local", kind, i))
	}
	b.hypervisors = b.hosts[:sc.hypervisors]
	typeOf := func(i int) string {
		if i < sc.hypervisors {
			return "server"
		}
		return "vm"
	}

	// The hypervisor collector: one snapshot per cluster of 10 nodes,
	// with the VMs on them (runs_on).
	clusters := (sc.hypervisors + 9) / 10
	for c := range clusters {
		var items []ingest.Item
		for h := c * 10; h < min(sc.hypervisors, (c+1)*10); h++ {
			items = append(items, ingest.Item{Type: "server", Name: b.hosts[h],
				Identity:      map[string]json.RawMessage{"fqdn": raw(b.hosts[h])},
				Observed:      map[string]json.RawMessage{"cluster": raw(fmt.Sprintf("pve-%d", c)), "memory_mb": raw(524288), "ip_addresses": raw([]string{sc.addr(h)})},
				Relationships: []ingest.Edge{}})
		}
		for v := sc.hypervisors; v < sc.hosts; v++ {
			h := v % sc.hypervisors
			if h/10 != c {
				continue
			}
			items = append(items, ingest.Item{Type: "vm", Name: b.hosts[v],
				Identity: map[string]json.RawMessage{"fqdn": raw(b.hosts[v])},
				Observed: map[string]json.RawMessage{"vmid": raw(100 + v), "vcpus": raw(4), "memory_mb": raw(8192), "ip_addresses": raw([]string{sc.addr(v)})},
				Relationships: []ingest.Edge{{Type: "runs_on",
					To: ingest.Ref{Type: "server", Identity: map[string]json.RawMessage{"fqdn": raw(b.hosts[h])}}}}})
		}
		var resp ingest.Response
		b.must("POST", "/api/ingest/proxmox", b.token, ingest.Request{Mode: ingest.ModeSnapshot,
			Scope: map[string]string{"cluster": fmt.Sprintf("pve-%d", c)}, Items: items}, &resp)
		require.Zero(t, resp.Counts.Failed, "%+v", resp.Errors)
		for i, it := range resp.Items {
			b.ids[items[i].Name] = it.CIID
		}
	}

	// Every host enrols and sends its agent snapshot, as ngcdb-agent does:
	// identity, facts, services, packages, a connects_to edge per outbound
	// connection, and its listening ports, each written only if a host
	// connects in or an application exposes it.
	out, in := sc.connections()
	services := make([]map[string]any, sc.svcs)
	for s := range services {
		services[s] = map[string]any{"name": fmt.Sprintf("svc-%02d", s), "process": fmt.Sprintf("proc-%02d", s)}
	}
	b.parallel(sc.hosts, func(i int) error {
		fqdn := b.hosts[i]
		var enrolled ingest.Enrolment
		if err := b.fetch("POST", "/api/enrol", b.enrol, map[string]string{"host": fqdn}, &enrolled); err != nil {
			return err
		}
		pkgs := make([]ingest.Package, sc.packages)
		for p := range pkgs {
			n := (i*7 + p*13) % sc.catalogue
			pkgs[p] = ingest.Package{Name: pkgName(n), Version: fmt.Sprintf("1.%d.%d-1", n%10, (n+i)%3), Arch: "x86_64"}
		}
		host := ingest.Ref{Type: typeOf(i), Identity: map[string]json.RawMessage{"fqdn": raw(fqdn)}}
		item := ingest.Item{Type: typeOf(i), Name: fqdn,
			Identity: map[string]json.RawMessage{"fqdn": raw(fqdn)},
			Observed: map[string]json.RawMessage{"os": raw("Debian GNU/Linux 12"), "ip_addresses": raw([]string{sc.addr(i)}),
				"services": raw(services)},
			Packages: pkgs, Relationships: []ingest.Edge{}}
		for n, c := range out[i] {
			item.Relationships = append(item.Relationships, ingest.Edge{Type: "connects_to",
				To: ingest.Ref{Type: "endpoint", Address: sc.addr(c.host),
					Match: map[string]json.RawMessage{"protocol": raw("tcp"), "port": raw(c.port)}},
				Attributes: raw(map[string]any{"processes": []string{fmt.Sprintf("proc-%02d", n%sc.svcs)}})})
		}
		items := []ingest.Item{item}
		for e, port := range ports[:sc.endpoints] {
			process := fmt.Sprintf("proc-%02d", e)
			edges := []ingest.Edge{{Type: "listens_on", To: host}, {Type: "exposed_by", To: ingest.Ref{Type: "application",
				Name: process, Match: map[string]json.RawMessage{"listen_ports": raw(port)}}}}
			for _, peer := range in[conn{i, port}] {
				edges = append(edges, ingest.Edge{Type: "consumed_by", To: ingest.Ref{Address: sc.addr(peer)}})
			}
			items = append(items, ingest.Item{Type: "endpoint", Name: fmt.Sprintf("%s:%d", fqdn, port),
				Identity:      map[string]json.RawMessage{"endpoint_ref": raw(fmt.Sprintf("%s/tcp/%d", fqdn, port))},
				Observed:      map[string]json.RawMessage{"port": raw(port), "protocol": raw("tcp"), "process_name": raw(process)},
				Relationships: edges, WhenLinked: []string{"exposed_by", "consumed_by"}})
		}
		req := ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": fqdn}, Items: items}
		var resp ingest.Response
		if err := b.fetch("POST", "/api/ingest/agent", enrolled.Token, req, &resp); err != nil {
			return err
		}
		if resp.Counts.Failed > 0 {
			return fmt.Errorf("%s: %+v", fqdn, resp.Errors)
		}
		b.mu.Lock()
		b.secrets[fqdn], b.snapshots[fqdn] = enrolled.Token, req
		b.mu.Unlock()
		return nil
	})
	// A second round, so the connections between hosts resolve (each host's
	// peers have their endpoints by now) and the snapshots kept are unchanged runs.
	b.parallel(sc.hosts, func(i int) error {
		return b.fetch("POST", "/api/ingest/agent", b.secrets[b.hosts[i]], b.snapshots[b.hosts[i]], nil)
	})

	// Applications on 2-4 VMs each (redundant), services on 4 applications.
	vms := b.hosts[sc.hypervisors:]
	var items []ingest.Item
	for a := range sc.apps {
		item := ingest.Item{Type: "application", Name: fmt.Sprintf("app%03d", a),
			Identity: map[string]json.RawMessage{"name": raw(fmt.Sprintf("app%03d", a))}}
		for k := range 2 + a%3 {
			item.Relationships = append(item.Relationships, ingest.Edge{Type: "deployed_on",
				To: ingest.Ref{Type: "vm", Identity: map[string]json.RawMessage{"fqdn": raw(vms[(a*3+k*17)%len(vms)])}}})
		}
		items = append(items, item)
	}
	for s := range sc.services {
		item := ingest.Item{Type: "service", Name: fmt.Sprintf("service%02d", s),
			Identity: map[string]json.RawMessage{"name": raw(fmt.Sprintf("service%02d", s))}}
		for k := range 4 {
			item.Relationships = append(item.Relationships, ingest.Edge{Type: "depends_on",
				To: ingest.Ref{Type: "application", Identity: map[string]json.RawMessage{"name": raw(fmt.Sprintf("app%03d", (s*5+k*rng.IntN(7)+k)%sc.apps))}}})
		}
		items = append(items, item)
	}
	var resp ingest.Response
	b.must("POST", "/api/ingest/catalogue", b.token, ingest.Request{Mode: ingest.ModeSnapshot,
		Scope: map[string]string{"catalogue": "bench"}, Items: items}, &resp)
	require.Zero(t, resp.Counts.Failed, "%+v", resp.Errors)

	// IPAM: the whole range, a /22 per thousand addresses, and address
	// records in the space the hosts leave free.
	b.must("POST", "/api/prefixes", b.token, map[string]any{"prefix": sc.network().String(), "name": "bench"}, nil)
	for p := range sc.blocks() {
		b.must("POST", "/api/prefixes", b.token, map[string]any{
			"prefix": sc.at(p*1024) + "/22", "gateway": sc.at(p*1024 + 1)}, nil)
	}
	b.parallel(sc.records, func(r int) error {
		return b.fetch("POST", "/api/ip-addresses", b.token, map[string]any{"address": sc.addr(sc.hosts + r),
			"status": "reserved", "dns_name": fmt.Sprintf("rec%05d.example.local", r)}, nil)
	})

	// Fill in the ids of hosts the agent created.
	var cis []struct{ ID, Name string }
	b.must("GET", "/api/cis?limit=100000", b.token, nil, &cis)
	for _, c := range cis {
		b.ids[c.Name] = c.ID
	}
	for _, h := range b.hosts {
		require.NotEmpty(t, b.ids[h], h)
	}
}

type result struct {
	name                  string
	runs                  int
	p50, p95, max, target time.Duration
}

func (r result) String() string {
	return fmt.Sprintf("%s: %d runs, p50 %s, p95 %s, max %s", r.name, r.runs, ms(r.p50), ms(r.p95), ms(r.max))
}

func ms(d time.Duration) string { return d.Round(time.Millisecond).String() }

func summarize(name string, target time.Duration, times []time.Duration) result {
	slices.Sort(times)
	at := func(q float64) time.Duration { return times[min(len(times)-1, int(q*float64(len(times))))] }
	return result{name: name, runs: len(times), p50: at(0.5), p95: at(0.95), max: times[len(times)-1], target: target}
}

// measure times n GETs, one after another, after one to warm up.
func (b *bench) measure(name string, n int, target time.Duration, path func(i int) string) result {
	b.t.Helper()
	require.NoError(b.t, b.fetch("GET", path(0), b.token, nil, nil))
	times := make([]time.Duration, n)
	for i := range n {
		code, out, d, err := b.call("GET", path(i), b.token, nil)
		require.NoError(b.t, err)
		require.Equal(b.t, http.StatusOK, code, "%s: %s", path(i), out)
		times[i] = d
	}
	return summarize(name, target, times)
}

// agentRuns resends n hosts' snapshots unchanged, as each agent does every
// 10 minutes, and checks they write nothing.
func (b *bench) agentRuns(sc scale, n int) result {
	times := make([]time.Duration, n)
	for i := range n {
		fqdn := b.hosts[(i*37)%sc.hosts]
		code, out, d, err := b.call("POST", "/api/ingest/agent", b.secrets[fqdn], b.snapshots[fqdn])
		require.NoError(b.t, err)
		require.Equal(b.t, http.StatusOK, code, "%s: %s", fqdn, out)
		var resp ingest.Response
		require.NoError(b.t, json.Unmarshal(out, &resp))
		requireUnchanged(b.t, fqdn, resp)
		times[i] = d
	}
	return summarize("unchanged agent run", targetAgentRun, times)
}

// agentsAtOnce resends n hosts' snapshots from several agents at a time and
// checks the server keeps up with the estate: every host once per 10 minutes.
func (b *bench) agentsAtOnce(sc scale, n, workers int) result {
	b.t.Helper()
	times := make([]time.Duration, n)
	next := make(chan int)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	started := time.Now()
	for range workers {
		wg.Go(func() {
			var first error
			for i := range next {
				fqdn := b.hosts[(i*37)%sc.hosts]
				code, out, d, err := b.call("POST", "/api/ingest/agent", b.secrets[fqdn], b.snapshots[fqdn])
				if err == nil && code != http.StatusOK {
					err = fmt.Errorf("%s: %d %s", fqdn, code, out)
				}
				if first == nil {
					first = err
				}
				times[i] = d
			}
			errs <- first
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	took := time.Since(started)
	for range workers {
		require.NoError(b.t, <-errs)
	}
	rate, need := float64(n)/took.Seconds(), float64(sc.hosts)/600
	b.t.Logf("%d agents at once: %.1f runs a second; %d hosts every 10 minutes need %.1f", workers, rate, sc.hosts, need)
	assert.Greater(b.t, rate, need, "agent runs a second")
	return summarize(fmt.Sprintf("agent runs, %d at once (%.0f/s, needs %.1f/s)", workers, rate, need), targetAgentRun, times)
}

// sharedRuns times unchanged runs of the shared servers, which a large part
// of the estate connects to.
func (b *bench) sharedRuns(sc scale, n int) result {
	b.t.Helper()
	times := make([]time.Duration, n)
	peers := 0
	for i := range n {
		fqdn := b.hosts[sc.hypervisors+i%sc.shared]
		inbound := 0
		for _, it := range b.snapshots[fqdn].Items {
			for _, e := range it.Relationships {
				if e.Type == "consumed_by" {
					inbound++
				}
			}
		}
		peers = max(peers, inbound)
		code, out, d, err := b.call("POST", "/api/ingest/agent", b.secrets[fqdn], b.snapshots[fqdn])
		require.NoError(b.t, err)
		require.Equal(b.t, http.StatusOK, code, "%s: %s", fqdn, out)
		var resp ingest.Response
		require.NoError(b.t, json.Unmarshal(out, &resp))
		requireUnchanged(b.t, fqdn, resp)
		times[i] = d
	}
	return summarize(fmt.Sprintf("unchanged run, shared server (%d peers)", peers), targetAgentRun, times)
}

// requireUnchanged checks that a resent snapshot wrote nothing and that
// every connection in it was found.
func requireUnchanged(t *testing.T, fqdn string, resp ingest.Response) {
	t.Helper()
	c := resp.Counts
	require.Equal(t, c.Received, c.Unchanged+c.Skipped, "%s: an unchanged run writes nothing: %+v", fqdn, c)
	require.Zero(t, c.RelationshipsCreated+c.RelationshipsUpdated+c.RelationshipsDeleted, "%s: %+v", fqdn, c)
	require.Empty(t, resp.Unresolved, fqdn)
}
