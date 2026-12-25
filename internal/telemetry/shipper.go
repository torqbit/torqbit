package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/torqbit/torqbit/internal/audit"
	"github.com/torqbit/torqbit/internal/gateway"
)

// SchemaVersion identifies the payload format.
const SchemaVersion = "torqbit.telemetry.v1"

// maxQueuedBatches bounds memory when the cloud endpoint is unreachable;
// the oldest batches are dropped first.
const maxQueuedBatches = 60

// ShipperConfig configures the shipper.
type ShipperConfig struct {
	URL       string // base URL; payloads go to {URL}/v1/ingest
	Token     string
	Cluster   string
	Version   string
	Interval  time.Duration
	Anonymize bool
	Client    *http.Client
	Logger    *slog.Logger
}

// Shipper aggregates gateway counters and audit totals and uploads them in
// batches. It never sees prompt text: gateway.RequestEvent carries none, and
// audit data is reduced to totals before shipping.
type Shipper struct {
	cfg  ShipperConfig
	key  []byte
	log  *slog.Logger
	http *http.Client

	mu          sync.Mutex
	windowStart time.Time
	rows        map[rowKey]*GatewayRow
	auditAgg    *AuditAggregate
	queue       [][]byte
}

type rowKey struct{ team, model string }

// GatewayRow is the aggregated usage of one (team, model) in a window.
type GatewayRow struct {
	Team             string  `json:"team"`
	Model            string  `json:"model"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	Throttled        int64   `json:"throttled"`
	Fallbacks        int64   `json:"fallbacks"`
	CacheHits        int64   `json:"cache_hits"`
}

// AuditAggregate is the anonymized audit summary.
type AuditAggregate struct {
	GeneratedAt            time.Time          `json:"generated_at"`
	TotalMonthlySavingsUSD float64            `json:"total_monthly_savings_usd"`
	TotalMonthlyCostUSD    float64            `json:"total_monthly_cost_usd"`
	SavingsByProvider      map[string]float64 `json:"savings_by_provider"`
	SavingsByCategory      map[string]float64 `json:"savings_by_category"`
	FindingsByCategory     map[string]int     `json:"findings_by_category"`
	ProviderStatus         map[string]string  `json:"provider_status"`
}

// Payload is one upload.
type Payload struct {
	Schema       string          `json:"schema"`
	ClusterID    string          `json:"cluster_id"`
	AgentVersion string          `json:"agent_version"`
	WindowStart  time.Time       `json:"window_start"`
	WindowEnd    time.Time       `json:"window_end"`
	Gateway      []GatewayRow    `json:"gateway,omitempty"`
	Audit        *AuditAggregate `json:"audit,omitempty"`
}

// NewShipper returns a shipper, or nil if URL or token is empty.
func NewShipper(c ShipperConfig) *Shipper {
	if c.URL == "" || c.Token == "" {
		return nil
	}
	if c.Interval <= 0 {
		c.Interval = time.Minute
	}
	if c.Client == nil {
		c.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	// Team names are HMAC'd. TORQBIT_ANON_SALT, if set, is a secret the
	// cloud never sees, making hashes irreversible even by Torqbit Cloud.
	salt := os.Getenv("TORQBIT_ANON_SALT")
	if salt == "" {
		salt = c.Token + "|" + c.Cluster
	}
	return &Shipper{cfg: c, key: []byte(salt), log: c.Logger, http: c.Client, rows: map[rowKey]*GatewayRow{}, windowStart: time.Now().UTC()}
}

func (s *Shipper) anon(v string) string {
	if !s.cfg.Anonymize || v == "" {
		return v
	}
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(v))
	return "t_" + hex.EncodeToString(m.Sum(nil))[:16]
}

func (s *Shipper) row(team, model string) *GatewayRow {
	k := rowKey{team, model}
	r, ok := s.rows[k]
	if !ok {
		r = &GatewayRow{Team: s.anon(team), Model: model}
		s.rows[k] = r
	}
	return r
}

// RequestCompleted implements gateway.Recorder.
func (s *Shipper) RequestCompleted(e gateway.RequestEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.row(e.Team, e.Model)
	r.Requests++
	if e.Status >= 400 {
		r.Errors++
	}
	r.PromptTokens += e.PromptTokens
	r.CompletionTokens += e.CompletionTokens
	r.CostUSD += e.CostUSD
	if e.Cached {
		r.CacheHits++
	}
}

// Throttled implements gateway.Recorder.
func (s *Shipper) Throttled(team, model string, _ gateway.LimitKind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row(team, model).Throttled++
}

// Fallback implements gateway.Recorder.
func (s *Shipper) Fallback(team, from, _ string, _ gateway.LimitKind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row(team, from).Fallbacks++
}

// CacheLookup implements gateway.Recorder (counted per team in RequestCompleted).
func (s *Shipper) CacheLookup(bool) {}

// ObserveAudit records the latest audit as totals only: no resource IDs,
// names or namespaces leave the cluster.
func (s *Shipper) ObserveAudit(sum *audit.AuditSummary) {
	a := &AuditAggregate{
		GeneratedAt: sum.GeneratedAt, TotalMonthlySavingsUSD: sum.TotalMonthlySavingsUSD, TotalMonthlyCostUSD: sum.TotalMonthlyCostUSD,
		SavingsByProvider: map[string]float64{}, SavingsByCategory: map[string]float64{},
		FindingsByCategory: map[string]int{}, ProviderStatus: map[string]string{},
	}
	for k, v := range sum.SavingsByProvider {
		a.SavingsByProvider[string(k)] = v
	}
	for k, v := range sum.SavingsByCategory {
		a.SavingsByCategory[string(k)] = v
	}
	for _, f := range sum.Findings {
		a.FindingsByCategory[string(f.Category)]++
	}
	for _, p := range sum.Providers {
		a.ProviderStatus[string(p.Provider)] = p.Status
	}
	s.mu.Lock()
	s.auditAgg = a
	s.mu.Unlock()
}

// cut closes the current window and returns its payload (nil if empty).
func (s *Shipper) cut() *Payload {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	p := &Payload{
		Schema: SchemaVersion, ClusterID: s.anonCluster(), AgentVersion: s.cfg.Version,
		WindowStart: s.windowStart, WindowEnd: now, Audit: s.auditAgg,
	}
	for _, r := range s.rows {
		p.Gateway = append(p.Gateway, *r)
	}
	s.rows, s.auditAgg, s.windowStart = map[rowKey]*GatewayRow{}, nil, now
	if len(p.Gateway) == 0 && p.Audit == nil {
		return nil
	}
	return p
}

func (s *Shipper) anonCluster() string {
	h := sha256.Sum256([]byte(s.cfg.Cluster + "|" + s.cfg.Token))
	return hex.EncodeToString(h[:8])
}

// Run uploads every Interval until ctx ends, then flushes once more.
func (s *Shipper) Run(ctx context.Context) {
	if s == nil {
		return
	}
	s.log.Info("cloud telemetry enabled (aggregated metadata only)", "url", s.cfg.URL, "interval", s.cfg.Interval, "anonymize_teams", s.cfg.Anonymize)
	t := time.NewTicker(s.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s.Flush(fctx)
			cancel()
			return
		case <-t.C:
			s.Flush(ctx)
		}
	}
}

// Flush cuts a window, queues it and tries to deliver the queue in order.
func (s *Shipper) Flush(ctx context.Context) {
	if p := s.cut(); p != nil {
		b, err := json.Marshal(p)
		if err != nil {
			s.log.Error("encode telemetry", "err", err)
		} else {
			s.mu.Lock()
			s.queue = append(s.queue, b)
			if over := len(s.queue) - maxQueuedBatches; over > 0 {
				s.queue = s.queue[over:]
				s.log.Warn("telemetry queue full; dropped oldest batches", "dropped", over)
			}
			s.mu.Unlock()
		}
	}
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			return
		}
		next := s.queue[0]
		s.mu.Unlock()
		if err := s.send(ctx, next); err != nil {
			var pe permanentError
			if !errors.As(err, &pe) {
				s.log.Warn("telemetry upload failed; will retry", "err", err)
				return
			}
			s.log.Error("telemetry batch rejected; dropping it", "err", err)
		}
		s.mu.Lock()
		s.queue = s.queue[1:]
		s.mu.Unlock()
	}
}

func (s *Shipper) send(ctx context.Context, body []byte) error {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(body); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	endpoint := strings.TrimRight(s.cfg.URL, "/") + "/v1/ingest"
	backoff := time.Second
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(gz.Bytes()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
		req.Header.Set("User-Agent", "torqbit-agent/"+s.cfg.Version)
		resp, err := s.http.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			switch {
			case resp.StatusCode < 300:
				return nil
			case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
				return permanentError{fmt.Errorf("cloud rejected token (%s)", resp.Status)}
			case resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests:
				return permanentError{fmt.Errorf("cloud rejected batch (%s)", resp.Status)}
			}
			err = fmt.Errorf("cloud returned %s", resp.Status)
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
	return lastErr
}

// permanentError marks failures that retrying cannot fix.
type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }
