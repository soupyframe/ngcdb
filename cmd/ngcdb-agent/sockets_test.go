// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

const procNetHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

// procNet is a /proc/net/tcp file with these rows.
func procNet(lines ...string) string { return procNetHeader + strings.Join(lines, "") }

// procLine encodes one row as the kernel writes it: each 4-byte word of the
// address little-endian, the port in hex.
func procLine(local, remote, state, inode string) string {
	enc := func(ap string) string {
		a := netip.MustParseAddrPort(ap)
		b := a.Addr().AsSlice()
		for i := 0; i < len(b); i += 4 {
			b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
		}
		return strings.ToUpper(hex.EncodeToString(b)) + fmt.Sprintf(":%04X", a.Port())
	}
	return fmt.Sprintf("   0: %s %s %s 00000000:00000000 00:00000000 00000000     0        0 %s 1 0000000000000000 100 0 0 10 0\n",
		enc(local), enc(remote), state, inode)
}

func TestDecodeHexAddr(t *testing.T) {
	for field, want := range map[string]string{
		"0100007F:1F90":                         "127.0.0.1:8080",
		"0000000000000000FFFF00000100007F:0016": "127.0.0.1:22", // IPv4-mapped
		"B80D0120000000000000000015000000:1538": "[2001:db8::15]:5432",
	} {
		a, p, err := decodeHexAddr(field)
		require.NoError(t, err, field)
		assert.Equal(t, want, netip.AddrPortFrom(a, uint16(p)).String(), field)
	}
	for _, bad := range []string{"0100007F", "0100007F:ZZ", "01007F:0016", "XYZ:0016"} {
		_, _, err := decodeHexAddr(bad)
		assert.Error(t, err, bad)
	}
}

func TestSplitSockets(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	s := func(listen bool, local, remote, proc string) socket {
		l := netip.MustParseAddrPort(local)
		sk := socket{Listen: listen, LocalAddr: l.Addr(), LocalPort: int(l.Port()), Process: proc}
		if remote != "" {
			r := netip.MustParseAddrPort(remote)
			sk.RemoteAddr, sk.RemotePort = r.Addr(), int(r.Port())
		}
		return sk
	}
	listen, conns, inbound := splitSockets([]socket{
		s(true, "0.0.0.0:5432", "", "postgres"),
		s(true, "[::]:5432", "", "postgres"),
		s(true, "127.0.0.1:6379", "", "redis-server"),
		s(false, "192.0.2.11:5432", "192.0.2.50:40000", "postgres"), // inbound
		s(false, "192.0.2.11:5432", "192.0.2.50:40001", "postgres"), // inbound, same peer
		s(false, "192.0.2.11:41000", "192.0.2.21:5432", "java"),
		s(false, "192.0.2.11:41002", "192.0.2.21:5432", "python3"),
		s(false, "127.0.0.1:41003", "127.0.0.1:6379", ""),
	}, now)
	assert.Equal(t, map[int][]string{5432: {"postgres"}, 6379: {"redis-server"}}, listen)
	assert.Equal(t, []conn{
		{Address: "127.0.0.1", Port: 6379, LastSeen: now},
		{Address: "192.0.2.21", Port: 5432, Processes: []string{"java", "python3"}, LastSeen: now},
	}, conns)
	assert.Equal(t, []conn{{Address: "192.0.2.50", Port: 5432, Processes: []string{"postgres"}, LastSeen: now}}, inbound,
		"inbound: the peer and the local listening port")
}

func TestMergeWindow(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	prev := []conn{
		{Address: "192.0.2.21", Port: 5432, Processes: []string{"cron"}, LastSeen: now.Add(-2 * time.Hour)},
		{Address: "192.0.2.22", Port: 5432, LastSeen: now.Add(-25 * time.Hour)}, // out of the window
		{Address: "192.0.2.23", Port: 443, LastSeen: now.Add(-23 * time.Hour)},  // idle now, still counts
	}
	got := mergeWindow(prev, []conn{{Address: "192.0.2.21", Port: 5432, Processes: []string{"java"}, LastSeen: now}}, now, 24*time.Hour)
	assert.Equal(t, []conn{
		{Address: "192.0.2.21", Port: 5432, Processes: []string{"cron", "java"}, LastSeen: now},
		{Address: "192.0.2.23", Port: 443, LastSeen: now.Add(-23 * time.Hour)},
	}, got)

	path := filepath.Join(t.TempDir(), "state", "state.json")
	st, err := loadState(path)
	require.NoError(t, err, "no state yet is an empty window")
	assert.Empty(t, st.Connections)
	require.NoError(t, saveState(path, stateFile{Connections: got, Inbound: got[:1]}))
	st, err = loadState(path)
	require.NoError(t, err)
	assert.Equal(t, got, st.Connections)
	assert.Equal(t, got[:1], st.Inbound)
}

func TestSocketItems(t *testing.T) {
	f := hostFacts{Hostname: "app01", FQDN: "App01.Example.Local", IPs: []string{"192.0.2.11"}}
	host := buildItem(hostFacts{Hostname: "app01", FQDN: "app01.example.local", Virt: "kvm"}, "")
	items := socketItems(&host, f,
		map[int][]string{5432: {"postgres"}, 22: nil},
		[]conn{
			{Address: "192.0.2.21", Port: 5432, Processes: []string{"java"}},
			{Address: "8.8.8.8", Port: 443},      // public: left out
			{Address: "192.0.2.11", Port: 5432},  // its own address: left out
			{Address: "127.0.0.1", Port: 6379},   // loopback: left out
			{Address: "2001:db8::21", Port: 443}, // documentation range counts as internal
		},
		[]conn{
			{Address: "192.0.2.30", Port: 22},
			{Address: "192.0.2.12", Port: 22},
			{Address: "127.0.0.1", Port: 5432},  // the host itself
			{Address: "192.0.2.11", Port: 5432}, // its own address
			{Address: "8.8.4.4", Port: 22},      // public
		}, false, "application")

	require.Len(t, items, 2)
	for _, it := range items {
		assert.Equal(t, []string{"exposed_by", "consumed_by"}, it.WhenLinked, "endpoints are written only when linked")
	}
	assert.Equal(t, "app01:22", items[0].Name)
	assert.JSONEq(t, `{"endpoint_ref":"app01.example.local/tcp/22"}`, mustJSON(t, items[0].Identity))
	assert.JSONEq(t, `{"protocol":"tcp","port":22}`, mustJSON(t, items[0].Observed))
	assert.JSONEq(t, `{"protocol":"tcp","port":5432,"process_name":"postgres"}`, mustJSON(t, items[1].Observed))
	listens := ingest.Edge{Type: "listens_on", To: ingest.Ref{Type: "vm", Identity: host.Identity}}
	assert.Equal(t, []ingest.Edge{listens,
		{Type: "consumed_by", To: ingest.Ref{Address: "192.0.2.12"}},
		{Type: "consumed_by", To: ingest.Ref{Address: "192.0.2.30"}},
	}, items[0].Relationships, "inbound peers by address, no exposed_by without a process name")
	require.Len(t, items[1].Relationships, 2, "local clients don't count")
	assert.Equal(t, listens, items[1].Relationships[0])
	assert.JSONEq(t, `{"type":"exposed_by","to":{"type":"application","name":"postgres","match":{"listen_ports":5432}}}`,
		mustJSON(t, items[1].Relationships[1]))

	require.Len(t, host.Relationships, 2, "connections to the host itself are left out")
	assert.JSONEq(t, `{"type":"connects_to","to":{"type":"endpoint","address":"192.0.2.21","match":{"protocol":"tcp","port":5432}},
		"attributes":{"processes":["java"]}}`, mustJSON(t, host.Relationships[0]))
	assert.Equal(t, "2001:db8::21", host.Relationships[1].To.Address)

	items = socketItems(&host, f, map[int][]string{5432: {"postgres"}, 80: {"nginx", "php-fpm"}},
		[]conn{{Address: "8.8.8.8", Port: 443}}, []conn{{Address: "8.8.4.4", Port: 80}}, true, "")
	require.Len(t, host.Relationships, 1, "include_public reports internet addresses too")
	assert.Len(t, items[0].Relationships, 2, "and internet peers")
	assert.Len(t, items[1].Relationships, 1, "no application type, no exposed_by")
	items = socketItems(&host, f, map[int][]string{80: {"nginx", "php-fpm"}}, nil, nil, false, "application")
	assert.Len(t, items[0].Relationships, 1, "several processes on a port: no exposed_by")
}
