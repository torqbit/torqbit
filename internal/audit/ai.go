package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/torqbit/torqbit/internal/pricing"
)

// AIUsageStat is month-to-date usage of one model by one team, as observed
// by the gateway. It never contains prompt text.
type AIUsageStat struct {
	Team             string
	Model            string
	Requests         int64
	PromptTokens     int64
	CompletionTokens int64
	CostUSD          float64
	Since            time.Time
}

// AIUsageSource supplies gateway usage (implemented by the gateway in `serve`).
type AIUsageSource interface {
	AIUsage() []AIUsageStat
}

// AIUsageFunc adapts a function to AIUsageSource.
type AIUsageFunc func() []AIUsageStat

// AIUsage implements AIUsageSource.
func (f AIUsageFunc) AIUsage() []AIUsageStat { return f() }

// AIScanner recommends cheaper models for teams that use premium models for
// short completions.
type AIScanner struct {
	src    AIUsageSource
	prices *pricing.Table
	now    func() time.Time
	// MinRequests and MaxAvgCompletion gate the downgrade rule.
	MinRequests      int64
	MaxAvgCompletion float64
}

// NewAIScanner builds an AI usage scanner.
func NewAIScanner(src AIUsageSource, prices *pricing.Table) *AIScanner {
	return &AIScanner{src: src, prices: prices, now: time.Now, MinRequests: 50, MaxAvgCompletion: 350}
}

// Name implements Scanner.
func (s *AIScanner) Name() Provider { return ProviderAI }

// Detect implements Scanner.
func (s *AIScanner) Detect() (bool, string) {
	if s.src == nil {
		return false, "AI gateway not running in this process (use `torqbit serve`)"
	}
	return true, "gateway usage"
}

// Scan implements Scanner.
func (s *AIScanner) Scan(context.Context) ([]WasteFinding, error) {
	if s.src == nil {
		return nil, ErrNotConfigured
	}
	var out []WasteFinding
	for _, u := range s.src.AIUsage() {
		if f, ok := s.evaluate(u); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *AIScanner) evaluate(u AIUsageStat) (WasteFinding, bool) {
	alt, ok := pricing.CheaperAlternatives[u.Model]
	if !ok || u.Requests < s.MinRequests || u.CostUSD <= 0 {
		return WasteFinding{}, false
	}
	avgCompletion := float64(u.CompletionTokens) / float64(u.Requests)
	if avgCompletion > s.MaxAvgCompletion {
		return WasteFinding{}, false
	}
	altCost := s.prices.Cost(alt, u.PromptTokens, u.CompletionTokens)
	if altCost >= u.CostUSD {
		return WasteFinding{}, false
	}
	elapsed := s.now().Sub(u.Since)
	if elapsed < time.Hour {
		elapsed = time.Hour
	}
	scale := (HoursPerMonth * float64(time.Hour)) / float64(elapsed)
	monthly := u.CostUSD * scale
	saving := (u.CostUSD - altCost) * scale
	return WasteFinding{
		ID:           fmt.Sprintf("ai/%s/%s", u.Team, u.Model),
		Provider:     ProviderAI,
		Category:     CategoryAIModelOverkill,
		ResourceType: "LLMModel",
		ResourceID:   u.Model,
		ResourceName: fmt.Sprintf("team %s -> %s", u.Team, u.Model),
		Current:      u.Model,
		Recommended:  alt,
		Utilization:  fmt.Sprintf("%d req, avg %.0f completion tok", u.Requests, avgCompletion),
		Reason: fmt.Sprintf("Average completion is %.0f tokens; short outputs (classification, extraction, routing) rarely need %s. Run an eval, then route via fallback_deployment or switch the model.",
			avgCompletion, u.Model),
		MonthlyCostUSD:    monthly,
		MonthlySavingsUSD: saving,
		Metrics: map[string]float64{
			"requests": float64(u.Requests), "prompt_tokens": float64(u.PromptTokens),
			"completion_tokens": float64(u.CompletionTokens), "projection_factor": scale,
		},
		Actions: []DownsizeAction{{
			Kind:        ActionConfig,
			Description: fmt.Sprintf("In quotas.yaml set `fallback_deployment: %s` for team %s model %s, or migrate the caller to %s", alt, u.Team, u.Model, alt),
		}},
	}, true
}
