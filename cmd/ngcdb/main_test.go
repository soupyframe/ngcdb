// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/store"
)

func TestStaleAfterRuns(t *testing.T) {
	n, err := staleAfterRuns("")
	require.NoError(t, err)
	assert.Equal(t, reconcile.DefaultStaleAfterRuns, n)

	n, err = staleAfterRuns("5")
	require.NoError(t, err)
	assert.Equal(t, 5, n)

	for _, bad := range []string{"0", "-1", "three", "2.5"} {
		_, err := staleAfterRuns(bad)
		assert.Error(t, err, bad)
	}
}

func TestSourceQuietAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"": reconcile.DefaultQuietAfter, "12h": 12 * time.Hour, "2d": 48 * time.Hour, "0": 0,
	} {
		d, err := sourceQuietAfter(v)
		require.NoError(t, err, v)
		assert.Equal(t, want, d, v)
	}
	for _, bad := range []string{"30m", "-2d", "a day", "24"} {
		_, err := sourceQuietAfter(bad)
		assert.ErrorContains(t, err, "NGCDB_SOURCE_QUIET_AFTER", bad)
	}
}

func TestFailureLease(t *testing.T) {
	d, err := failureLease("")
	require.NoError(t, err)
	assert.Equal(t, store.DefaultFailureLease, d)
	d, err = failureLease("2h")
	require.NoError(t, err)
	assert.Equal(t, 2*time.Hour, d)
	for _, bad := range []string{"10s", "-1h", "a day", "24"} {
		_, err := failureLease(bad)
		assert.Error(t, err, bad)
	}
}

func TestFailureStorm(t *testing.T) {
	n, err := failureStorm("")
	require.NoError(t, err)
	assert.Equal(t, store.DefaultFailureStorm, n)
	n, err = failureStorm("0")
	require.NoError(t, err)
	assert.Zero(t, n)
	n, err = failureStorm("200")
	require.NoError(t, err)
	assert.Equal(t, 200, n)
	for _, bad := range []string{"-1", "lots", "1.5"} {
		_, err := failureStorm(bad)
		assert.Error(t, err, bad)
	}
}

func TestSchemaDirFromEnv(t *testing.T) {
	dir, err := dirFromEnv("NGCDB_SCHEMA_DIR", "")
	require.NoError(t, err)
	assert.Empty(t, dir, "unset turns the feature off")

	tmp := t.TempDir()
	dir, err = dirFromEnv("NGCDB_SCHEMA_DIR", tmp)
	require.NoError(t, err)
	assert.Equal(t, tmp, dir)

	_, err = dirFromEnv("NGCDB_SCHEMA_DIR", filepath.Join(tmp, "missing"))
	assert.Error(t, err)

	file := filepath.Join(tmp, "f.yaml")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err = dirFromEnv("NGCDB_SCHEMA_DIR", file)
	assert.ErrorContains(t, err, "must be a directory")
}

func TestPrintTokens(t *testing.T) {
	now := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	toks := []store.TokenInfo{
		{Token: store.Token{ID: "id-1", Name: "alice", Scopes: []string{"read"}, CreatedAt: past}, LastUsedAt: &now},
		{Token: store.Token{ID: "id-2", Name: "old", Scopes: []string{"read", "write"}, CreatedAt: past, ExpiresAt: &past}},
		{Token: store.Token{ID: "id-3", Name: "gone", Scopes: []string{"read"}, CreatedAt: past}, RevokedAt: &now},
		{Token: store.Token{ID: "id-4", Name: "agent:app01", Scopes: []string{"ingest"}, CreatedAt: past,
			Grant: &store.Grant{Source: "agent", Scope: map[string]string{"host": "app01"}, Types: []string{"server", "vm"}}}},
	}
	var out bytes.Buffer
	require.NoError(t, printTokens(&out, toks, now))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 5)
	assert.Regexp(t, `^alice\s+read\s+active\s+2026-11-12 09:00\s+2026-11-12 10:00\s+-\s+id-1\s+-$`, lines[1])
	assert.Regexp(t, `^old\s+read,write\s+expired\s`, lines[2])
	assert.Regexp(t, `^gone\s+read\s+revoked 2026-11-12 10:00\s`, lines[3])
	assert.Regexp(t, `^agent:app01\s+ingest\s+active\s.*\sid-4\s+agent host=app01 types=server,vm$`, lines[4])
}

func TestTokenSpec(t *testing.T) {
	now := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)

	spec, err := tokenSpec("alice", "read", "", "", "", 0, now)
	require.NoError(t, err)
	assert.Equal(t, store.TokenSpec{Name: "alice", Scopes: []string{"read"}}, spec)

	spec, err = tokenSpec("agent:app01", "ingest", "agent", "host=app01, site=dc1", "vm,server,", 24*time.Hour, now)
	require.NoError(t, err)
	assert.Equal(t, []string{"ingest"}, spec.Scopes)
	assert.Equal(t, &store.Grant{Source: "agent", Scope: map[string]string{"host": "app01", "site": "dc1"}, Types: []string{"vm", "server"}}, spec.Grant)
	require.NotNil(t, spec.ExpiresAt)
	assert.Equal(t, now.Add(24*time.Hour), *spec.ExpiresAt)

	spec, err = tokenSpec("enrol", "enrol", "agent", "", "vm", 0, now)
	require.NoError(t, err)
	assert.Nil(t, spec.Grant.Scope)

	_, err = tokenSpec("x", "ingest", "agent", "host", "vm", 0, now)
	assert.ErrorContains(t, err, "key=value")
	_, err = tokenSpec("x", "read", "", "", "", -time.Hour, now)
	assert.ErrorContains(t, err, "negative")
}

func TestLimitsFromEnv(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	l, err := limitsFromEnv(getenv)
	require.NoError(t, err)
	assert.Equal(t, api.DefaultLimits, l, "unset keeps the defaults")

	env = map[string]string{"NGCDB_RATE_LIMIT": "0", "NGCDB_HOST_RATE_LIMIT": "6", "NGCDB_HOST_MAX_BODY": "2"}
	l, err = limitsFromEnv(getenv)
	require.NoError(t, err)
	assert.Equal(t, api.Limits{PerMinute: 0, HostPerMinute: 6, HostMaxBody: 2 << 20}, l)

	for _, bad := range []string{"-1", "lots", "1.5"} {
		env = map[string]string{"NGCDB_HOST_RATE_LIMIT": bad}
		_, err := limitsFromEnv(getenv)
		assert.ErrorContains(t, err, "NGCDB_HOST_RATE_LIMIT", bad)
	}
}

func TestRetention(t *testing.T) {
	d, err := retention("NGCDB_INGEST_RUN_RETENTION", "", store.DefaultIngestRunRetention)
	require.NoError(t, err)
	assert.Equal(t, store.DefaultIngestRunRetention, d)
	for v, want := range map[string]time.Duration{"14d": 14 * 24 * time.Hour, "336h": 336 * time.Hour, "0": 0, "0d": 0} {
		d, err := retention("X", v, time.Hour)
		require.NoError(t, err, v)
		assert.Equal(t, want, d, v)
	}
	for _, bad := range []string{"-1d", "fortnight", "10m"} {
		_, err := retention("NGCDB_OBSERVED_CHANGE_RETENTION", bad, time.Hour)
		assert.ErrorContains(t, err, "NGCDB_OBSERVED_CHANGE_RETENTION", bad)
	}
}
