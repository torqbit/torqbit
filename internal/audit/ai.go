package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/torqbit/torqbit/internal/pricing"
	"github.com/torqbit/torqbit/internal/rules"
)

// AIUsageStat is the usage of one model: by one team this month in Torqbit's
// gateway, or through one key in the last 30 days in LiteLLM. It never
// contains prompt text.
type AIUsageStat struct {
	Team             string
	Model            string
	Requests         int64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64 // prompt tokens read from a cache; LiteLLM only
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

// AICollector reads model usage from the gateway in this process.
type AICollector struct{ src AIUsageSource }

// NewAICollector builds an AI usage collector.
func NewAICollector(src AIUsageSource) *AICollector { return &AICollector{src: src} }

// Name implements Collector.
func (s *AICollector) Name() Provider { return ProviderAI }

// Detect implements Collector.
func (s *AICollector) Detect() (bool, string) {
	if s.src == nil {
		return false, "AI gateway not running in this process (use `torqbit serve`)"
	}
	return true, "gateway usage"
}

// Discover implements Collector.
func (s *AICollector) Discover(context.Context) (*Inventory, error) {
	if s.src == nil {
		return nil, ErrNotConfigured
	}
	// No scope: usage counters restart every month and with the process, so
	// a missing team or model does not mean its problem was fixed.
	inv := &Inventory{}
	for _, u := range s.src.AIUsage() {
		inv.Resources = append(inv.Resources, aiUsage(u))
	}
	return inv, nil
}

// Metrics implements Collector; usage already carries its numbers.
func (s *AICollector) Metrics(context.Context, []*Resource) error { return nil }

func aiUsage(u AIUsageStat) *Resource {
	return &Resource{Kind: KindAIUsage, Provider: ProviderAI, Type: "LLMModel", ID: u.Team + "/" + u.Model, Name: u.Model, Team: u.Team,
		findingID: fmt.Sprintf("ai/%s/%s", u.Team, u.Model), shortID: u.Model, displayName: fmt.Sprintf("team %s -> %s", u.Team, u.Model), AI: &u}
}

// evalAIUsage recommends cheaper models for teams that use premium models
// for short completions.
func evalAIUsage(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	var out []WasteFinding
	for _, r := range rs {
		if r.Provider != ProviderAI {
			continue // the fix is a setting of Torqbit's gateway
		}
		u := r.AI
		at := r.observedAt
		if at.IsZero() {
			at = e.now()
		}
		elapsed := max(at.Sub(u.Since), time.Hour)
		scale := (HoursPerMonth * float64(time.Hour)) / float64(elapsed)
		r.MonthlyCostUSD = u.CostUSD * scale
		r.Metrics = map[string]float64{
			"requests": float64(u.Requests), "prompt_tokens": float64(u.PromptTokens),
			"completion_tokens": float64(u.CompletionTokens), "projection_factor": scale,
		}
		alt, ok := pricing.CheaperAlternatives[u.Model]
		if float64(u.Requests) < rule.Param("min_requests") {
			r.NoData = true // too early to tell
			continue
		}
		if !ok || u.Requests == 0 || u.CostUSD <= 0 {
			continue
		}
		avgCompletion := float64(u.CompletionTokens) / float64(u.Requests)
		altCost := e.prices.Cost(alt, u.PromptTokens, u.CompletionTokens)
		if avgCompletion > rule.Param("max_avg_completion_tokens") || altCost >= u.CostUSD {
			continue
		}
		f := newFinding(r, CategoryAIModelOverkill)
		f.Current, f.Recommended = u.Model, alt
		f.Utilization = fmt.Sprintf("%d req, avg %.0f completion tok", u.Requests, avgCompletion)
		f.Reason = fmt.Sprintf("Average completion is %.0f tokens; short outputs (classification, extraction, routing) rarely need %s. Run an eval, then route via fallback_deployment or switch the model.",
			avgCompletion, u.Model)
		f.MonthlyCostUSD = r.MonthlyCostUSD
		f.MonthlySavingsUSD = (u.CostUSD - altCost) * scale
		f.Actions = e.fix(rule, "downgrade", map[string]string{"team": u.Team, "model": u.Model, "recommended": alt})
		out = append(out, f)
	}
	return out
}
