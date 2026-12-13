// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// The network sweep: a scan token reports the addresses
// responding in a prefix flagged for scanning; a seen address is never
// handed out until a person deletes the sighting.
func TestNetworkSweep(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	scanSecret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "ping", Scopes: []string{store.ScopeScan}, Grant: &store.Grant{Source: "ping"}})
	require.NoError(t, err)
	_, err = st.IssueToken(ctx, admin, store.TokenSpec{Name: "bad", Scopes: []string{store.ScopeScan}})
	assert.Error(t, err, "a scan token needs a source")
	_, err = st.IssueToken(ctx, admin, store.TokenSpec{Name: "bad", Scopes: []string{store.ScopeScan}, Grant: &store.Grant{Source: "ping", Types: []string{"vm"}}})
	assert.Error(t, err, "a scan token has a source only")

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	as := func(secret, method, path string, body any) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, out
	}
	sighting := func(addrs ...string) []map[string]any {
		out := []map[string]any{}
		for _, a := range addrs {
			out = append(out, map[string]any{"address": a, "methods": []string{"icmp"}})
		}
		return out
	}

	var swept, other store.Prefix
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "192.0.2.0/29"}, &swept)
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "198.51.100.0/24", "scan": true}, &other)
	assert.False(t, swept.Scan)
	assert.True(t, other.Scan)
	assert.Nil(t, other.ScannedAt)

	// Not flagged yet: refused.
	code, body := as(scanSecret, http.MethodPost, "/api/seen-addresses/ping", map[string]any{"prefix": "192.0.2.0/29", "addresses": sighting("192.0.2.1")})
	assert.Equal(t, http.StatusConflict, code, string(body))
	c.ok(http.StatusOK, http.MethodPatch, "/api/prefixes/"+swept.ID, map[string]any{"scan": true}, &swept)
	var h []store.Change
	c.ok(http.StatusOK, http.MethodGet, "/api/prefixes/"+swept.ID+"/history", nil, &h)
	require.NotEmpty(t, h)
	assert.Equal(t, "scan", h[0].Diff[0].Field, "flagging is a change like any other")

	// The scan token lists the flagged prefixes and nothing else.
	code, body = as(scanSecret, http.MethodGet, "/api/prefixes?scan=true", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var flagged []store.Prefix
	require.NoError(t, json.Unmarshal(body, &flagged))
	assert.Len(t, flagged, 2)
	code, _ = as(scanSecret, http.MethodGet, "/api/cis", nil)
	assert.Equal(t, http.StatusForbidden, code)
	code, _ = as(scanSecret, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "203.0.113.0/24"})
	assert.Equal(t, http.StatusForbidden, code)
	code, _ = as(scanSecret, http.MethodPost, "/api/seen-addresses/nmap", map[string]any{"prefix": "192.0.2.0/29", "addresses": sighting("192.0.2.1")})
	assert.Equal(t, http.StatusForbidden, code, "its own source only")
	code, _ = as(scanSecret, http.MethodGet, "/api/prefixes?scan=maybe", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// A report: .1 and .3 respond (.3 twice, by ping and ARP).
	report := map[string]any{"prefix": "192.0.2.0/29", "addresses": append(sighting("192.0.2.3", "192.0.2.1"),
		map[string]any{"address": "192.0.2.3", "methods": []string{"arp"}})}
	code, body = as(scanSecret, http.MethodPost, "/api/seen-addresses/ping", report)
	require.Equal(t, http.StatusOK, code, string(body))
	var res store.ScanResult
	require.NoError(t, json.Unmarshal(body, &res))
	assert.Equal(t, 2, res.New)
	assert.Equal(t, 0, res.Seen)
	assert.NotNil(t, res.Prefix.ScannedAt)
	code, body = as(scanSecret, http.MethodPost, "/api/seen-addresses/ping", map[string]any{"prefix": "192.0.2.0/29", "addresses": sighting("192.0.2.3")})
	require.Equal(t, http.StatusOK, code, string(body))
	require.NoError(t, json.Unmarshal(body, &res))
	assert.Equal(t, 0, res.New)
	assert.Equal(t, 1, res.Seen)

	var seen []store.SeenAddress
	c.ok(http.StatusOK, http.MethodGet, "/api/seen-addresses?within=192.0.2.0/29", nil, &seen)
	require.Len(t, seen, 2, "a report never removes a sighting")
	assert.Equal(t, "192.0.2.1", seen[0].Address)
	assert.Equal(t, "192.0.2.3", seen[1].Address)
	assert.Equal(t, []string{"arp", "icmp"}, seen[1].Methods)
	assert.Equal(t, "ping", seen[1].Source)
	assert.True(t, seen[1].LastSeen.After(seen[1].FirstSeen))

	// Bad reports.
	for _, bad := range []map[string]any{
		{"prefix": "192.0.2.0/29", "addresses": sighting("192.0.2.9")},     // outside the prefix
		{"prefix": "192.0.2.0/29", "addresses": sighting("not-an-ip")},     // not an address
		{"prefix": "203.0.113.0/24", "addresses": sighting("203.0.113.1")}, // no such prefix
		{"prefix": "192.0.2.0/29", "addresses": []map[string]any{{"address": "192.0.2.2", "methods": []string{}}}},
		{"prefix": "192.0.2.0/29", "addresses": []map[string]any{{"address": "192.0.2.2", "methods": []string{"ICMP"}}}},
		{"addresses": sighting("192.0.2.2")},
	} {
		code, body := as(scanSecret, http.MethodPost, "/api/seen-addresses/ping", bad)
		assert.Equal(t, http.StatusUnprocessableEntity, code, "%v: %s", bad, body)
	}
	code, _ = c.do(http.MethodGet, "/api/seen-addresses?prefix=x", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Seen addresses are not free: .1 and .3 are skipped, so .2 then .4.
	var free store.FreeAddresses
	c.ok(http.StatusOK, http.MethodGet, "/api/prefixes/"+swept.ID+"/free?limit=6", nil, &free)
	assert.Equal(t, []string{"192.0.2.2", "192.0.2.4", "192.0.2.5", "192.0.2.6"}, free.Addresses)
	var rec store.IPAddress
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes/"+swept.ID+"/allocate", map[string]any{"description": "new vm"}, &rec)
	assert.Equal(t, "192.0.2.2", rec.Address)

	// Unknown addresses: seen, with no record and no CI. .2 has a record
	// but nothing saw it; once a CI holds .1, only .3 is left.
	var unknown []store.UnknownAddress
	c.ok(http.StatusOK, http.MethodGet, "/api/unknown-addresses", nil, &unknown)
	require.Len(t, unknown, 2)
	assert.Equal(t, "192.0.2.1", unknown[0].Address)
	require.NotNil(t, unknown[0].Prefix)
	assert.Equal(t, swept.ID, unknown[0].Prefix.ID)
	assert.Equal(t, "192.0.2.0/29", unknown[0].Prefix.Prefix)
	assert.Equal(t, []string{"arp", "icmp"}, unknown[1].Methods)
	require.Len(t, unknown[1].Sightings, 1)
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "vm",
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{"ip_addresses":{"type":"array","items":{"type":"string","format":"ipv4"}}}}`)}, false)
	require.NoError(t, err)
	var vm store.CI
	c.ok(http.StatusCreated, http.MethodPost, "/api/cis", map[string]any{"type": "vm", "name": "app01",
		"intended": map[string]any{"ip_addresses": []string{"192.0.2.1"}}}, &vm)
	c.ok(http.StatusOK, http.MethodGet, "/api/unknown-addresses", nil, &unknown)
	require.Len(t, unknown, 1)
	assert.Equal(t, "192.0.2.3", unknown[0].Address)
	c.ok(http.StatusOK, http.MethodDelete, "/api/cis/"+vm.ID, nil, nil) // retired CIs hold no address
	c.ok(http.StatusOK, http.MethodGet, "/api/unknown-addresses", nil, &unknown)
	assert.Len(t, unknown, 2)
	code, _ = c.do(http.MethodGet, "/api/unknown-addresses?x=1", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Resolve says who saw it.
	var r store.Resolution
	c.ok(http.StatusOK, http.MethodGet, "/api/resolve?ip=192.0.2.3", nil, &r)
	require.Len(t, r.Seen, 1)
	assert.Equal(t, "ping", r.Seen[0].Source)

	// Deleting the sighting frees the address, and is logged.
	code, _ = as(scanSecret, http.MethodDelete, "/api/seen-addresses/"+seen[0].ID, nil)
	assert.Equal(t, http.StatusForbidden, code, "a scan token can't delete")
	c.ok(http.StatusNoContent, http.MethodDelete, "/api/seen-addresses/"+seen[0].ID, nil, nil)
	code, _ = c.do(http.MethodGet, "/api/seen-addresses/"+seen[0].ID, nil)
	assert.Equal(t, http.StatusNotFound, code)
	c.ok(http.StatusOK, http.MethodGet, "/api/prefixes/"+swept.ID+"/free", nil, &free)
	assert.Equal(t, []string{"192.0.2.1"}, free.Addresses)
	var audit struct{ Changes []store.Change }
	c.ok(http.StatusOK, http.MethodGet, "/api/audit-log?entity=seen_address", nil, &audit)
	require.Len(t, audit.Changes, 1)
	assert.Equal(t, store.OpDelete, audit.Changes[0].Op)

	// Usage counts sightings: .3 is seen and unknown, .2 has a record.
	var u store.PrefixUsage
	c.ok(http.StatusOK, http.MethodGet, "/api/prefixes/"+swept.ID+"/usage", nil, &u)
	assert.Equal(t, 1, u.Seen)
	assert.Equal(t, 1, u.Unknown)
	assert.Equal(t, 2, u.Used, ".2 (record) and .3 (seen)")
	var listed []store.Prefix
	c.ok(http.StatusOK, http.MethodGet, "/api/prefixes", nil, &listed)
	require.Len(t, listed, 2)
	require.NotNil(t, listed[0].Seen)
	assert.Equal(t, 1, *listed[0].Seen, "the list counts each prefix's sightings")
	assert.Equal(t, 0, *listed[1].Seen)
}

// A host's ngcdb-agent scans the prefixes whose scanning host is its CI,
// with its own ingest token; nothing else.
func TestNetworkSweepByAgent(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "server", IdentityKeys: []string{"fqdn"},
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{"fqdn":{"type":"string"}}}`)}, false)
	require.NoError(t, err)
	hostToken := func(h string) string {
		secret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "agent:" + h, Scopes: []string{store.ScopeIngest},
			Grant: &store.Grant{Source: "agent", Scope: map[string]string{"host": h}, Types: []string{"server"}}})
		require.NoError(t, err)
		return secret
	}
	scanner, other := hostToken("app01.example.local"), hostToken("app02.example.local")
	scanSecret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "ping", Scopes: []string{store.ScopeScan}, Grant: &store.Grant{Source: "ping"}})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	as := func(secret, method, path string, body any, out any) int {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		if out != nil && resp.StatusCode == http.StatusOK {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(out))
		}
		return resp.StatusCode
	}
	// Each host's agent reports its own CI.
	for h, secret := range map[string]string{"app01.example.local": scanner, "app02.example.local": other} {
		code := as(secret, http.MethodPost, "/api/ingest/agent", map[string]any{"mode": "snapshot", "scope": map[string]string{"host": h},
			"items": []map[string]any{{"type": "server", "name": h, "identity": map[string]string{"fqdn": h}}}}, nil)
		require.Equal(t, http.StatusOK, code)
	}
	cis, err := st.QueryCIs(ctx, store.CIQuery{CIFilter: store.CIFilter{Type: "server", Name: "app01.example.local"}})
	require.NoError(t, err)
	require.Len(t, cis, 1)
	app01 := cis[0].ID

	code, _ := c.do(http.MethodPost, "/api/prefixes", map[string]any{"prefix": "192.0.2.0/29", "scanner_ci": app01})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "a scanning host needs scan")
	var assigned, free store.Prefix
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "192.0.2.0/29", "scan": true, "scanner_ci": app01}, &assigned)
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "198.51.100.0/29", "scan": true}, &free)
	require.NotNil(t, assigned.ScannerCI)
	assert.Equal(t, app01, *assigned.ScannerCI)

	jobs := func(secret string) []string {
		t.Helper()
		var ps []store.Prefix
		require.Equal(t, http.StatusOK, as(secret, http.MethodGet, "/api/scan-jobs", nil, &ps))
		out := []string{}
		for _, p := range ps {
			out = append(out, p.Prefix)
		}
		return out
	}
	assert.Equal(t, []string{"192.0.2.0/29"}, jobs(scanner), "the agent of the scanning host")
	assert.Equal(t, []string{}, jobs(other), "another host's agent has none")
	assert.Equal(t, []string{"198.51.100.0/29"}, jobs(scanSecret), "a scan token gets the prefixes no host scans")
	assert.Equal(t, []string{"192.0.2.0/29", "198.51.100.0/29"}, jobs(token), "a read token sees every flagged prefix")

	report := func(prefix string) map[string]any {
		return map[string]any{"prefix": prefix, "addresses": []map[string]any{{"address": netAddr(prefix), "methods": []string{"icmp", "arp"}}}}
	}
	var res store.ScanResult
	assert.Equal(t, http.StatusOK, as(scanner, http.MethodPost, "/api/seen-addresses/agent", report("192.0.2.0/29"), &res))
	assert.Equal(t, 1, res.New)
	assert.Equal(t, http.StatusForbidden, as(other, http.MethodPost, "/api/seen-addresses/agent", report("192.0.2.0/29"), nil), "not its prefix")
	assert.Equal(t, http.StatusForbidden, as(scanner, http.MethodPost, "/api/seen-addresses/agent", report("198.51.100.0/29"), nil), "a prefix no host scans")
	assert.Equal(t, http.StatusForbidden, as(scanSecret, http.MethodPost, "/api/seen-addresses/ping", report("192.0.2.0/29"), nil), "a host scans it")
	assert.Equal(t, http.StatusForbidden, as(scanner, http.MethodPost, "/api/seen-addresses/ping", report("192.0.2.0/29"), nil), "its own source only")
	assert.Equal(t, http.StatusForbidden, as(scanner, http.MethodGet, "/api/prefixes", nil, nil), "an ingest token lists no prefixes")

	// Unflagging clears the host (as ngcdbctl ipam apply sends scan alone).
	c.ok(http.StatusOK, http.MethodPatch, "/api/prefixes/"+assigned.ID, map[string]any{"scan": false}, &assigned)
	assert.Nil(t, assigned.ScannerCI)
	assert.Equal(t, []string{}, jobs(scanner))
}

// netAddr is the first host address of an IPv4 prefix.
func netAddr(prefix string) string {
	return netip.MustParsePrefix(prefix).Addr().Next().String()
}

// Address records in a swept prefix that nothing has answered from for a
// while are listed as likely stale, unless a person keeps them.
func TestUnseenRecords(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	db, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close(ctx) })

	var p store.Prefix
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "192.0.2.0/24", "scan": true}, &p)
	recs := map[string]store.IPAddress{}
	for addr, status := range map[string]string{"192.0.2.10": "reserved", "192.0.2.11": "active", "192.0.2.12": "active", "192.0.2.13": "dhcp", "192.0.2.14": "reserved"} {
		var r store.IPAddress
		c.ok(http.StatusCreated, http.MethodPost, "/api/ip-addresses", map[string]any{"address": addr, "status": status}, &r)
		recs[addr] = r
	}
	c.ok(http.StatusOK, http.MethodPost, "/api/seen-addresses/ping", map[string]any{"prefix": "192.0.2.0/24", "addresses": []map[string]any{
		{"address": "192.0.2.11", "methods": []string{"icmp"}}, {"address": "192.0.2.12", "methods": []string{"icmp"}}}}, nil)

	var unseen []store.UnseenRecord
	c.ok(http.StatusOK, http.MethodGet, "/api/unseen-records", nil, &unseen)
	assert.Empty(t, unseen, "the sweep has only just started looking")

	// 40 days on: .11 was last seen 40 days ago, .12 yesterday; .14 is new.
	for _, q := range []string{
		`UPDATE seen_address SET first_seen = now() - interval '40 days', last_seen = now() - interval '40 days' WHERE address = '192.0.2.11'`,
		`UPDATE seen_address SET first_seen = now() - interval '40 days', last_seen = now() - interval '1 day' WHERE address = '192.0.2.12'`,
		`UPDATE ip_address SET created_at = now() - interval '40 days' WHERE address <> '192.0.2.14'`,
	} {
		_, err := db.Exec(ctx, q)
		require.NoError(t, err)
	}
	c.ok(http.StatusOK, http.MethodGet, "/api/unseen-records", nil, &unseen)
	require.Len(t, unseen, 2, "not .12 (seen), .13 (dhcp) or .14 (new)")
	assert.Equal(t, "192.0.2.10", unseen[0].Record.Address)
	assert.Nil(t, unseen[0].LastSeen, "never seen")
	assert.Equal(t, p.ID, unseen[0].Prefix.ID)
	assert.Equal(t, "192.0.2.11", unseen[1].Record.Address)
	require.NotNil(t, unseen[1].LastSeen)

	// Keeping .10 takes it off the list; kept=true lists it.
	c.ok(http.StatusCreated, http.MethodPost, "/api/dismissals", map[string]any{"queue": store.QueueUnseen, "key": recs["192.0.2.10"].ID}, nil)
	c.ok(http.StatusOK, http.MethodGet, "/api/unseen-records", nil, &unseen)
	require.Len(t, unseen, 1)
	assert.Equal(t, "192.0.2.11", unseen[0].Record.Address)
	c.ok(http.StatusOK, http.MethodGet, "/api/unseen-records?kept=true", nil, &unseen)
	require.Len(t, unseen, 1)
	assert.Equal(t, "192.0.2.10", unseen[0].Record.Address)
	assert.NotNil(t, unseen[0].Kept)

	// The sweep has looked for 40 days, so not 60.
	c.ok(http.StatusOK, http.MethodGet, "/api/unseen-records?days=60", nil, &unseen)
	assert.Empty(t, unseen)
	for _, bad := range []string{"?days=0", "?days=x", "?kept=maybe", "?within=192.0.2.0/24"} {
		code, _ := c.do(http.MethodGet, "/api/unseen-records"+bad, nil)
		assert.Equal(t, http.StatusUnprocessableEntity, code, bad)
	}
}
