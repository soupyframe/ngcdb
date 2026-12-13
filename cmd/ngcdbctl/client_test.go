// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientRetriesRateLimit(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		assert.JSONEq(t, `{"a":1}`, string(b), "the body is sent again on a retry")
		if calls < 3 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	var waits []time.Duration
	c := &client{base: srv.URL, http: srv.Client(), sleep: func(d time.Duration) { waits = append(waits, d) }}
	var out struct{ OK bool }
	require.NoError(t, c.do("POST", "/api/x", map[string]int{"a": 1}, &out))
	assert.True(t, out.OK)
	assert.Equal(t, []time.Duration{7 * time.Second, 7 * time.Second}, waits)
}

func TestClientGivesUpOnRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit: 30 requests a minute for this token"}`))
	}))
	defer srv.Close()
	waits := 0
	c := &client{base: srv.URL, http: srv.Client(), sleep: func(time.Duration) { waits++ }}
	err := c.do("GET", "/api/x", nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 429: rate limit")
	assert.Equal(t, rateLimitTries-1, waits)
}

func TestRetryAfter(t *testing.T) {
	assert.Equal(t, time.Second, retryAfter(""))
	assert.Equal(t, time.Second, retryAfter("soon"))
	assert.Equal(t, 5*time.Second, retryAfter("5"))
	assert.Equal(t, time.Minute, retryAfter("600"))
}
