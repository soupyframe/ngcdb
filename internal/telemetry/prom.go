// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// writePrometheus writes metrics in the Prometheus text exposition format
// (0.0.4), with OpenTelemetry's naming rules for it: dots become
// underscores, the unit is a suffix (s → _seconds, By → _bytes; an
// annotation such as {run} or 1 adds none), monotonic sums are counters
// ending in _total, other sums and gauges are gauges, and histograms have
// _bucket, _sum and _count. Written here instead of with the Prometheus
// client library, which ngcdb does not otherwise need. Output is sorted, so
// it is the same for the same values.
func writePrometheus(out io.Writer, rm *metricdata.ResourceMetrics) {
	w := bufio.NewWriter(out)
	defer w.Flush()
	var all []metricdata.Metrics
	for _, sm := range rm.ScopeMetrics {
		all = append(all, sm.Metrics...)
	}
	slices.SortStableFunc(all, func(a, b metricdata.Metrics) int { return strings.Compare(a.Name, b.Name) })
	for _, m := range all {
		writeMetric(w, m)
	}
}

func writeMetric(w *bufio.Writer, m metricdata.Metrics) {
	base := promName(m.Name, m.Unit)
	header := func(name, typ string) {
		if m.Description != "" {
			fmt.Fprintf(w, "# HELP %s %s\n", name, escapeHelp(m.Description))
		}
		fmt.Fprintf(w, "# TYPE %s %s\n", name, typ)
	}
	switch d := m.Data.(type) {
	case metricdata.Sum[int64]:
		name, typ := sumName(base, d.IsMonotonic)
		header(name, typ)
		writePoints(w, name, d.DataPoints)
	case metricdata.Sum[float64]:
		name, typ := sumName(base, d.IsMonotonic)
		header(name, typ)
		writePoints(w, name, d.DataPoints)
	case metricdata.Gauge[int64]:
		header(base, "gauge")
		writePoints(w, base, d.DataPoints)
	case metricdata.Gauge[float64]:
		header(base, "gauge")
		writePoints(w, base, d.DataPoints)
	case metricdata.Histogram[int64]:
		header(base, "histogram")
		writeHistogram(w, base, d.DataPoints)
	case metricdata.Histogram[float64]:
		header(base, "histogram")
		writeHistogram(w, base, d.DataPoints)
	}
}

func sumName(base string, monotonic bool) (string, string) {
	if monotonic {
		return base + "_total", "counter"
	}
	return base, "gauge"
}

func writePoints[N int64 | float64](w *bufio.Writer, name string, pts []metricdata.DataPoint[N]) {
	pts = slices.Clone(pts)
	slices.SortFunc(pts, func(a, b metricdata.DataPoint[N]) int {
		return strings.Compare(labels(a.Attributes, ""), labels(b.Attributes, ""))
	})
	for _, p := range pts {
		fmt.Fprintf(w, "%s%s %s\n", name, labels(p.Attributes, ""), formatFloat(float64(p.Value)))
	}
}

func writeHistogram[N int64 | float64](w *bufio.Writer, name string, pts []metricdata.HistogramDataPoint[N]) {
	pts = slices.Clone(pts)
	slices.SortFunc(pts, func(a, b metricdata.HistogramDataPoint[N]) int {
		return strings.Compare(labels(a.Attributes, ""), labels(b.Attributes, ""))
	})
	for _, p := range pts {
		var cum uint64
		for i, bound := range p.Bounds {
			if i < len(p.BucketCounts) {
				cum += p.BucketCounts[i]
			}
			fmt.Fprintf(w, "%s_bucket%s %d\n", name, labels(p.Attributes, formatFloat(bound)), cum)
		}
		fmt.Fprintf(w, "%s_bucket%s %d\n", name, labels(p.Attributes, "+Inf"), p.Count)
		fmt.Fprintf(w, "%s_sum%s %s\n", name, labels(p.Attributes, ""), formatFloat(float64(p.Sum)))
		fmt.Fprintf(w, "%s_count%s %d\n", name, labels(p.Attributes, ""), p.Count)
	}
}

// labels renders a label set, with le added for a histogram bucket.
func labels(set attribute.Set, le string) string {
	type kv struct{ k, v string }
	var kvs []kv
	for _, a := range set.ToSlice() {
		kvs = append(kvs, kv{sanitize(string(a.Key)), a.Value.Emit()})
	}
	if le != "" {
		kvs = append(kvs, kv{"le", le})
	}
	if len(kvs) == 0 {
		return ""
	}
	slices.SortStableFunc(kvs, func(a, b kv) int { return strings.Compare(a.k, b.k) })
	var b strings.Builder
	b.WriteByte('{')
	for i, x := range kvs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(x.k)
		b.WriteString(`="`)
		b.WriteString(escapeLabel(x.v))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

// promName turns an OpenTelemetry name and unit into a Prometheus name.
func promName(name, unit string) string {
	n := sanitize(name)
	suffix := ""
	switch unit {
	case "s":
		suffix = "seconds"
	case "ms":
		suffix = "milliseconds"
	case "By":
		suffix = "bytes"
	}
	if suffix != "" && !strings.HasSuffix(n, "_"+suffix) {
		n += "_" + suffix
	}
	return n
}

// sanitize keeps [a-zA-Z0-9_] and replaces anything else with an
// underscore; a leading digit gets one in front.
func sanitize(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r >= '0' && r <= '9' && i > 0:
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteString("_")
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func formatFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+Inf"
	case math.IsInf(f, -1):
		return "-Inf"
	case math.IsNaN(f):
		return "NaN"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

var (
	labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
)

func escapeLabel(s string) string { return labelEscaper.Replace(s) }
func escapeHelp(s string) string  { return helpEscaper.Replace(s) }
