package telemetry

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/torqbit/torqbit/internal/audit"
	"github.com/torqbit/torqbit/internal/gateway"
)

func TestMetricsEndpoint(t *testing.T) {
	m := NewMetrics("test")
	m.RequestCompleted(gateway.RequestEvent{Team: "search", Model: "gpt-4o", Upstream: "openai", Status: 200, PromptTokens: 10, CompletionTokens: 5, CostUSD: 0.01, Latency: time.Second})
	m.Throttled("search", "gpt-4o", gateway.LimitTPM)
	m.Fallback("search", "gpt-4o", "gpt-4o-mini", gateway.LimitTPM)
	m.CacheLookup(true)
	m.ObserveAudit(audit.Summarize([]audit.WasteFinding{{Provider: audit.ProviderAWS, Category: audit.CategoryVMIdle, MonthlySavingsUSD: 42}},
		[]audit.ProviderStatus{{Provider: audit.ProviderAWS, Status: audit.StatusOK}}))
	m.Registry().MustRegister(NewUsageCollector(func() []gateway.Usage {
		return []gateway.Usage{{Team: "search", Model: "gpt-4o", MonthSpendUSD: 3.5, TokensLastMinute: 10}}
	}))

	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, want := range []string{
		`torqbit_gateway_tokens_total{model="gpt-4o",team="search",type="prompt"} 10`,
		`torqbit_gateway_throttled_requests_total{limit="tpm",model="gpt-4o",team="search"} 1`,
		`torqbit_gateway_fallbacks_total{from_model="gpt-4o",reason="tpm",team="search",to_model="gpt-4o-mini"} 1`,
		`torqbit_gateway_cache_lookups_total{result="hit"} 1`,
		`torqbit_audit_monthly_waste_usd{category="vm-downsize",provider="aws"} 42`,
		`torqbit_gateway_month_spend_usd{model="gpt-4o",team="search"} 3.5`,
		`torqbit_build_info{version="test"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %s", want)
		}
	}
}

func TestModelLabelCardinalityCap(t *testing.T) {
	m := NewMetrics("test")
	for i := 0; i < maxModelLabels+50; i++ {
		m.model(strings.Repeat("x", i+1))
	}
	if got := m.model("brand-new"); got != "other" {
		t.Fatalf("got %q", got)
	}
}

func TestShipperSendsAnonymizedAggregates(t *testing.T) {
	var mu sync.Mutex
	var got []Payload
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		raw, _ := io.ReadAll(zr)
		var p Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Error(err)
		}
		if strings.Contains(string(raw), "search") || strings.Contains(string(raw), "secret-db") {
			t.Errorf("payload leaked identifiers: %s", raw)
		}
		mu.Lock()
		got, auth = append(got, p), r.Header.Get("Authorization")
		mu.Unlock()
	}))
	defer srv.Close()

	s := NewShipper(ShipperConfig{URL: srv.URL, Token: "tok", Cluster: "prod", Version: "t", Anonymize: true, Interval: time.Hour})
	s.RequestCompleted(gateway.RequestEvent{Team: "search", Model: "gpt-4o", Status: 200, PromptTokens: 10, CompletionTokens: 5, CostUSD: 0.5})
	s.RequestCompleted(gateway.RequestEvent{Team: "search", Model: "gpt-4o", Status: 429})
	s.ObserveAudit(audit.Summarize([]audit.WasteFinding{{ID: "aws/rds/secret-db", ResourceID: "secret-db", Provider: audit.ProviderAWS, Category: audit.CategoryDatabaseIdle, MonthlySavingsUSD: 100}}, nil))
	s.Flush(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || auth != "Bearer tok" {
		t.Fatalf("payloads=%d auth=%q", len(got), auth)
	}
	p := got[0]
	if p.Schema != SchemaVersion || len(p.Gateway) != 1 || p.Audit == nil {
		t.Fatalf("payload: %+v", p)
	}
	r := p.Gateway[0]
	if !strings.HasPrefix(r.Team, "t_") || r.Requests != 2 || r.Errors != 1 || r.PromptTokens != 10 || r.CostUSD != 0.5 {
		t.Fatalf("row: %+v", r)
	}
	if p.Audit.FindingsByCategory[string(audit.CategoryDatabaseIdle)] != 1 || p.Audit.TotalMonthlySavingsUSD != 100 {
		t.Fatalf("audit: %+v", p.Audit)
	}
}

func TestShipperKeepsBatchOnFailure(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	s := NewShipper(ShipperConfig{URL: srv.URL, Token: "tok", Interval: time.Hour})
	s.RequestCompleted(gateway.RequestEvent{Team: "a", Model: "m", Status: 200})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	s.Flush(ctx) // first attempt fails, backoff is cut short by ctx
	cancel()
	if len(s.queue) != 1 {
		t.Fatalf("queue = %d, want batch retained", len(s.queue))
	}
	fail.Store(false)
	s.Flush(context.Background())
	if len(s.queue) != 0 {
		t.Fatal("batch not delivered on retry")
	}
}

func TestShipperDisabledWithoutToken(t *testing.T) {
	if NewShipper(ShipperConfig{URL: "https://x"}) != nil {
		t.Fatal("shipper must be nil without a token")
	}
}
