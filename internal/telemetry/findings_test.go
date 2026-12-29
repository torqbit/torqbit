package telemetry

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/torqbit/torqbit/internal/audit"
)

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var out []string
	for line := range strings.Lines(w.Body.String()) {
		if strings.HasPrefix(line, "torqbit_findings_open") || strings.HasPrefix(line, "torqbit_estimated_savings_monthly") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "")
}

func TestOpenFindings(t *testing.T) {
	m := NewMetrics("test")
	if got := scrape(t, m); got != "" {
		t.Errorf("before the first audit: %s", got)
	}
	m.ObserveAudit(audit.Summarize([]audit.WasteFinding{
		{RuleID: "CLOUD-01", Severity: audit.SeverityMedium, MonthlySavingsUSD: 60},
		{RuleID: "CLOUD-01", Severity: audit.SeverityMedium, MonthlySavingsUSD: 70.5},
		{RuleID: "AI-03", Severity: audit.SeverityMedium},
	}, nil))
	want := `torqbit_estimated_savings_monthly 130.5
torqbit_findings_open{rule="AI-03",severity="medium"} 1
torqbit_findings_open{rule="CLOUD-01",severity="medium"} 2
`
	if got := scrape(t, m); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}

	// The database knows what was snoozed since.
	m.CountFindingsFrom(func(context.Context) ([]OpenFindings, error) {
		return []OpenFindings{{Rule: "CLOUD-01", Severity: "medium", Count: 1, SavingsUSD: 60}}, nil
	})
	if got := scrape(t, m); got != "torqbit_estimated_savings_monthly 60\ntorqbit_findings_open{rule=\"CLOUD-01\",severity=\"medium\"} 1\n" {
		t.Errorf("got\n%s", got)
	}
	m.CountFindingsFrom(func(context.Context) ([]OpenFindings, error) { return nil, errors.New("locked") })
	if got := scrape(t, m); got != "" {
		t.Errorf("a failing database must not fail the scrape or report old numbers: %s", got)
	}
	m.CountFindingsFrom(func(context.Context) ([]OpenFindings, error) { return nil, nil })
	if got := scrape(t, m); got != "torqbit_estimated_savings_monthly 0\n" {
		t.Errorf("got\n%s", got)
	}
}
