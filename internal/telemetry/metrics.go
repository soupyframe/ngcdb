// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Scope is the instrumentation scope of ngcdb's own metrics and spans.
const Scope = "github.com/soupyframe/ngcdb"

// The instruments come from the global meter provider, which delegates to
// the one Setup installs, so packages may record before or without Setup
// (tests record into a no-op provider).
var (
	meter = otel.Meter(Scope)

	httpDuration = must(meter.Float64Histogram("http.server.request.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Duration of API requests, by method, route pattern and status code."),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 30, 60, 120)))

	ingestRuns = must(meter.Int64Counter("ngcdb.ingest.runs",
		metric.WithUnit("{run}"),
		metric.WithDescription("Ingest runs finished, by source, mode and status (succeeded, partial, failed).")))
	ingestDuration = must(meter.Float64Histogram("ngcdb.ingest.run.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Duration of ingest runs, by source, mode and status."),
		metric.WithExplicitBucketBoundaries(0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120)))
	ingestItems = must(meter.Int64Counter("ngcdb.ingest.items",
		metric.WithUnit("{item}"),
		metric.WithDescription("Ingest items, by source and result (created, updated, unchanged, skipped, failed).")))

	failureReports = must(meter.Int64Counter("ngcdb.failure.reports",
		metric.WithUnit("{report}"),
		metric.WithDescription("Failure reports from monitoring systems, by source and outcome (added, refreshed, cleared).")))
	failureStorms = must(meter.Int64Counter("ngcdb.failure.storms",
		metric.WithUnit("{request}"),
		metric.WithDescription("Failure reports answered without impact because the source was over its storm limit.")))
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// RecordRequest records one API request. route is the pattern it matched
// without the method ("/api/cis/{id}"), or "" for none.
func RecordRequest(ctx context.Context, method, route string, status int, d time.Duration) {
	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", method),
		attribute.Int("http.response.status_code", status),
	}
	if route != "" {
		attrs = append(attrs, attribute.String("http.route", route))
	}
	httpDuration.Record(ctx, d.Seconds(), metric.WithAttributes(attrs...))
}

// IngestCounts are the item counts of one run.
type IngestCounts struct {
	Created, Updated, Unchanged, Skipped, Failed int
}

// RecordIngestRun records one finished ingest run.
func RecordIngestRun(ctx context.Context, source, mode, status string, d time.Duration, c IngestCounts) {
	run := metric.WithAttributes(
		attribute.String("ngcdb.ingest.source", source),
		attribute.String("ngcdb.ingest.mode", mode),
		attribute.String("ngcdb.ingest.status", status),
	)
	ingestRuns.Add(ctx, 1, run)
	ingestDuration.Record(ctx, d.Seconds(), run)
	for _, x := range []struct {
		result string
		n      int
	}{{"created", c.Created}, {"updated", c.Updated}, {"unchanged", c.Unchanged}, {"skipped", c.Skipped}, {"failed", c.Failed}} {
		if x.n > 0 {
			ingestItems.Add(ctx, int64(x.n), metric.WithAttributes(
				attribute.String("ngcdb.ingest.source", source),
				attribute.String("ngcdb.ingest.result", x.result)))
		}
	}
}

// RecordFailureReports records what a monitoring system's report did.
func RecordFailureReports(ctx context.Context, source string, added, refreshed, cleared int, storm bool) {
	for _, x := range []struct {
		outcome string
		n       int
	}{{"added", added}, {"refreshed", refreshed}, {"cleared", cleared}} {
		if x.n > 0 {
			failureReports.Add(ctx, int64(x.n), metric.WithAttributes(
				attribute.String("ngcdb.failure.source", source),
				attribute.String("ngcdb.failure.outcome", x.outcome)))
		}
	}
	if storm {
		failureStorms.Add(ctx, 1, metric.WithAttributes(attribute.String("ngcdb.failure.source", source)))
	}
}

// PoolStats is what RegisterPool reads from the database pool.
type PoolStats struct {
	Idle, Used, Max     int64
	Acquires, Waits     int64 // Waits: acquires that found no idle connection
	AcquireWaitDuration time.Duration
}

// RegisterPool reports the database connection pool, read on each
// collection.
func RegisterPool(stat func() PoolStats) error {
	count, err := meter.Int64ObservableUpDownCounter("db.client.connection.count",
		metric.WithUnit("{connection}"),
		metric.WithDescription("Database connections, by state (idle, used)."))
	if err != nil {
		return err
	}
	maxConns, err := meter.Int64ObservableUpDownCounter("db.client.connection.max",
		metric.WithUnit("{connection}"),
		metric.WithDescription("The most database connections the pool opens."))
	if err != nil {
		return err
	}
	acquires, err := meter.Int64ObservableCounter("ngcdb.db.pool.acquires",
		metric.WithUnit("{acquire}"),
		metric.WithDescription("Connections taken from the pool, by whether the caller had to wait (waited: true, false)."))
	if err != nil {
		return err
	}
	wait, err := meter.Float64ObservableCounter("ngcdb.db.pool.acquire.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Total time spent taking connections from the pool; rising fast means the pool is too small."))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := stat()
		o.ObserveInt64(count, s.Idle, metric.WithAttributes(attribute.String("db.client.connection.state", "idle")))
		o.ObserveInt64(count, s.Used, metric.WithAttributes(attribute.String("db.client.connection.state", "used")))
		o.ObserveInt64(maxConns, s.Max)
		o.ObserveInt64(acquires, s.Acquires-s.Waits, metric.WithAttributes(attribute.Bool("ngcdb.db.pool.waited", false)))
		o.ObserveInt64(acquires, s.Waits, metric.WithAttributes(attribute.Bool("ngcdb.db.pool.waited", true)))
		o.ObserveFloat64(wait, s.AcquireWaitDuration.Seconds())
		return nil
	}, count, maxConns, acquires, wait)
	return err
}

// RegisterIngestAge reports, per ingest source, how long ago its last run
// that committed (succeeded or partial) finished, read from the database
// on each collection, so a collector that stopped shows up on every
// replica and across restarts. last returns the finish times by source.
func RegisterIngestAge(last func(context.Context) (map[string]time.Time, error)) error {
	age, err := meter.Float64ObservableGauge("ngcdb.ingest.last_success.age",
		metric.WithUnit("s"),
		metric.WithDescription("Seconds since each ingest source's last committed run (succeeded or partial) finished."))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		times, err := last(ctx)
		if err != nil {
			return err
		}
		now := time.Now()
		for src, at := range times {
			o.ObserveFloat64(age, now.Sub(at).Seconds(), metric.WithAttributes(attribute.String("ngcdb.ingest.source", src)))
		}
		return nil
	}, age)
	return err
}

func registerBuildInfo(ver, commit string) error {
	info, err := meter.Int64ObservableGauge("ngcdb.build.info",
		metric.WithUnit("1"),
		metric.WithDescription("Always 1; the server's version and commit as attributes."))
	if err != nil {
		return err
	}
	attrs := metric.WithAttributes(attribute.String("version", ver), attribute.String("commit", commit))
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(info, 1, attrs)
		return nil
	}, info)
	return err
}
