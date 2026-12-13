// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
)

func TestRateLimiterBurstAndRefill(t *testing.T) {
	var l rateLimiter
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for i := range 60 {
		require.Zero(t, l.take("a", 60, now), "request %d is within the burst", i+1)
	}
	wait := l.take("a", 60, now)
	assert.Equal(t, time.Second, wait, "60 a minute refills one a second")
	assert.Zero(t, l.take("b", 60, now), "another key has its own bucket")

	now = now.Add(time.Second)
	assert.Zero(t, l.take("a", 60, now), "a second later one request is back")
	assert.NotZero(t, l.take("a", 60, now))

	now = now.Add(10 * time.Minute)
	for range 60 {
		require.Zero(t, l.take("a", 60, now), "an idle bucket refills to its burst, no more")
	}
	assert.NotZero(t, l.take("a", 60, now))
}

func TestRateLimiterSweepsIdleBuckets(t *testing.T) {
	var l rateLimiter
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	l.take("old", 10, now)
	now = now.Add(2 * time.Minute)
	l.take("new", 10, now)
	assert.NotContains(t, l.buckets, "old")
	assert.Contains(t, l.buckets, "new")
}

func TestIsHostToken(t *testing.T) {
	host := &store.Grant{Source: "agent", Scope: map[string]string{store.EnrolScopeKey: "app01"}, Types: []string{"vm"}}
	cluster := &store.Grant{Source: "proxmox", Scope: map[string]string{"cluster": "pve"}, Types: []string{"vm"}}
	for name, c := range map[string]struct {
		tok  store.Token
		want bool
	}{
		"enrolment":            {store.Token{Scopes: []string{store.ScopeEnrol}, Grant: &store.Grant{Source: "agent"}}, true},
		"host ingest":          {store.Token{Scopes: []string{store.ScopeIngest}, Grant: host}, true},
		"collector ingest":     {store.Token{Scopes: []string{store.ScopeIngest}, Grant: cluster}, false},
		"write":                {store.Token{Scopes: []string{store.ScopeRead, store.ScopeWrite}}, false},
		"ingest with no grant": {store.Token{Scopes: []string{store.ScopeIngest}}, false},
	} {
		assert.Equal(t, c.want, isHostToken(c.tok), name)
	}
}

func TestLimitAnswers429(t *testing.T) {
	s := &Server{limits: Limits{PerMinute: 2, HostPerMinute: 1}}
	r := httptest.NewRequest("GET", "/api/cis", nil)
	for range 2 {
		require.True(t, s.limit(httptest.NewRecorder(), r, "token:a", false))
	}
	w := httptest.NewRecorder()
	assert.False(t, s.limit(w, r, "token:a", false))
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "30", w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "2 requests a minute")

	require.True(t, s.limit(httptest.NewRecorder(), r, "token:h", true))
	w = httptest.NewRecorder()
	assert.False(t, s.limit(w, r, "token:h", true), "a host token has its own, lower limit")
	assert.Equal(t, "60", w.Header().Get("Retry-After"))

	off := &Server{}
	for range 100 {
		require.True(t, off.limit(httptest.NewRecorder(), r, "token:a", true), "0 turns the limits off")
	}
}

func TestLimitCapsHostBodies(t *testing.T) {
	s := &Server{limits: Limits{HostMaxBody: 10}}
	body := strings.Repeat("x", 11)

	r := httptest.NewRequest("POST", "/api/ingest/agent", strings.NewReader(body))
	require.True(t, s.limit(httptest.NewRecorder(), r, "token:h", true))
	_, err := io.ReadAll(r.Body)
	var mbe *http.MaxBytesError
	assert.True(t, errors.As(err, &mbe), "a host token's body is capped")

	r = httptest.NewRequest("POST", "/api/ingest/proxmox", strings.NewReader(body))
	require.True(t, s.limit(httptest.NewRecorder(), r, "token:c", false))
	b, err := io.ReadAll(r.Body)
	require.NoError(t, err, "other tokens keep the server-wide cap")
	assert.Len(t, b, 11)
}
