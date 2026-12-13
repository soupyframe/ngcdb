// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"sync/atomic"
	"time"
)

// SlowQuery is how long a SQL statement must take to get a span of its
// own. Faster ones are only counted on the request's span (QueryStats), so
// an ingest run of a few hundred statements stays readable: one request
// span with the statements worth looking at.
const SlowQuery = 5 * time.Millisecond

// QueryStats counts the SQL statements of one traced request: how many and
// how long they took in all, spans or not. Safe for concurrent use.
type QueryStats struct {
	count, nanos atomic.Int64
}

type queryStatsKey struct{}

// WithQueryStats returns a context that collects the statements run under
// it into the returned QueryStats.
func WithQueryStats(ctx context.Context) (context.Context, *QueryStats) {
	qs := &QueryStats{}
	return context.WithValue(ctx, queryStatsKey{}, qs), qs
}

// QueryStatsFrom is the QueryStats of ctx, or nil.
func QueryStatsFrom(ctx context.Context) *QueryStats {
	qs, _ := ctx.Value(queryStatsKey{}).(*QueryStats)
	return qs
}

// Add counts one statement. A nil QueryStats ignores it.
func (q *QueryStats) Add(d time.Duration) {
	if q == nil {
		return
	}
	q.count.Add(1)
	q.nanos.Add(int64(d))
}

// Count is how many statements were counted.
func (q *QueryStats) Count() int64 { return q.count.Load() }

// Duration is their time in all.
func (q *QueryStats) Duration() time.Duration { return time.Duration(q.nanos.Load()) }
