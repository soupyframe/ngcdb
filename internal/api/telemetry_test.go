// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Each API request is a span named by its route, continuing the caller's
// trace, and a duration sample by route and status; probes and /metrics
// (served without a token) are neither.
func TestRequestTelemetry(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetTextMapPropagator(propagation.TraceContext{}) // as telemetry.Setup does
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	metrics := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok_total 1\n")) })
	s := New(nil, nil, WithMetrics(metrics))

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "ok_total 1\n", rec.Body.String(), "no token needed")

	req := httptest.NewRequest("GET", "/api/v1/version", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	ended := spans.Ended()
	require.Len(t, ended, 1, "one span, for the API request only")
	sp := ended[0]
	assert.Equal(t, "GET /api/version", sp.Name())
	assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", sp.SpanContext().TraceID().String(), "the caller's trace continues")
	attrs := map[attribute.Key]attribute.Value{}
	for _, a := range sp.Attributes() {
		attrs[a.Key] = a.Value
	}
	assert.Equal(t, "/api/version", attrs["http.route"].AsString())
	assert.Equal(t, int64(401), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, "/api/v1/version", attrs["url.path"].AsString())

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var points []metricdata.HistogramDataPoint[float64]
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "http.server.request.duration" {
				points = m.Data.(metricdata.Histogram[float64]).DataPoints
			}
		}
	}
	require.Len(t, points, 1)
	route, _ := points[0].Attributes.Value("http.route")
	status, _ := points[0].Attributes.Value("http.response.status_code")
	assert.Equal(t, "/api/version", route.AsString())
	assert.Equal(t, int64(401), status.AsInt64())
	assert.Equal(t, uint64(1), points[0].Count)
}
