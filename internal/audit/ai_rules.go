package audit

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/torqbit/torqbit/internal/rules"
)

// --- AI-01 uncached prompts --------------------------------------------------

// outputPriceRatio is how much more providers usually charge for output than
// for input. It only matters for models without a known price.
const outputPriceRatio = 5

func evalUncached(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	var out []WasteFinding
	for _, r := range rs {
		requests, prompt := r.Metrics["requests"], r.Metrics["avg_prompt_tokens"]
		if r.NoData || requests < rule.Param("min_requests") || prompt < rule.Param("min_avg_prompt_tokens") || r.Metrics["completion_tokens"] == 0 {
			continue // embedding models produce no output and have no prompt cache
		}
		f := newFinding(r, CategoryAIUncached)
		f.Advisory = true
		switch r.Provider {
		case ProviderLiteLLM:
			u := r.AI
			cached := r.Metrics["cached_prompt_pct"]
			if cached >= rule.Param("max_cached_pct") {
				continue
			}
			f.Current, f.Recommended = fmt.Sprintf("%.0f%% of prompt tokens cached", cached), "reuse the start of the prompt"
			f.Utilization = fmt.Sprintf("%d req, avg %.0f prompt tok", u.Requests, prompt)
			f.Reason = fmt.Sprintf("Prompts average %.0f tokens, but only %.0f%% of them come from the provider's prompt cache. Long prompts usually start with the same instructions, tools or documents, which cost less when cached. The saving assumes that %.0f%% of the prompt repeats and that cached tokens are %.0f%% cheaper.",
				prompt, cached, rule.Param("repeated_share_pct"), rule.Param("cached_discount_pct"))
			f.MonthlyCostUSD = u.CostUSD
			f.MonthlySavingsUSD = min(u.CostUSD, float64(max(u.PromptTokens-u.CachedTokens, 0))*e.inputPrice(u)*
				rule.Param("repeated_share_pct")/100*rule.Param("cached_discount_pct")/100)
			f.Actions = e.fix(rule, "provider", map[string]string{"model": u.Model})
		case ProviderVLLM:
			// Zero lookups mean the cache is off. A low hit rate with the
			// cache on only says that the prompts differ.
			if q, known := r.Metrics["prefix_cache_queries"]; !known || q > 0 {
				continue
			}
			f.Current, f.Recommended = "prefix caching off", "prefix caching on"
			f.Utilization = fmt.Sprintf("%.0f req, avg %.0f prompt tok", requests, prompt)
			f.Reason = fmt.Sprintf("Prompts average %.0f tokens and prefix caching is off, so the server computes a repeated start of a prompt again for every request. Caching it frees GPU time.", prompt)
			f.Actions = e.fix(rule, "vllm", map[string]string{"model": r.Name})
		default:
			continue // Torqbit's own gateway does not count cached tokens
		}
		out = append(out, f)
	}
	return out
}

// inputPrice is the price of one prompt token.
func (e *Engine) inputPrice(u *AIUsageStat) float64 {
	name := u.Model[strings.LastIndex(u.Model, "/")+1:] // LiteLLM names look like openai/gpt-4o
	if p, ok := e.prices.Lookup(name); ok {
		return p.InputPerMTok / 1e6
	}
	return u.CostUSD / float64(u.PromptTokens+outputPriceRatio*u.CompletionTokens)
}

// --- AI-03 shared key without a budget ------------------------------------------

func evalKeyBudget(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	var out []WasteFinding
	for _, r := range rs {
		k := r.Key
		if r.NoData || !k.Shared || k.HasBudget || k.SpendUSD < rule.Param("min_monthly_spend_usd") {
			continue
		}
		budget := roundBudget(k.SpendUSD * (1 + rule.Param("budget_headroom_pct")/100))
		f := newFinding(r, CategoryAIKeyBudget)
		f.Advisory = true
		f.Current, f.Recommended = "no budget", fmt.Sprintf("$%.0f a month", budget)
		f.Utilization = fmt.Sprintf("$%.2f in 30 days", k.SpendUSD)
		f.Reason = fmt.Sprintf("This key belongs to no single person and neither it nor its team has a budget. It spent $%.2f in 30 days. If it leaks or a job loops, nothing stops the spending.", k.SpendUSD)
		f.MonthlyCostUSD = k.SpendUSD
		f.Actions = e.fix(rule, "budget", budgetVars(r, budget))
		out = append(out, f)
	}
	return out
}

// --- AI-04 coding-agent spend outlier ----------------------------------------------

func evalAgentOutlier(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	byGateway := map[string][]float64{}
	for _, r := range rs {
		if !r.NoData && r.Key.AgentUSD > 0 {
			byGateway[r.Account] = append(byGateway[r.Account], r.Key.AgentUSD)
		}
	}
	var out []WasteFinding
	for _, r := range rs {
		spends := byGateway[r.Account]
		if r.NoData || float64(len(spends)) < rule.Param("min_keys") || r.Key.AgentUSD < rule.Param("min_monthly_spend_usd") {
			continue
		}
		mid := median(spends)
		limit := mid * rule.Param("times_median")
		if r.Key.AgentUSD <= limit {
			continue
		}
		budget := roundBudget(limit)
		f := newFinding(r, CategoryAIAgentOutlier)
		f.Advisory = true
		f.Current, f.Recommended = fmt.Sprintf("$%.2f on coding agents", r.Key.AgentUSD), "review the sessions"
		f.Utilization = fmt.Sprintf("%.1fx the median of %d keys", r.Key.AgentUSD/mid, len(spends))
		f.Reason = fmt.Sprintf("Coding agents spent $%.2f through this key in 30 days, %.1f times the median of $%.2f across %d keys. That can be real work, or an agent that loops, carries a very long context or runs unattended.",
			r.Key.AgentUSD, r.Key.AgentUSD/mid, mid, len(spends))
		f.MonthlyCostUSD = r.Key.AgentUSD
		f.Actions = e.fix(rule, "budget", budgetVars(r, budget))
		out = append(out, f)
	}
	return out
}

func median(v []float64) float64 {
	v = slices.Sorted(slices.Values(v))
	n := len(v)
	return (v[(n-1)/2] + v[n/2]) / 2
}

// roundBudget rounds up to a number a person would pick.
func roundBudget(usd float64) float64 { return math.Ceil(usd/10) * 10 }

func budgetVars(r *Resource, budget float64) map[string]string {
	body, _ := json.Marshal(map[string]any{"key": r.ID, "max_budget": budget, "budget_duration": "30d"}) // plain values cannot fail
	return map[string]string{"name": r.Name, "url": r.Key.GatewayURL + "/key/update", "body": string(body), "budget": fmt.Sprintf("%.0f", budget)}
}
