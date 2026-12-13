// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSignalsFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want Signals
		err  string
	}{
		{name: "nothing set", want: Signals{}},
		{name: "general endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://proxy.example.local:4317"},
			want: Signals{Traces: true, Metrics: true, Logs: true}},
		{name: "one signal off", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://p:4317", "OTEL_LOGS_EXPORTER": "none"},
			want: Signals{Traces: true, Metrics: true}},
		{name: "per-signal endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://p:4317"},
			want: Signals{Traces: true}},
		{name: "sdk disabled", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://p:4317", "OTEL_SDK_DISABLED": "true"},
			want: Signals{}},
		{name: "http protocol refused", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://p:4318", "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"},
			err: "only grpc"},
		{name: "other exporter refused", env: map[string]string{"OTEL_TRACES_EXPORTER": "zipkin"}, err: "only otlp or none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SignalsFromEnv(env(tc.env))
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	assert.Equal(t, "traces,logs", Signals{Traces: true, Logs: true}.String())
	assert.Equal(t, "none", Signals{}.String())
}

// prom collects from a private provider (not the globals) and renders it.
func prom(t *testing.T, record func(m metric.Meter)) string {
	t.Helper()
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	record(mp.Meter("test"))
	var rm metricdata.ResourceMetrics
	require.NoError(t, r.Collect(context.Background(), &rm))
	var b bytes.Buffer
	writePrometheus(&b, &rm)
	return b.String()
}

func TestPrometheusText(t *testing.T) {
	ctx := context.Background()
	out := prom(t, func(m metric.Meter) {
		c := must(m.Int64Counter("ngcdb.ingest.runs", metric.WithUnit("{run}"), metric.WithDescription("Runs.")))
		c.Add(ctx, 2, metric.WithAttributes(attribute.String("ngcdb.ingest.source", "agent"), attribute.String("ngcdb.ingest.status", "succeeded")))
		c.Add(ctx, 1, metric.WithAttributes(attribute.String("ngcdb.ingest.source", "say \"hi\"\\\n"), attribute.String("ngcdb.ingest.status", "failed")))
		h := must(m.Float64Histogram("http.server.request.duration", metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(0.1, 1)))
		h.Record(ctx, 0.05, metric.WithAttributes(attribute.String("http.route", "/api/cis/{id}")))
		h.Record(ctx, 0.5, metric.WithAttributes(attribute.String("http.route", "/api/cis/{id}")))
		h.Record(ctx, 5, metric.WithAttributes(attribute.String("http.route", "/api/cis/{id}")))
		u := must(m.Int64UpDownCounter("db.client.connection.count", metric.WithUnit("{connection}")))
		u.Add(ctx, 3, metric.WithAttributes(attribute.String("db.client.connection.state", "idle")))
		g := must(m.Float64Gauge("ngcdb.ingest.last_success.age", metric.WithUnit("s")))
		g.Record(ctx, 42.5)
	})
	// Sorted by OpenTelemetry name, points by their labels.
	want := `# TYPE db_client_connection_count gauge
db_client_connection_count{db_client_connection_state="idle"} 3
# TYPE http_server_request_duration_seconds histogram
http_server_request_duration_seconds_bucket{http_route="/api/cis/{id}",le="0.1"} 1
http_server_request_duration_seconds_bucket{http_route="/api/cis/{id}",le="1"} 2
http_server_request_duration_seconds_bucket{http_route="/api/cis/{id}",le="+Inf"} 3
http_server_request_duration_seconds_sum{http_route="/api/cis/{id}"} 5.55
http_server_request_duration_seconds_count{http_route="/api/cis/{id}"} 3
# TYPE ngcdb_ingest_last_success_age_seconds gauge
ngcdb_ingest_last_success_age_seconds 42.5
# HELP ngcdb_ingest_runs_total Runs.
# TYPE ngcdb_ingest_runs_total counter
ngcdb_ingest_runs_total{ngcdb_ingest_source="agent",ngcdb_ingest_status="succeeded"} 2
ngcdb_ingest_runs_total{ngcdb_ingest_source="say \"hi\"\\\n",ngcdb_ingest_status="failed"} 1
`
	assert.Equal(t, want, out)
}

func TestPromName(t *testing.T) {
	assert.Equal(t, "http_server_request_duration_seconds", promName("http.server.request.duration", "s"))
	assert.Equal(t, "ngcdb_db_pool_acquire_duration_seconds", promName("ngcdb.db.pool.acquire.duration", "s"))
	assert.Equal(t, "x_bytes", promName("x", "By"))
	assert.Equal(t, "already_seconds", promName("already_seconds", "s"))
	assert.Equal(t, "ngcdb_build_info", promName("ngcdb.build.info", "1"))
	assert.Equal(t, "_9lives_x", promName("9lives-x", ""))
}

func TestHandlerServesSetupMetrics(t *testing.T) {
	tel, err := Setup(context.Background(), env(nil), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	assert.False(t, tel.Signals.Any())

	rec := httptest.NewRecorder()
	tel.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	assert.Equal(t, 200, rec.Code)
	assert.Equal(t, "text/plain; version=0.0.4; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Contains(t, rec.Body.String(), "# TYPE ngcdb_build_info gauge\n")
	assert.Contains(t, rec.Body.String(), `ngcdb_build_info{commit=`)

	// Without OTLP logs the logger is the one given.
	base := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	assert.Same(t, base, tel.Logger(base))
}

func TestFanout(t *testing.T) {
	var a, b bytes.Buffer
	l := slog.New(fanout{
		slog.NewTextHandler(&a, &slog.HandlerOptions{Level: slog.LevelInfo}),
		slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelWarn}),
	}).With("k", "v")
	l.Info("hello")
	l.Warn("careful")
	assert.Contains(t, a.String(), "msg=hello k=v")
	assert.Contains(t, a.String(), "msg=careful k=v")
	assert.NotContains(t, b.String(), "hello")
	assert.Contains(t, b.String(), "msg=careful k=v")
}
