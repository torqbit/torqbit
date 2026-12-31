// Package telemetry exposes Prometheus metrics and optionally ships
// anonymized, aggregated cost metadata to Torqbit Cloud.
package telemetry

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/torqbit/torqbit/internal/audit"
)

const ns = "torqbit"

// Metrics records audit results.
type Metrics struct {
	reg *prometheus.Registry

	waste      *prometheus.GaugeVec
	findings   *prometheus.GaugeVec
	providerUp *prometheus.GaugeVec
	lastAudit  prometheus.Gauge
	totalWaste prometheus.Gauge
	open       *findingsCollector
}

// NewMetrics registers all collectors on a private registry.
func NewMetrics(version string) *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry()}
	f := func(c prometheus.Collector) { m.reg.MustRegister(c) }
	f(collectors.NewGoCollector())
	f(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	info := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "build_info", Help: "Torqbit build information.", ConstLabels: prometheus.Labels{"version": version}})
	info.Set(1)
	f(info)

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
