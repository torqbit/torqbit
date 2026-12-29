// Package audit detects idle and over-provisioned infrastructure across
// Kubernetes and cloud providers. Every scanner is strictly read-only: it
// emits recommendations and ready-to-run commands but never applies them.
package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/torqbit/torqbit/internal/rules"
)

// HoursPerMonth is the average number of hours in a month (8760 / 12).
const HoursPerMonth = 730.0

// Provider identifies the source of a finding.
type Provider string

// Known providers.
const (
	ProviderK8s   Provider = "k8s"
	ProviderAWS   Provider = "aws"
	ProviderGCP   Provider = "gcp"
	ProviderDO    Provider = "do"
	ProviderAzure Provider = "azure"
	ProviderAI    Provider = "ai"

	ProviderLiteLLM Provider = "litellm"
	ProviderVLLM    Provider = "vllm"
	ProviderGitHub  Provider = "github"
	ProviderTrivy   Provider = "trivy"
)

// Category classifies a finding.
type Category string

// Finding categories.
const (
	CategoryPodRightsizing  Category = "pod-rightsizing"
	CategoryNodeIdle        Category = "node-consolidation"
	CategoryVMIdle          Category = "vm-downsize"
	CategoryDatabaseIdle    Category = "database-downsize"
	CategoryOrphanedVolume  Category = "orphaned-volume"
	CategoryAIModelOverkill Category = "ai-model-downgrade"
	CategoryAIUncached      Category = "ai-uncached-prompt"
	CategoryAIKeyBudget     Category = "ai-key-without-budget"
	CategoryAIAgentOutlier  Category = "ai-agent-outlier"
	CategoryCIFlaky         Category = "ci-flaky-job"
)

// Severity is derived from monthly savings.
type Severity string

// Severities.
const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// SeverityFor returns a severity bucket for a monthly saving.
func SeverityFor(monthlyUSD float64) Severity {
	switch {
	case monthlyUSD >= 500:
		return SeverityHigh
	case monthlyUSD >= 50:
		return SeverityMedium
	default:
		return SeverityLow
	}
}

// ActionKind says how a DownsizeAction is applied.
type ActionKind string

// Action kinds.
const (
	ActionK8sPatch ActionKind = "k8s-patch"
	ActionCLI      ActionKind = "cli"
	ActionConfig   ActionKind = "config"
)

// DownsizeAction is a concrete, reviewable change that realizes a saving.
type DownsizeAction struct {
	Kind        ActionKind `json:"kind"`
	Description string     `json:"description"`
	// Command is a shell command (kubectl, aws, gcloud, doctl).
	Command string `json:"command,omitempty"`
	// Patch is set for ActionK8sPatch.
	Patch *K8sPatch `json:"patch,omitempty"`
	// Destructive marks commands that delete data; review before running.
	Destructive bool `json:"destructive,omitempty"`
}

// Resources is a CPU/memory pair.
type Resources struct {
	CPUMilli  int64 `json:"cpu_millicores"`
	MemoryMiB int64 `json:"memory_mib"`
}

// K8sPatch describes a container resources.requests change on a workload.
type K8sPatch struct {
	Namespace   string    `json:"namespace"`
	Kind        string    `json:"kind"` // Deployment, StatefulSet, DaemonSet
	Name        string    `json:"name"`
	Container   string    `json:"container"`
	Current     Resources `json:"current_requests"`
	Recommended Resources `json:"recommended_requests"`
}

// WasteFinding is one actionable cost-saving opportunity.
type WasteFinding struct {
	ID                string             `json:"id"`
	Provider          Provider           `json:"provider"`
	Category          Category           `json:"category"`
	Severity          Severity           `json:"severity"`
	Account           string             `json:"account,omitempty"` // AWS account, GCP project, cluster
	Region            string             `json:"region,omitempty"`
	ResourceType      string             `json:"resource_type"`
	ResourceID        string             `json:"resource_id"`
	ResourceName      string             `json:"resource_name,omitempty"`
	Namespace         string             `json:"namespace,omitempty"`
	Current           string             `json:"current"`
	Recommended       string             `json:"recommended"`
	Utilization       string             `json:"utilization,omitempty"`
	Reason            string             `json:"reason"`
	MonthlyCostUSD    float64            `json:"monthly_cost_usd"`
	MonthlySavingsUSD float64            `json:"monthly_savings_usd"`
	Metrics           map[string]float64 `json:"metrics,omitempty"`
	Actions           []DownsizeAction   `json:"actions,omitempty"`

	// Not part of the JSON report, whose format is stable.
	RuleID    string    `json:"-"`
	RuleTitle string    `json:"-"`
	Resource  *Resource `json:"-"`
	// Advisory findings matter even without a saving, so the minimum saving
	// does not hide them.
	Advisory bool `json:"-"`
}

// ProviderStatus records how a scanner run went.
type ProviderStatus struct {
	Provider Provider      `json:"provider"`
	Status   string        `json:"status"` // ok, skipped, error
	Message  string        `json:"message,omitempty"`
	Findings int           `json:"findings"`
	Duration time.Duration `json:"duration_ns"`
}

// Provider status values.
const (
	StatusOK      = "ok"
	StatusSkipped = "skipped"
	StatusError   = "error"
)

// AuditSummary is the result of an audit run.
type AuditSummary struct {
	GeneratedAt            time.Time            `json:"generated_at"`
	Demo                   bool                 `json:"demo,omitempty"`
	Providers              []ProviderStatus     `json:"providers"`
	Findings               []WasteFinding       `json:"findings"`
	TotalMonthlyCostUSD    float64              `json:"total_monthly_cost_usd"`
	TotalMonthlySavingsUSD float64              `json:"total_monthly_savings_usd"`
	SavingsByProvider      map[Provider]float64 `json:"savings_by_provider"`
	SavingsByCategory      map[Category]float64 `json:"savings_by_category"`

	// Results holds everything each scanner collected, before the minimum
	// savings filter. It is not part of the JSON report.
	Results []ScanResult `json:"-"`
}

// Scanner is implemented by every resource scanner.
type Scanner interface {
	// Name identifies the provider.
	Name() Provider
	// Detect cheaply reports whether credentials appear to be configured.
	// It must not make slow network calls.
	Detect() (ok bool, reason string)
	// Scan performs a read-only scan.
	Scan(ctx context.Context) ([]WasteFinding, error)
}

// ScanResult is the unfiltered outcome of one scanner.
type ScanResult struct {
	Provider  Provider
	Status    string
	Resources []*Resource
	Scopes    []Scope // what was listed completely
	Findings  []WasteFinding
}

// ErrNotConfigured is returned by Scan when credentials are absent; the
// runner reports the provider as skipped rather than failed.
var ErrNotConfigured = errors.New("provider credentials not configured")

// RunOptions controls a Run.
type RunOptions struct {
	// Explicit providers are scanned even if Detect reports false.
	Explicit bool
	// MinMonthlySavingsUSD drops smaller findings, except advisory ones.
	MinMonthlySavingsUSD float64
	// PerProviderTimeout bounds each scanner (0 = no timeout).
	PerProviderTimeout time.Duration
	Logger             *slog.Logger
}

// Run executes scanners concurrently and aggregates their findings. A failing
// scanner never fails the run; its error is recorded in Providers.
func Run(ctx context.Context, scanners []Scanner, opts RunOptions) *AuditSummary {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		statuses = make([]ProviderStatus, len(scanners))
		results  = make([]ScanResult, len(scanners))
		all      []WasteFinding
	)
	for i, s := range scanners {
		wg.Add(1)
		go func(i int, s Scanner) {
			defer wg.Done()
			st := ProviderStatus{Provider: s.Name()}
			res := ScanResult{Provider: s.Name()}
			defer func() {
				statuses[i] = st
				res.Status = st.Status
				results[i] = res
			}()
			if ok, reason := s.Detect(); !ok && !opts.Explicit {
				st.Status, st.Message = StatusSkipped, reason
				log.Info("skipping provider", "provider", s.Name(), "reason", reason)
				return
			}
			sctx := ctx
			if opts.PerProviderTimeout > 0 {
				var cancel context.CancelFunc
				sctx, cancel = context.WithTimeout(ctx, opts.PerProviderTimeout)
				defer cancel()
			}
			start := time.Now()
			var err error
			res, err = safeScan(sctx, s)
			st.Duration = time.Since(start)
			switch {
			case errors.Is(err, ErrNotConfigured):
				st.Status, st.Message = StatusSkipped, err.Error()
				log.Info("skipping provider", "provider", s.Name(), "reason", err)
			case err != nil:
				st.Status, st.Message = StatusError, err.Error()
				log.Warn("provider scan failed", "provider", s.Name(), "err", err)
			default:
				st.Status = StatusOK
			}
			// Partial results are kept even when a scanner reports an error.
			var kept []WasteFinding
			for _, f := range res.Findings {
				if f.Advisory || f.MonthlySavingsUSD >= opts.MinMonthlySavingsUSD {
					kept = append(kept, f)
				}
			}
			st.Findings = len(kept)
			mu.Lock()
			all = append(all, kept...)
			mu.Unlock()
			log.Info("provider scanned", "provider", s.Name(), "findings", len(kept), "duration", st.Duration.Round(time.Millisecond))
		}(i, s)
	}
	wg.Wait()
	sum := Summarize(all, statuses)
	sum.Results = results
	return sum
}

func safeScan(ctx context.Context, s Scanner) (res ScanResult, err error) {
	res.Provider = s.Name()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("scanner panicked: %v", r)
		}
	}()
	if full, ok := s.(interface {
		scanAll(context.Context) (ScanResult, error)
	}); ok {
		return full.scanAll(ctx)
	}
	res.Findings, err = s.Scan(ctx)
	return res, err
}

// Summarize sorts findings by savings and computes totals.
func Summarize(findings []WasteFinding, statuses []ProviderStatus) *AuditSummary {
	s := &AuditSummary{
		GeneratedAt:       time.Now().UTC(),
		Providers:         statuses,
		Findings:          findings,
		SavingsByProvider: map[Provider]float64{},
		SavingsByCategory: map[Category]float64{},
	}
	if s.Findings == nil {
		s.Findings = []WasteFinding{}
	}
	sort.SliceStable(s.Findings, func(i, j int) bool {
		if s.Findings[i].MonthlySavingsUSD != s.Findings[j].MonthlySavingsUSD {
			return s.Findings[i].MonthlySavingsUSD > s.Findings[j].MonthlySavingsUSD
		}
		return s.Findings[i].ID < s.Findings[j].ID
	})
	for i := range s.Findings {
		f := &s.Findings[i]
		f.MonthlyCostUSD = round2(f.MonthlyCostUSD)
		f.MonthlySavingsUSD = round2(f.MonthlySavingsUSD)
		if f.Severity == "" {
			f.Severity = SeverityFor(f.MonthlySavingsUSD)
		}
		s.TotalMonthlyCostUSD += f.MonthlyCostUSD
		s.TotalMonthlySavingsUSD += f.MonthlySavingsUSD
		s.SavingsByProvider[f.Provider] += f.MonthlySavingsUSD
		s.SavingsByCategory[f.Category] += f.MonthlySavingsUSD
	}
	s.TotalMonthlyCostUSD = round2(s.TotalMonthlyCostUSD)
	s.TotalMonthlySavingsUSD = round2(s.TotalMonthlySavingsUSD)
	for k, v := range s.SavingsByProvider {
		s.SavingsByProvider[k] = round2(v)
	}
	for k, v := range s.SavingsByCategory {
		s.SavingsByCategory[k] = round2(v)
	}
	return s
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func shellQuote(s string) string { return rules.ShellQuote(s) }
