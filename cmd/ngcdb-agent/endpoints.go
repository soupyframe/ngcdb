// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
)

// conn is an outbound connection: this host to an address and port, with
// the local processes that made it.
type conn struct {
	Address   string    `json:"address"`
	Port      int       `json:"port"`
	Processes []string  `json:"processes,omitempty"`
	LastSeen  time.Time `json:"last_seen"`
}

func (c conn) key() string { return c.Address + "|" + strconv.Itoa(c.Port) }

// defaultWindow is how long a connection counts after it was last seen, so
// one idle at poll time doesn't come and go (the same 24 hours
// trajectory's export uses).
const defaultWindow = 24 * time.Hour

// splitSockets returns the listening ports, with the processes on each;
// the outbound connections, established sockets whose local port is not a
// listening port; and the inbound ones, to a listening port, as conns
// whose Address is the peer and Port the local listening port (they decide
// whether that port's endpoint is written). IPv4 and IPv6 listeners on one
// port are one endpoint.
func splitSockets(sockets []socket, now time.Time) (listen map[int][]string, outbound, inbound []conn) {
	listen = map[int][]string{}
	for _, s := range sockets {
		if s.Listen {
			listen[s.LocalPort] = addName(listen[s.LocalPort], s.Process)
		}
	}
	out, in := connSet{}, connSet{}
	for _, s := range sockets {
		if s.Listen {
			continue
		}
		if _, ok := listen[s.LocalPort]; ok {
			in.add(conn{Address: s.RemoteAddr.String(), Port: s.LocalPort, LastSeen: now}, s.Process)
			continue
		}
		out.add(conn{Address: s.RemoteAddr.String(), Port: s.RemotePort, LastSeen: now}, s.Process)
	}
	return listen, out.sorted(), in.sorted()
}

// connSet collects connections by address and port, merging processes.
type connSet map[string]*conn

func (cs connSet) add(c conn, process string) {
	if prev, ok := cs[c.key()]; ok {
		prev.Processes = addName(prev.Processes, process)
		return
	}
	c.Processes = addName(nil, process)
	cs[c.key()] = &c
}

func (cs connSet) sorted() []conn {
	keys := make([]string, 0, len(cs))
	for k := range cs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]conn, len(keys))
	for i, k := range keys {
		out[i] = *cs[k]
	}
	return out
}

func addName(names []string, n string) []string {
	if n == "" || slices.Contains(names, n) {
		return names
	}
	names = append(names, n)
	slices.Sort(names)
	return names
}

// stateFile is what the agent remembers between runs.
type stateFile struct {
	Connections []conn `json:"connections"`
	// Inbound holds peers that connected to a listening port (Port is the
	// local port), over the same window.
	Inbound []conn `json:"inbound,omitempty"`
}

func loadState(path string) (stateFile, error) {
	var s stateFile
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	// A damaged state file only loses the window: start again.
	_ = json.Unmarshal(b, &s)
	return s, nil
}

func saveState(path string, s stateFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// mergeWindow adds this run's connections to the remembered ones and drops
// those not seen within window. Processes accumulate over the window.
func mergeWindow(prev, seen []conn, now time.Time, window time.Duration) []conn {
	byKey := map[string]conn{}
	for _, c := range prev {
		if now.Sub(c.LastSeen) <= window {
			byKey[c.key()] = c
		}
	}
	for _, c := range seen {
		if old, ok := byKey[c.key()]; ok {
			for _, p := range old.Processes {
				c.Processes = addName(c.Processes, p)
			}
		}
		byKey[c.key()] = c
	}
	out := make([]conn, 0, len(byKey))
	for _, c := range byKey {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b conn) int { return strings.Compare(a.key(), b.key()) })
	return out
}

// isPublic reports whether a is an internet address: global unicast, not
// private, CGNAT or a documentation range. Connections to those are left
// out unless the config asks for them, since no CI uses them and they
// would fill the unknown-dependency list.
func isPublic(a netip.Addr) bool {
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

var notPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation (RFC 5737)
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("2001:db8::/32"),   // documentation (RFC 3849)
}

// endpointLinks are the edges that make a listening port worth a CI: an
// application exposes it, or a host that is a CI connects in. Endpoints
// are sent with these as WhenLinked, so the rest are never written.
var endpointLinks = []string{"exposed_by", "consumed_by"}

// socketItems adds the host's endpoints and connections to the snapshot:
// an endpoint item per listening port that listens_on the host, and a
// connects_to edge on the host item per outbound connection in the window,
// to the endpoint found by address and port. An endpoint is conditional
// (WhenLinked): it is written only if it is exposed_by the appType CI
// named like its one process (unless appType is ""; the server picks the
// one deployed_on this host, or the only one deployed nowhere), or
// consumed_by a peer that connected in within the window and is a CI (by
// address; the server finds the vm or server using it). Connections
// between the host and itself are left out: they say nothing about other
// CIs, and its own endpoints may not exist.
func socketItems(host *ingest.Item, f hostFacts, listen map[int][]string, conns, inbound []conn, includePublic bool, appType string) []ingest.Item {
	hostRef := ingest.Ref{Type: host.Type, Identity: host.Identity}
	label := hostLabel(f)
	ref := func(port int) string { return label + "/tcp/" + strconv.Itoa(port) }
	own := map[netip.Addr]bool{}
	for _, ip := range f.IPs {
		if a, err := netip.ParseAddr(ip); err == nil {
			own[a] = true
		}
	}
	// remote reports whether a is another machine worth naming: not this
	// host, and not the internet unless asked.
	remote := func(addr string) bool {
		a, err := netip.ParseAddr(addr)
		if err != nil || a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() || own[a.Unmap()] {
			return false
		}
		return includePublic || !isPublic(a)
	}
	peers := map[int][]string{}
	for _, c := range inbound {
		if remote(c.Address) && !slices.Contains(peers[c.Port], c.Address) {
			peers[c.Port] = append(peers[c.Port], c.Address)
		}
	}

	ports := make([]int, 0, len(listen))
	for p := range listen {
		ports = append(ports, p)
	}
	slices.Sort(ports)
	var items []ingest.Item
	for _, p := range ports {
		obs := map[string]json.RawMessage{"protocol": json.RawMessage(`"tcp"`), "port": json.RawMessage(strconv.Itoa(p))}
		if names := listen[p]; len(names) > 0 {
			b, _ := json.Marshal(strings.Join(names, ", "))
			obs["process_name"] = b
		}
		r, _ := json.Marshal(ref(p))
		edges := []ingest.Edge{{Type: "listens_on", To: hostRef}}
		if names := listen[p]; appType != "" && len(names) == 1 {
			edges = append(edges, ingest.Edge{Type: "exposed_by", To: ingest.Ref{Type: appType, Name: names[0],
				Match: map[string]json.RawMessage{"listen_ports": json.RawMessage(strconv.Itoa(p))}}})
		}
		slices.Sort(peers[p])
		for _, a := range peers[p] {
			edges = append(edges, ingest.Edge{Type: "consumed_by", To: ingest.Ref{Address: a}})
		}
		items = append(items, ingest.Item{Type: "endpoint", Name: f.Hostname + ":" + strconv.Itoa(p),
			Identity:      map[string]json.RawMessage{"endpoint_ref": r},
			Observed:      obs,
			Relationships: edges,
			WhenLinked:    endpointLinks})
	}

	edges := []ingest.Edge{}
	for _, c := range conns {
		if !remote(c.Address) {
			continue
		}
		e := ingest.Edge{Type: "connects_to", To: ingest.Ref{Type: "endpoint", Address: c.Address,
			Match: map[string]json.RawMessage{"protocol": json.RawMessage(`"tcp"`), "port": json.RawMessage(strconv.Itoa(c.Port))}}}
		if len(c.Processes) > 0 {
			e.Attributes, _ = json.Marshal(map[string][]string{"processes": c.Processes})
		}
		edges = append(edges, e)
	}
	host.Relationships = edges
	return items
}

// hostLabel is how the host is named in the refs of its endpoints and
// containers: its FQDN if it has one, else its lower-cased name (Windows
// names are often upper case).
func hostLabel(f hostFacts) string {
	if fq := strings.ToLower(f.FQDN); strings.Contains(fq, ".") {
		return fq
	}
	return strings.ToLower(f.Hostname)
}
