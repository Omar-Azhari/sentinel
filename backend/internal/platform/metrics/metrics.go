// Package metrics is a deliberately small Prometheus text-format registry
// (counters, gauges, fixed-bucket histograms with labels). It avoids pulling
// the full client library into a two-binary project; see docs/adr/0001.
package metrics

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
)

type Registry struct {
	mu      sync.Mutex
	metrics map[string]metric
	order   []string
}

type metric interface {
	write(w io.Writer, name string)
	help() string
	kind() string
}

func NewRegistry() *Registry { return &Registry{metrics: map[string]metric{}} }

func (r *Registry) register(name string, m metric) metric {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.metrics[name]; ok {
		return existing
	}
	r.metrics[name] = m
	r.order = append(r.order, name)
	return m
}

func labelKey(labels []string) string { return strings.Join(labels, "\x00") }

func formatLabels(names []string, values []string, extra ...string) string {
	if len(names) == 0 && len(extra) == 0 {
		return ""
	}
	parts := make([]string, 0, len(names)+1)
	for i, n := range names {
		v := ""
		if i < len(values) {
			v = values[i]
		}
		parts = append(parts, fmt.Sprintf(`%s=%q`, n, v))
	}
	for i := 0; i+1 < len(extra); i += 2 {
		parts = append(parts, fmt.Sprintf(`%s=%q`, extra[i], extra[i+1]))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// Counter ------------------------------------------------------------------

type Counter struct {
	helpText string
	labels   []string
	mu       sync.Mutex
	values   map[string]float64
	keys     map[string][]string
}

func (r *Registry) Counter(name, help string, labels ...string) *Counter {
	return r.register(name, &Counter{helpText: help, labels: labels, values: map[string]float64{}, keys: map[string][]string{}}).(*Counter)
}

func (c *Counter) Add(v float64, labelValues ...string) {
	k := labelKey(labelValues)
	c.mu.Lock()
	c.values[k] += v
	c.keys[k] = labelValues
	c.mu.Unlock()
}

func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }
func (c *Counter) help() string              { return c.helpText }
func (c *Counter) kind() string              { return "counter" }
func (c *Counter) write(w io.Writer, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range sortedKeys(c.values) {
		fmt.Fprintf(w, "%s%s %g\n", name, formatLabels(c.labels, c.keys[k]), c.values[k])
	}
}

// Gauge --------------------------------------------------------------------

type Gauge struct {
	helpText string
	labels   []string
	mu       sync.Mutex
	values   map[string]float64
	keys     map[string][]string
}

func (r *Registry) Gauge(name, help string, labels ...string) *Gauge {
	return r.register(name, &Gauge{helpText: help, labels: labels, values: map[string]float64{}, keys: map[string][]string{}}).(*Gauge)
}

func (g *Gauge) Set(v float64, labelValues ...string) {
	k := labelKey(labelValues)
	g.mu.Lock()
	g.values[k] = v
	g.keys[k] = labelValues
	g.mu.Unlock()
}

func (g *Gauge) Add(v float64, labelValues ...string) {
	k := labelKey(labelValues)
	g.mu.Lock()
	g.values[k] += v
	g.keys[k] = labelValues
	g.mu.Unlock()
}

func (g *Gauge) help() string { return g.helpText }
func (g *Gauge) kind() string { return "gauge" }
func (g *Gauge) write(w io.Writer, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range sortedKeys(g.values) {
		fmt.Fprintf(w, "%s%s %g\n", name, formatLabels(g.labels, g.keys[k]), g.values[k])
	}
}

// Histogram ----------------------------------------------------------------

type Histogram struct {
	helpText string
	labels   []string
	bounds   []float64
	mu       sync.Mutex
	series   map[string]*histSeries
}

type histSeries struct {
	labels []string
	counts []uint64
	sum    float64
	count  uint64
}

func (r *Registry) Histogram(name, help string, bounds []float64, labels ...string) *Histogram {
	return r.register(name, &Histogram{helpText: help, labels: labels, bounds: bounds, series: map[string]*histSeries{}}).(*Histogram)
}

func (h *Histogram) Observe(v float64, labelValues ...string) {
	k := labelKey(labelValues)
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.series[k]
	if !ok {
		s = &histSeries{labels: labelValues, counts: make([]uint64, len(h.bounds))}
		h.series[k] = s
	}
	for i, b := range h.bounds {
		if v <= b {
			s.counts[i]++
		}
	}
	s.sum += v
	s.count++
}

func (h *Histogram) help() string { return h.helpText }
func (h *Histogram) kind() string { return "histogram" }
func (h *Histogram) write(w io.Writer, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.series))
	for k := range h.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := h.series[k]
		for i, b := range h.bounds {
			fmt.Fprintf(w, "%s_bucket%s %d\n", name, formatLabels(h.labels, s.labels, "le", fmtFloat(b)), s.counts[i])
		}
		fmt.Fprintf(w, "%s_bucket%s %d\n", name, formatLabels(h.labels, s.labels, "le", "+Inf"), s.count)
		fmt.Fprintf(w, "%s_sum%s %g\n", name, formatLabels(h.labels, s.labels), s.sum)
		fmt.Fprintf(w, "%s_count%s %d\n", name, formatLabels(h.labels, s.labels), s.count)
	}
}

func fmtFloat(f float64) string {
	if f == math.Trunc(f) {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprintf("%g", f)
}

func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// WriteTo renders every metric in Prometheus text exposition format.
func (r *Registry) WriteText(w io.Writer) {
	r.mu.Lock()
	names := append([]string(nil), r.order...)
	ms := make([]metric, len(names))
	for i, n := range names {
		ms[i] = r.metrics[n]
	}
	r.mu.Unlock()
	for i, n := range names {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", n, ms[i].help(), n, ms[i].kind())
		ms[i].write(w, n)
	}
}

// Handler serves metrics; if token is non-empty it requires "Bearer <token>".
func (r *Registry) Handler(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if token != "" && req.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		r.WriteText(w)
	})
}

// DefaultLatencyBuckets are seconds.
var DefaultLatencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
