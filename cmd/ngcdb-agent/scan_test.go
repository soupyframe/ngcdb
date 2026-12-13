// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHosts(t *testing.T) {
	h := hosts(netip.MustParsePrefix("192.0.2.0/29"))
	assert.Equal(t, "192.0.2.1", h[0].String())
	assert.Equal(t, "192.0.2.6", h[len(h)-1].String())
	assert.Len(t, h, 6)
	assert.Len(t, hosts(netip.MustParsePrefix("192.0.2.4/31")), 2)
	assert.Len(t, hosts(netip.MustParsePrefix("192.0.2.4/32")), 1)
	assert.Len(t, hosts(netip.MustParsePrefix("198.51.100.0/24")), 254)
}

func TestEchoRequest(t *testing.T) {
	b := echoRequest(0x1234, 7)
	assert.Equal(t, byte(8), b[0])
	assert.Equal(t, uint16(0), icmpChecksum(b), "a message with its checksum sums to zero")
	reply := append([]byte{}, b...)
	reply[0] = 0
	assert.True(t, isEchoReply(reply, 0x1234, true))
	assert.False(t, isEchoReply(reply, 0x9999, true))
	assert.True(t, isEchoReply(reply, 0x9999, false), "a datagram socket's id is the kernel's")
	assert.False(t, isEchoReply(b, 0x1234, true), "a request is no reply")
	assert.False(t, isEchoReply(reply[:4], 0x1234, false))
}

func TestParseProcARP(t *testing.T) {
	const table = `IP address       HW type     Flags       HW address            Mask     Device
192.0.2.1        0x1         0x2         52:54:00:12:34:56     *        eth0
192.0.2.9        0x1         0x0         00:00:00:00:00:00     *        eth0
192.0.2.7        0x1         0x6         52:54:00:12:34:57     *        eth0
`
	got := parseProcARP(bufio.NewScanner(strings.NewReader(table)))
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.7")}, got)
}

func TestSweepWith(t *testing.T) {
	ping := func(_ context.Context, targets []netip.Addr) (map[netip.Addr]bool, error) {
		assert.Len(t, targets, 6)
		return map[netip.Addr]bool{netip.MustParseAddr("192.0.2.5"): true, netip.MustParseAddr("192.0.2.1"): true}, nil
	}
	arp := func() ([]netip.Addr, error) {
		// .3 drops ping but answers ARP; .0 (network) and another subnet are left out.
		return []netip.Addr{netip.MustParseAddr("192.0.2.3"), netip.MustParseAddr("192.0.2.1"),
			netip.MustParseAddr("192.0.2.0"), netip.MustParseAddr("198.51.100.1")}, nil
	}
	got, err := sweepWith(context.Background(), netip.MustParsePrefix("192.0.2.0/29"), ping, arp)
	require.NoError(t, err)
	assert.Equal(t, []sighting{
		{Address: "192.0.2.1", Methods: []string{"arp", "icmp"}},
		{Address: "192.0.2.3", Methods: []string{"arp"}},
		{Address: "192.0.2.5", Methods: []string{"icmp"}},
	}, got)

	_, err = sweepWith(context.Background(), netip.MustParsePrefix("2001:db8::/120"), ping, arp)
	assert.ErrorContains(t, err, "IPv4")
	_, err = sweepWith(context.Background(), netip.MustParsePrefix("10.0.0.0/15"), ping, arp)
	assert.ErrorContains(t, err, "/16")
}

// scanOnce asks for its jobs, sweeps those due and reports them with the
// host's token and source.
func TestScanOnce(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-10 * time.Minute)
	old := now.Add(-2 * time.Hour)
	var reports []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer ngcdb_host", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/scan-jobs":
			_ = json.NewEncoder(w).Encode([]scanJob{
				{ID: "1", Prefix: "192.0.2.0/29"},
				{ID: "2", Prefix: "198.51.100.0/29", ScannedAt: &recent},
				{ID: "3", Prefix: "203.0.113.0/29", ScannedAt: &old},
			})
		case "POST /api/v1/seen-addresses/agent":
			var b map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&b))
			reports = append(reports, b)
			_, _ = io.WriteString(w, `{"new": 1, "seen": 0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var swept []string
	env := agentEnv{now: func() time.Time { return now }, sweep: func(_ context.Context, p netip.Prefix) ([]sighting, error) {
		swept = append(swept, p.String())
		return []sighting{{Address: p.Addr().Next().String(), Methods: []string{"icmp"}}}, nil
	}}
	cfg := config{URL: srv.URL, Token: "ngcdb_host", Source: "agent"}
	var logs bytes.Buffer
	require.NoError(t, scanOnce(context.Background(), env, cfg, time.Hour, slog.New(slog.NewTextHandler(&logs, nil))))
	assert.Equal(t, []string{"192.0.2.0/29", "203.0.113.0/29"}, swept, "never swept, and swept over an hour ago")
	require.Len(t, reports, 2)
	assert.Equal(t, "203.0.113.0/29", reports[1]["prefix"])
	assert.Equal(t, []any{map[string]any{"address": "203.0.113.1", "methods": []any{"icmp"}}}, reports[1]["addresses"])

	// A server without the sweep answers 404: nothing to do, no error.
	cfg.URL = srv.URL + "/old"
	assert.NoError(t, scanOnce(context.Background(), env, cfg, time.Hour, slog.New(slog.NewTextHandler(&logs, nil))))
}

func TestScanInterval(t *testing.T) {
	for in, want := range map[string]time.Duration{"": time.Hour, "off": 0, "30m": 30 * time.Minute} {
		got, err := config{ScanInterval: in}.scanInterval()
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"1m", "soon", "-1h"} {
		_, err := config{ScanInterval: bad}.scanInterval()
		assert.Error(t, err, bad)
	}
}
