package telemetry

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var defaultLatencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

type histSeries struct {
	labels map[string]string
	counts []uint64
	sum    float64
	total  uint64
}

type metricFamily struct {
	help       string
	metricType string
	values     map[string]labeledValue
	hists      map[string]*histSeries
}

type labeledValue struct {
	labels map[string]string
	val    float64
}

// Registry is a zero-dependency, concurrency-safe Prometheus 0.0.4 metrics registry.
type Registry struct {
	mu       sync.RWMutex
	families map[string]*metricFamily
	buckets  []float64
}

// NewRegistry creates a pre-registered Prometheus metrics registry for routevcr.
func NewRegistry() *Registry {
	r := &Registry{
		families: make(map[string]*metricFamily),
		buckets:  defaultLatencyBuckets,
	}
	r.define("routevcr_requests_total", "counter", "Total HTTP inference requests processed by routevcr.")
	r.define("routevcr_request_duration_seconds", "histogram", "End-to-end request duration in seconds by provider and endpoint.")
	r.define("routevcr_ttft_seconds", "histogram", "Time to first SSE chunk in seconds by provider.")
	r.define("routevcr_tokens_total", "counter", "Total tokens processed by virtual key, model, and direction.")
	r.define("routevcr_spend_usd_total", "counter", "Cumulative USD spend tracked by virtual key and model.")
	r.define("routevcr_failovers_total", "counter", "Total upstream failovers triggered by error or stream stall.")
	r.define("routevcr_budget_rejections_total", "counter", "Total requests rejected by budget or rate circuit breakers.")
	r.define("routevcr_vcr_events_total", "counter", "Total VCR cassette hits, misses, and recordings.")
	r.define("routevcr_provider_healthy", "gauge", "Current upstream provider circuit breaker health (1=healthy, 0=open).")
	return r
}

func (r *Registry) define(name, mtype, help string) {
	r.families[name] = &metricFamily{
		help:       help,
		metricType: mtype,
		values:     make(map[string]labeledValue),
		hists:      make(map[string]*histSeries),
	}
}

// IncCounter increments a named counter series by delta.
func (r *Registry) IncCounter(name string, labels map[string]string, delta float64) {
	if delta == 0 {
		return
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam, ok := r.families[name]
	if !ok {
		return
	}
	entry, exists := fam.values[key]
	if !exists {
		entry = labeledValue{labels: cloneLabels(labels)}
	}
	entry.val += delta
	fam.values[key] = entry
}

// SetGauge sets a named gauge series to val.
func (r *Registry) SetGauge(name string, labels map[string]string, val float64) {
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam, ok := r.families[name]
	if !ok {
		return
	}
	fam.values[key] = labeledValue{labels: cloneLabels(labels), val: val}
}

// ObserveHistogram records a sample in seconds into a histogram series.
func (r *Registry) ObserveHistogram(name string, labels map[string]string, seconds float64) {
	if math.IsNaN(seconds) || seconds < 0 {
		seconds = 0
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam, ok := r.families[name]
	if !ok {
		return
	}
	hs, exists := fam.hists[key]
	if !exists {
		hs = &histSeries{
			labels: cloneLabels(labels),
			counts: make([]uint64, len(r.buckets)),
		}
		fam.hists[key] = hs
	}
	for i, b := range r.buckets {
		if seconds <= b {
			hs.counts[i]++
		}
	}
	hs.sum += seconds
	hs.total++
}

// WritePrometheus writes all registered metrics in Prometheus text exposition format 0.0.4.
func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.families))
	for name := range r.families {
		names = append(names, name)
	}
	sort.Strings(names)

	var sb strings.Builder
	for _, name := range names {
		fam := r.families[name]
		sb.WriteString("# HELP ")
		sb.WriteString(name)
		sb.WriteByte(' ')
		sb.WriteString(fam.help)
		sb.WriteByte('\n')
		sb.WriteString("# TYPE ")
		sb.WriteString(name)
		sb.WriteByte(' ')
		sb.WriteString(fam.metricType)
		sb.WriteByte('\n')

		if fam.metricType == "histogram" {
			keys := make([]string, 0, len(fam.hists))
			for k := range fam.hists {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				hs := fam.hists[k]
				for i, bound := range r.buckets {
					lbl := cloneLabels(hs.labels)
					lbl["le"] = strconv.FormatFloat(bound, 'f', -1, 64)
					sb.WriteString(name)
					sb.WriteString("_bucket")
					sb.WriteString(formatLabels(lbl))
					sb.WriteByte(' ')
					sb.WriteString(strconv.FormatUint(hs.counts[i], 10))
					sb.WriteByte('\n')
				}
				infLbl := cloneLabels(hs.labels)
				infLbl["le"] = "+Inf"
				sb.WriteString(name)
				sb.WriteString("_bucket")
				sb.WriteString(formatLabels(infLbl))
				sb.WriteByte(' ')
				sb.WriteString(strconv.FormatUint(hs.total, 10))
				sb.WriteByte('\n')

				sb.WriteString(name)
				sb.WriteString("_sum")
				sb.WriteString(formatLabels(hs.labels))
				sb.WriteByte(' ')
				sb.WriteString(strconv.FormatFloat(hs.sum, 'f', 6, 64))
				sb.WriteByte('\n')

				sb.WriteString(name)
				sb.WriteString("_count")
				sb.WriteString(formatLabels(hs.labels))
				sb.WriteByte(' ')
				sb.WriteString(strconv.FormatUint(hs.total, 10))
				sb.WriteByte('\n')
			}
			continue
		}

		keys := make([]string, 0, len(fam.values))
		for k := range fam.values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			entry := fam.values[k]
			sb.WriteString(name)
			sb.WriteString(formatLabels(entry.labels))
			sb.WriteByte(' ')
			sb.WriteString(strconv.FormatFloat(entry.val, 'f', -1, 64))
			sb.WriteByte('\n')
		}
	}

	_, err := io.WriteString(w, sb.String())
	return err
}

// Handler returns an http.Handler serving /metrics in Prometheus exposition format.
func (r *Registry) Handler(refreshFn func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if refreshFn != nil {
			refreshFn()
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		if err := r.WritePrometheus(w); err != nil {
			http.Error(w, fmt.Sprintf("metrics error: %v", err), http.StatusInternalServerError)
		}
	})
}

func labelKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte('\x00')
		}
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(labels[k])
	}
	return sb.String()
}

func cloneLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func formatLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(k)
		sb.WriteString(`="`)
		sb.WriteString(escapeLabelValue(labels[k]))
		sb.WriteByte('"')
	}
	sb.WriteByte('}')
	return sb.String()
}

func escapeLabelValue(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	return v
}
