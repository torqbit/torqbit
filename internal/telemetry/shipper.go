package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/torqbit/torqbit/internal/audit"
)

// SchemaVersion identifies the payload format.
const SchemaVersion = "torqbit.telemetry.v1"

// maxQueuedBatches bounds memory when the cloud endpoint is unreachable;
// the oldest batches are dropped first.
const maxQueuedBatches = 60

// ShipperConfig configures the shipper.
type ShipperConfig struct {
	URL      string // base URL; payloads go to {URL}/v1/ingest
	Token    string
	Cluster  string
	Version  string
	Interval time.Duration
	Client   *http.Client
	Logger   *slog.Logger
}

// Shipper uploads audit totals in batches. Audit data is reduced to totals
// before shipping: no resource IDs or names leave the network.
type Shipper struct {
	cfg  ShipperConfig
	log  *slog.Logger
	http *http.Client

	mu          sync.Mutex
	windowStart time.Time
	auditAgg    *AuditAggregate
	queue       [][]byte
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
	return &Shipper{cfg: c, log: c.Logger, http: c.Client, windowStart: time.Now().UTC()}
}

// ObserveAudit records the latest audit as totals only: no resource IDs,
// names leave the network.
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
	s.auditAgg, s.windowStart = nil, now
	if p.Audit == nil {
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
	s.log.Info("cloud telemetry enabled (aggregated metadata only)", "url", s.cfg.URL, "interval", s.cfg.Interval)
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
