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
)

func TestMetricsEndpoint(t *testing.T) {
	m := NewMetrics("test")
	m.ObserveAudit(audit.Summarize([]audit.WasteFinding{{Provider: audit.ProviderAWS, Category: audit.CategoryVMIdle, MonthlySavingsUSD: 42}},
		[]audit.ProviderStatus{{Provider: audit.ProviderAWS, Status: audit.StatusOK}}))

	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, want := range []string{
		`torqbit_audit_monthly_waste_usd{category="vm-downsize",provider="aws"} 42`,
		`torqbit_build_info{version="test"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %s", want)
		}
	}
	if strings.Contains(body, "torqbit_gateway_") {
		t.Error("gateway metrics are still exported")
	}
}

func TestShipperSendsAuditTotals(t *testing.T) {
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
		if strings.Contains(string(raw), "secret-db") || strings.Contains(string(raw), "prod") {
			t.Errorf("payload leaked identifiers: %s", raw)
		}
		mu.Lock()
		got, auth = append(got, p), r.Header.Get("Authorization")
		mu.Unlock()
	}))
	defer srv.Close()

	s := NewShipper(ShipperConfig{URL: srv.URL, Token: "tok", Cluster: "prod", Version: "t", Interval: time.Hour})
	s.ObserveAudit(audit.Summarize([]audit.WasteFinding{{ID: "aws/rds/secret-db", ResourceID: "secret-db", Provider: audit.ProviderAWS, Category: audit.CategoryDatabaseIdle, MonthlySavingsUSD: 100}}, nil))
	s.Flush(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || auth != "Bearer tok" {
		t.Fatalf("payloads=%d auth=%q", len(got), auth)
	}
	p := got[0]
	if p.Schema != SchemaVersion || p.Audit == nil {
		t.Fatalf("payload: %+v", p)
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
	s.ObserveAudit(audit.Summarize(nil, nil))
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
