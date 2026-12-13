// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An alert's link sets until alone: the window is the day before it, not
// the day before now (which would end before it starts).
func TestChangesWindowCountsBackFromUntil(t *testing.T) {
	until := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	window := func(query string) (time.Time, time.Time) {
		t.Helper()
		q, probs := changesQuery(httptest.NewRequest("GET", "/api/changes?"+query, nil))
		require.Empty(t, probs)
		return q.Since, q.Until
	}

	since, got := window("until=2026-11-01T08:00:00Z")
	assert.Equal(t, until, got)
	assert.Equal(t, until.Add(-24*time.Hour), since)

	since, _ = window("until=2026-11-01T08:00:00Z&since=7d")
	assert.Equal(t, until.Add(-7*24*time.Hour), since)

	// An absolute since stays as given.
	since, _ = window("until=2026-11-01T08:00:00Z&since=2026-10-30")
	assert.Equal(t, time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC), since)

	// Without until, durations count back from now.
	since, got = window("since=1h")
	assert.True(t, got.IsZero())
	assert.WithinDuration(t, time.Now().Add(-time.Hour), since, time.Minute)
}
