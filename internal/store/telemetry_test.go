// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/soupyframe/ngcdb/internal/telemetry"
)

// In a traced request a slow or failed statement is a child span and every
// one is counted on the request; one outside a request, a fast one, or a
// per-item savepoint makes no span, and none ends the request's span.
func TestQueryTracer(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	clock := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	qt := queryTracer{tracer: tp.Tracer("test"), now: func() time.Time { return clock }}

	run := func(ctx context.Context, sql string, took time.Duration, err error) {
		ctx = qt.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: sql})
		clock = clock.Add(took)
		qt.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("SELECT 2"), Err: err})
	}
	slow := telemetry.SlowQuery

	run(context.Background(), "SELECT 1", slow, nil)
	assert.Empty(t, rec.Ended(), "no request, no span")

	ctx, req := tp.Tracer("test").Start(context.Background(), "GET /api/cis")
	ctx, stats := telemetry.WithQueryStats(ctx)
	run(ctx, "SAVEPOINT sp1", slow, nil)
	run(ctx, "RELEASE SAVEPOINT sp1", slow, nil)
	run(ctx, "SELECT name FROM ci WHERE id = $1", time.Millisecond, nil)
	assert.Empty(t, rec.Ended(), "savepoints and fast statements make no span and leave the request's open")
	assert.True(t, req.IsRecording())

	begin := clock
	run(ctx, "\n  select id\nFROM ci WHERE id = $1", slow, nil)
	run(ctx, "INSERT INTO ci(name) VALUES ($1)", time.Millisecond, errors.New("duplicate key"))
	req.End()

	assert.Equal(t, int64(5), stats.Count())
	assert.Equal(t, 3*slow+2*time.Millisecond, stats.Duration())

	ended := rec.Ended()
	require.Len(t, ended, 3)
	sel, ins := ended[0], ended[1]
	assert.Equal(t, "SELECT", sel.Name())
	assert.Equal(t, req.SpanContext().SpanID(), sel.Parent().SpanID())
	assert.Equal(t, begin, sel.StartTime())
	assert.Equal(t, begin.Add(slow), sel.EndTime())
	assert.Contains(t, sel.Attributes(), attribute.String("db.query.text", "select id\nFROM ci WHERE id = $1"))
	assert.Contains(t, sel.Attributes(), attribute.Int64("db.response.returned_rows", 2))
	assert.Equal(t, "INSERT", ins.Name(), "a failed statement has a span however fast")
	assert.Equal(t, codes.Error, ins.Status().Code)
	assert.Equal(t, "GET /api/cis", ended[2].Name())
}
