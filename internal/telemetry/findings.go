package telemetry

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/torqbit/torqbit/internal/audit"
)

// OpenFindings counts the open findings of one rule and severity.
type OpenFindings struct {
	Rule, Severity string
	Count          int
	SavingsUSD     float64 // a month
}

// findingsCollector exports the findings that still need attention. They come
// from the findings database at the time of the scrape, so snoozing or muting
// one counts at once. Without a database the last audit is used.
type findingsCollector struct {
	open    *prometheus.Desc
	savings *prometheus.Desc

	mu     sync.Mutex
	source func(context.Context) ([]OpenFindings, error)
	last   []OpenFindings
	ran    bool // an audit has finished
}

func newFindingsCollector() *findingsCollector {
	return &findingsCollector{
		open:    prometheus.NewDesc(ns+"_findings_open", "Open findings by rule and severity, without snoozed and muted ones.", []string{"rule", "severity"}, nil),
		savings: prometheus.NewDesc(ns+"_estimated_savings_monthly", "Estimated monthly savings of all open findings in USD.", nil, nil),
	}
}

// CountFindingsFrom makes the metrics of open findings read a database.
func (m *Metrics) CountFindingsFrom(source func(context.Context) ([]OpenFindings, error)) {
	m.open.mu.Lock()
	defer m.open.mu.Unlock()
	m.open.source = source
}

func (c *findingsCollector) observe(s *audit.AuditSummary) {
	type key struct{ rule, severity string }
	index := map[key]int{}
	var open []OpenFindings
	for _, f := range s.Findings {
		k := key{f.RuleID, string(cmp.Or(f.Severity, audit.SeverityFor(f.MonthlySavingsUSD)))}
		i, ok := index[k]
		if !ok {
			i = len(open)
			index[k] = i
			open = append(open, OpenFindings{Rule: k.rule, Severity: k.severity})
		}
		open[i].Count++
		open[i].SavingsUSD += f.MonthlySavingsUSD
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last, c.ran = open, true
}

// Describe implements prometheus.Collector.
func (c *findingsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.open
	ch <- c.savings
}

// Collect implements prometheus.Collector.
func (c *findingsCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	open, source, ran := c.last, c.source, c.ran
	c.mu.Unlock()
	if source != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		if open, err = source(ctx); err != nil {
			// An invalid metric would fail the scrape and hide the gateway metrics.
			slog.Warn("cannot count open findings for /metrics", "err", err)
			return
		}
	}
	if !ran && len(open) == 0 {
		return // nothing is known yet, which is not the same as no findings
	}
	total := 0.0
	for _, o := range open {
		total += o.SavingsUSD
		ch <- prometheus.MustNewConstMetric(c.open, prometheus.GaugeValue, float64(o.Count), o.Rule, o.Severity)
	}
	ch <- prometheus.MustNewConstMetric(c.savings, prometheus.GaugeValue, math.Round(total*100)/100)
}
