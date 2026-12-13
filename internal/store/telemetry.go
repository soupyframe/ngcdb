// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/soupyframe/ngcdb/internal/telemetry"
)

// queryTracer traces the SQL statements run inside a sampled request: a
// slow one (telemetry.SlowQuery or longer) or a failed one gets a span of
// its own, with the statement's text (never its arguments), and every one
// is counted on the request's span (telemetry.QueryStats). A request of a
// few hundred fast statements (an ingest run) is so one span with the
// statements worth looking at, not hundreds. Statements outside a sampled
// request (start-up, migrations) are not looked at, so tracing costs
// nothing when it is off. The savepoint around each ingest item
// (SAVEPOINT, RELEASE) is counted but never a span.
type queryTracer struct {
	tracer trace.Tracer
	now    func() time.Time
}

func newQueryTracer() queryTracer {
	return queryTracer{tracer: otel.Tracer(telemetry.Scope), now: time.Now}
}

// maxQueryText caps the statement text on a span.
const maxQueryText = 2048

// queryStart is what TraceQueryStart leaves for TraceQueryEnd. Its key
// marks a statement this tracer looked at, so TraceQueryEnd never touches
// the request's own span.
type queryStart struct {
	sql   string
	start time.Time
}

type queryStartKey struct{}

func (t queryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !trace.SpanFromContext(ctx).SpanContext().IsSampled() {
		return ctx
	}
	return context.WithValue(ctx, queryStartKey{}, queryStart{sql: data.SQL, start: t.now()})
}

func (t queryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	q, ok := ctx.Value(queryStartKey{}).(queryStart)
	if !ok {
		return
	}
	end := t.now()
	took := end.Sub(q.start)
	telemetry.QueryStatsFrom(ctx).Add(took)

	sql := strings.TrimSpace(q.sql)
	op := strings.ToUpper(firstWord(sql))
	if op == "SAVEPOINT" || op == "RELEASE" || (data.Err == nil && took < telemetry.SlowQuery) {
		return
	}
	if len(sql) > maxQueryText {
		sql = sql[:maxQueryText]
	}
	// Started after the fact, at the statement's own start time.
	_, span := t.tracer.Start(ctx, op, trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(q.start), trace.WithAttributes(
		attribute.String("db.system.name", "postgresql"),
		attribute.String("db.operation.name", op),
		attribute.String("db.query.text", sql),
	))
	if data.Err != nil {
		span.RecordError(data.Err)
		span.SetStatus(codes.Error, "query failed")
	} else {
		span.SetAttributes(attribute.Int64("db.response.returned_rows", data.CommandTag.RowsAffected()))
	}
	span.End(trace.WithTimestamp(end))
}

// firstWord is the statement's first keyword: SELECT, INSERT, WITH, …
func firstWord(sql string) string {
	if i := strings.IndexAny(sql, " \t\n("); i > 0 {
		return sql[:i]
	}
	return sql
}

// PoolStats reads the connection pool's counters for telemetry.
func (s *Store) PoolStats() telemetry.PoolStats {
	st := s.pool.Stat()
	return telemetry.PoolStats{
		Idle:                int64(st.IdleConns()),
		Used:                int64(st.AcquiredConns()),
		Max:                 int64(st.MaxConns()),
		Acquires:            st.AcquireCount(),
		Waits:               st.EmptyAcquireCount(),
		AcquireWaitDuration: st.AcquireDuration(),
	}
}

// LastIngestSuccess is when each ingest source's newest committed run
// (succeeded or partial) finished. It walks ingest_run_source_idx one
// source at a time (a loose index scan), so it stays cheap however many
// runs are kept.
func (s *Store) LastIngestSuccess(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.db.Query(ctx, `
WITH RECURSIVE src AS (
  (SELECT source FROM ingest_run ORDER BY source LIMIT 1)
  UNION ALL
  SELECT (SELECT r.source FROM ingest_run r WHERE r.source > src.source ORDER BY r.source LIMIT 1)
  FROM src WHERE src.source IS NOT NULL
)
SELECT src.source, last.finished_at
FROM src
CROSS JOIN LATERAL (
  SELECT r.finished_at FROM ingest_run r
  WHERE r.source = src.source AND r.status IN ($1, $2) AND r.finished_at IS NOT NULL
  ORDER BY r.started_at DESC LIMIT 1
) last
WHERE src.source IS NOT NULL`, RunSucceeded, RunPartial)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for rows.Next() {
		var src string
		var at time.Time
		if err := rows.Scan(&src, &at); err != nil {
			return nil, err
		}
		out[src] = at
	}
	return out, rows.Err()
}
