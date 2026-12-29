// Package telemetry exposes Prometheus metrics and optionally ships
// anonymized, aggregated cost metadata to Torqbit Cloud.
package telemetry

import (
	"net/http"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/torqbit/torqbit/internal/audit"
	"github.com/torqbit/torqbit/internal/gateway"
)

const ns = "torqbit"

// maxModelLabels caps distinct model label values; callers control the
// model string, so unbounded values would explode series cardinality.
const maxModelLabels = 200

// Metrics implements gateway.Recorder and records audit results.
type Metrics struct {
	reg *prometheus.Registry

	requests  *prometheus.CounterVec
	tokens    *prometheus.CounterVec
	cost      *prometheus.CounterVec
	throttled *prometheus.CounterVec
	fallbacks *prometheus.CounterVec
	cache     *prometheus.CounterVec
	latency   *prometheus.HistogramVec

	waste      *prometheus.GaugeVec
	findings   *prometheus.GaugeVec
	providerUp *prometheus.GaugeVec
	lastAudit  prometheus.Gauge
	totalWaste prometheus.Gauge
	open       *findingsCollector

	modelsMu sync.Mutex
	models   map[string]bool
}

// NewMetrics registers all collectors on a private registry.
func NewMetrics(version string) *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry(), models: map[string]bool{}}
	f := func(c prometheus.Collector) { m.reg.MustRegister(c) }
	f(collectors.NewGoCollector())
	f(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	info := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "build_info", Help: "Torqbit build information.", ConstLabels: prometheus.Labels{"version": version}})
	info.Set(1)
	f(info)

	m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "gateway", Name: "requests_total", Help: "AI gateway requests by team, model and HTTP status."}, []string{"team", "model", "status"})
	m.tokens = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "gateway", Name: "tokens_total", Help: "Tokens consumed by team, model and type (prompt|completion)."}, []string{"team", "model", "type"})
	m.cost = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "gateway", Name: "cost_usd_total", Help: "Estimated LLM spend in USD."}, []string{"team", "model"})
	m.throttled = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "gateway", Name: "throttled_requests_total", Help: "Requests that hit a limit (before or without fallback)."}, []string{"team", "model", "limit"})
	m.fallbacks = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "gateway", Name: "fallbacks_total", Help: "Requests rerouted to a fallback model."}, []string{"team", "from_model", "to_model", "reason"})
	m.cache = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "gateway", Name: "cache_lookups_total", Help: "Prompt cache lookups by result."}, []string{"result"})
	m.latency = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Subsystem: "gateway", Name: "request_duration_seconds", Help: "End-to-end request latency.",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 40, 80}}, []string{"upstream", "stream"})
	for _, c := range []prometheus.Collector{m.requests, m.tokens, m.cost, m.throttled, m.fallbacks, m.cache, m.latency} {
		f(c)
	}

	m.waste = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Subsystem: "audit", Name: "monthly_waste_usd", Help: "Potential monthly savings found by the last audit."}, []string{"provider", "category"})
	m.findings = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Subsystem: "audit", Name: "findings", Help: "Number of findings in the last audit."}, []string{"provider", "category", "severity"})
	m.providerUp = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Subsystem: "audit", Name: "provider_up", Help: "1 if the provider scan succeeded, 0 if it failed, -1 if skipped."}, []string{"provider"})
	m.lastAudit = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Subsystem: "audit", Name: "last_run_timestamp_seconds", Help: "Unix time of the last completed audit."})
	m.totalWaste = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Subsystem: "audit", Name: "total_monthly_waste_usd", Help: "Total potential monthly savings."})
	m.open = newFindingsCollector()
	for _, c := range []prometheus.Collector{m.waste, m.findings, m.providerUp, m.lastAudit, m.totalWaste, m.open} {
		f(c)
	}
	return m
}

// Registry exposes the registry for additional collectors.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// Handler serves /metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{Registry: m.reg})
}

func (m *Metrics) model(name string) string {
	m.modelsMu.Lock()
	defer m.modelsMu.Unlock()
	if m.models[name] {
		return name
	}
	if len(m.models) >= maxModelLabels {
		return "other"
	}
	m.models[name] = true
	return name
}

// RequestCompleted implements gateway.Recorder.
func (m *Metrics) RequestCompleted(e gateway.RequestEvent) {
	model := m.model(e.Model)
	m.requests.WithLabelValues(e.Team, model, strconv.Itoa(e.Status)).Inc()
	if e.PromptTokens > 0 {
		m.tokens.WithLabelValues(e.Team, model, "prompt").Add(float64(e.PromptTokens))
	}
	if e.CompletionTokens > 0 {
		m.tokens.WithLabelValues(e.Team, model, "completion").Add(float64(e.CompletionTokens))
	}
	if e.CostUSD > 0 {
		m.cost.WithLabelValues(e.Team, model).Add(e.CostUSD)
	}
	if e.Upstream != "" {
		m.latency.WithLabelValues(e.Upstream, strconv.FormatBool(e.Streamed)).Observe(e.Latency.Seconds())
	}
}

// Throttled implements gateway.Recorder.
func (m *Metrics) Throttled(team, model string, l gateway.LimitKind) {
	m.throttled.WithLabelValues(team, m.model(model), string(l)).Inc()
}

// Fallback implements gateway.Recorder.
func (m *Metrics) Fallback(team, from, to string, reason gateway.LimitKind) {
	m.fallbacks.WithLabelValues(team, m.model(from), m.model(to), string(reason)).Inc()
}

// CacheLookup implements gateway.Recorder.
func (m *Metrics) CacheLookup(hit bool) {
	r := "miss"
	if hit {
		r = "hit"
	}
	m.cache.WithLabelValues(r).Inc()
}

// ObserveAudit replaces audit gauges with the latest summary.
func (m *Metrics) ObserveAudit(s *audit.AuditSummary) {
	m.waste.Reset()
	m.findings.Reset()
	for _, f := range s.Findings {
		m.waste.WithLabelValues(string(f.Provider), string(f.Category)).Add(f.MonthlySavingsUSD)
		m.findings.WithLabelValues(string(f.Provider), string(f.Category), string(f.Severity)).Inc()
	}
	for _, p := range s.Providers {
		v := 0.0
		switch p.Status {
		case audit.StatusOK:
			v = 1
		case audit.StatusSkipped:
			v = -1
		}
		m.providerUp.WithLabelValues(string(p.Provider)).Set(v)
	}
	m.totalWaste.Set(s.TotalMonthlySavingsUSD)
	m.lastAudit.Set(float64(s.GeneratedAt.Unix()))
	m.open.observe(s)
}

// UsageCollector exports month-to-date spend and current window usage.
type UsageCollector struct {
	snapshot func() []gateway.Usage
	spend    *prometheus.Desc
	tpm      *prometheus.Desc
	tph      *prometheus.Desc
}

// NewUsageCollector wraps a usage snapshot function.
func NewUsageCollector(snapshot func() []gateway.Usage) *UsageCollector {
	return &UsageCollector{
		snapshot: snapshot,
		spend:    prometheus.NewDesc(ns+"_gateway_month_spend_usd", "Month-to-date spend counted against the budget.", []string{"team", "model"}, nil),
		tpm:      prometheus.NewDesc(ns+"_gateway_tokens_last_minute", "Tokens in the sliding one-minute window.", []string{"team", "model"}, nil),
		tph:      prometheus.NewDesc(ns+"_gateway_tokens_last_hour", "Tokens in the sliding one-hour window.", []string{"team", "model"}, nil),
	}
}

// Describe implements prometheus.Collector.
func (c *UsageCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.spend
	ch <- c.tpm
	ch <- c.tph
}

// Collect implements prometheus.Collector.
func (c *UsageCollector) Collect(ch chan<- prometheus.Metric) {
	for _, u := range c.snapshot() {
		ch <- prometheus.MustNewConstMetric(c.spend, prometheus.GaugeValue, u.MonthSpendUSD, u.Team, u.Model)
		ch <- prometheus.MustNewConstMetric(c.tpm, prometheus.GaugeValue, float64(u.TokensLastMinute), u.Team, u.Model)
		ch <- prometheus.MustNewConstMetric(c.tph, prometheus.GaugeValue, float64(u.TokensLastHour), u.Team, u.Model)
	}
}
