// SPDX-License-Identifier: AGPL-3.0-only

// Package telemetry is the server's own OpenTelemetry: metrics always (read
// at /metrics in the Prometheus text format), and traces, metrics and logs
// pushed over OTLP/gRPC when an endpoint is configured, for an APM such as
// Zabbix 8's (its proxy receives OTLP/gRPC) or any OpenTelemetry Collector.
//
// Configuration is OpenTelemetry's own environment variables, so nothing here
// is ngcdb-specific: OTEL_EXPORTER_OTLP_ENDPOINT (or a per-signal
// OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT) turns export on;
// OTEL_{TRACES,METRICS,LOGS}_EXPORTER=none turns one signal off;
// OTEL_SDK_DISABLED=true turns all export off. The exporters read the rest
// (headers, TLS certificates, insecure, timeout), the SDK the sampler
// (OTEL_TRACES_SAMPLER) and the metric interval (OTEL_METRIC_EXPORT_INTERVAL),
// and the resource OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/soupyframe/ngcdb/internal/version"
)

// ServiceName is the default service.name; OTEL_SERVICE_NAME overrides it.
const ServiceName = "ngcdb"

// Signals says which signals are pushed over OTLP.
type Signals struct {
	Traces, Metrics, Logs bool
}

// Any is true when at least one signal is exported.
func (s Signals) Any() bool { return s.Traces || s.Metrics || s.Logs }

func (s Signals) String() string {
	var on []string
	for _, x := range []struct {
		name string
		on   bool
	}{{"traces", s.Traces}, {"metrics", s.Metrics}, {"logs", s.Logs}} {
		if x.on {
			on = append(on, x.name)
		}
	}
	if len(on) == 0 {
		return "none"
	}
	return strings.Join(on, ",")
}

// SignalsFromEnv reads which signals to export from OpenTelemetry's
// environment variables: a signal is on when the general or its own OTLP
// endpoint is set and its exporter is not "none"; OTEL_SDK_DISABLED=true
// turns all of them off. Exporters other than otlp are refused.
func SignalsFromEnv(getenv func(string) string) (Signals, error) {
	var s Signals
	if strings.EqualFold(strings.TrimSpace(getenv("OTEL_SDK_DISABLED")), "true") {
		return s, nil
	}
	general := getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != ""
	on := func(signal string) (bool, error) {
		switch exp := strings.ToLower(strings.TrimSpace(getenv("OTEL_" + signal + "_EXPORTER"))); exp {
		case "none":
			return false, nil
		case "", "otlp":
		default:
			return false, fmt.Errorf("OTEL_%s_EXPORTER: only otlp or none is supported, got %q", signal, exp)
		}
		if p := strings.ToLower(getenv("OTEL_EXPORTER_OTLP_" + signal + "_PROTOCOL")); p != "" && p != "grpc" {
			return false, fmt.Errorf("OTEL_EXPORTER_OTLP_%s_PROTOCOL: only grpc is supported, got %q", signal, p)
		}
		return general || getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") != "", nil
	}
	if p := strings.ToLower(getenv("OTEL_EXPORTER_OTLP_PROTOCOL")); p != "" && p != "grpc" {
		return s, fmt.Errorf("OTEL_EXPORTER_OTLP_PROTOCOL: only grpc is supported (Zabbix 8's receiver is OTLP/gRPC), got %q", p)
	}
	var err error
	if s.Traces, err = on("TRACES"); err != nil {
		return s, err
	}
	if s.Metrics, err = on("METRICS"); err != nil {
		return s, err
	}
	if s.Logs, err = on("LOGS"); err != nil {
		return s, err
	}
	return s, nil
}

// Telemetry holds the server's providers.
type Telemetry struct {
	Signals  Signals
	reader   *sdkmetric.ManualReader
	logs     *sdklog.LoggerProvider
	shutdown []func(context.Context) error
	once     sync.Once
}

// Setup builds the providers and installs them as OpenTelemetry's globals:
// a meter provider always (read by Handler), and OTLP exporters for the
// signals turned on. Exporters connect lazily, so an unreachable endpoint
// never stops the server; failed exports are reported through otel's error
// handler, which logs them to log.
func Setup(ctx context.Context, getenv func(string) string, log *slog.Logger) (*Telemetry, error) {
	signals, err := SignalsFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	if log != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
			log.Warn("telemetry export", "err", err)
		}))
	}
	v := version.Get()
	res, err := resource.New(ctx,
		// Defaults first: the environment's values are laid over them.
		resource.WithAttributes(
			attribute.String("service.name", ServiceName),
			attribute.String("service.version", v.Version),
		),
		resource.WithTelemetrySDK(),
		resource.WithHost(),
		resource.WithFromEnv(),
	)
	if err != nil && !errors.Is(err, resource.ErrPartialResource) {
		return nil, fmt.Errorf("telemetry resource: %w", err)
	}

	t := &Telemetry{Signals: signals, reader: sdkmetric.NewManualReader()}
	mopts := []sdkmetric.Option{sdkmetric.WithResource(res), sdkmetric.WithReader(t.reader)}
	if signals.Metrics {
		exp, err := otlpmetricgrpc.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("OTLP metric exporter: %w", err)
		}
		mopts = append(mopts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)))
	}
	mp := sdkmetric.NewMeterProvider(mopts...)
	t.shutdown = append(t.shutdown, mp.Shutdown)
	otel.SetMeterProvider(mp)

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if signals.Traces {
		exp, err := otlptracegrpc.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("OTLP trace exporter: %w", err)
		}
		tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(exp))
		t.shutdown = append(t.shutdown, tp.Shutdown)
		otel.SetTracerProvider(tp)
	}
	if signals.Logs {
		exp, err := otlploggrpc.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("OTLP log exporter: %w", err)
		}
		t.logs = sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)))
		t.shutdown = append(t.shutdown, t.logs.Shutdown)
	}
	if err := registerBuildInfo(v.Version, v.Commit); err != nil {
		return nil, err
	}
	return t, nil
}

// Logger returns base, also sending its records over OTLP when logs are
// exported. Records logged with a context carry its trace and span, so the
// APM links a request's log line to its trace.
func (t *Telemetry) Logger(base *slog.Logger) *slog.Logger {
	if t == nil || t.logs == nil {
		return base
	}
	return slog.New(fanout{base.Handler(), otelslog.NewHandler(ServiceName, otelslog.WithLoggerProvider(t.logs))})
}

// Handler serves the metrics in the Prometheus text format (version 0.0.4).
func (t *Telemetry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rm metricdata.ResourceMetrics
		if err := t.reader.Collect(r.Context(), &rm); err != nil {
			http.Error(w, "collect metrics: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		writePrometheus(w, &rm)
	})
}

// Shutdown flushes and stops the exporters; later calls do nothing.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	var errs []error
	t.once.Do(func() {
		for i := len(t.shutdown) - 1; i >= 0; i-- {
			errs = append(errs, t.shutdown[i](ctx))
		}
	})
	return errors.Join(errs...)
}

// fanout sends each record to every handler that takes its level.
type fanout []slog.Handler

func (f fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range f {
		if h.Enabled(ctx, r.Level) {
			errs = append(errs, h.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}

func (f fanout) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (f fanout) WithGroup(name string) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(name)
	}
	return out
}
