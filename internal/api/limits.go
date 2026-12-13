// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/soupyframe/ngcdb/internal/store"
)

// Limits caps what one token (or one signed-in person) may ask of the
// server, so a runaway client or a stolen secret can't starve the others.
// Host tokens (enrolment tokens and the ingest tokens enrolment issues)
// get their own, tighter limits: there is one per host, on machines the
// server trusts least, and an agent sends one snapshot every 10 minutes.
type Limits struct {
	// PerMinute is the request rate per token or person, with a burst of
	// one minute's worth. 0 turns it off.
	PerMinute int
	// HostPerMinute is the same for host tokens. 0 turns it off.
	HostPerMinute int
	// HostMaxBody caps a host token's request body, in bytes (every
	// request is capped at maxBody anyway). 0 leaves only that cap.
	HostMaxBody int64
}

// DefaultLimits: a minute's burst of 1200 covers an Ansible play's lookups
// over ~1,000 hosts; an agent makes a handful of requests per 10-minute
// run; a host's snapshot, packages included, is well under 1 MiB.
var DefaultLimits = Limits{PerMinute: 1200, HostPerMinute: 30, HostMaxBody: 8 << 20}

// WithLimits sets the per-token limits (DefaultLimits without it).
func WithLimits(l Limits) Option {
	return func(s *Server) { s.limits = l }
}

// isHostToken reports whether tok belongs to one host: an enrolment token,
// or an ingest token whose grant is scoped to one host, as enrolment issues.
func isHostToken(tok store.Token) bool {
	if tok.Grant == nil {
		return false
	}
	if tok.HasScope(store.ScopeEnrol) {
		return true
	}
	return tok.HasScope(store.ScopeIngest) && len(tok.Grant.Scope) == 1 && tok.Grant.Scope[store.EnrolScopeKey] != ""
}

// limit applies the request rate and body limits for key (a token or a
// person). It writes a 429 and reports false when the rate is exceeded.
func (s *Server) limit(w http.ResponseWriter, r *http.Request, key string, host bool) bool {
	perMinute := s.limits.PerMinute
	if host {
		perMinute = s.limits.HostPerMinute
		if s.limits.HostMaxBody > 0 && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.limits.HostMaxBody)
		}
	}
	if perMinute <= 0 {
		return true
	}
	if wait := s.rate.take(key, perMinute, time.Now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests,
			fmt.Sprintf("rate limit: %d requests a minute for this token", perMinute), nil)
		return false
	}
	return true
}

// rateLimiter is a token bucket per key, held in memory: each replica
// counts its own requests (ngcdb runs one today).
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// take spends one request from key's bucket, which holds perMinute and
// refills at perMinute a minute. It returns 0, or how long until a
// request would be allowed.
func (l *rateLimiter) take(key string, perMinute int, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]*bucket{}
	}
	capacity := float64(perMinute)
	perSecond := capacity / 60
	// A bucket idle for a minute is full again, so it can go: keeps the
	// map to the tokens active in the last minute or two.
	if now.Sub(l.swept) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > time.Minute {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: capacity, last: now}
		l.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(capacity, b.tokens+elapsed*perSecond)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return 0
	}
	return time.Duration((1 - b.tokens) / perSecond * float64(time.Second))
}
