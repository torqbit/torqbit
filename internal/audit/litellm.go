package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/torqbit/torqbit/internal/config"
)

const (
	// litellmDays is the window of LiteLLM usage: close to a month, so spend
	// is reported as monthly without projecting it.
	litellmDays     = 30
	litellmMaxPages = 1000

	litellmAgentTag = "User-Agent: "
)

// codingAgents are the User-Agent names of coding agents, in lower case.
var codingAgents = []string{"claude-cli", "claude-code", "codex", "cursor", "cline", "roo", "opencode", "geminicli", "gemini-cli", "githubcopilot", "copilot", "kilo", "windsurf"}

// AIKeySpec describes an API key of an AI gateway. It never holds the key.
type AIKeySpec struct {
	Shared     bool // not tied to one person
	HasBudget  bool // of its own or through its team
	SpendUSD   float64
	AgentUSD   float64 // spent by coding agents
	GatewayURL string
}

// LiteLLMCollector reads keys, spend and token counts from a LiteLLM proxy.
type LiteLLMCollector struct {
	cfg    config.LiteLLMAuditConfig
	client *restClient
	log    *slog.Logger
	now    func() time.Time
}

// NewLiteLLMCollector builds a LiteLLM collector.
func NewLiteLLMCollector(a config.AuditConfig, log *slog.Logger) *LiteLLMCollector {
	if log == nil {
		log = slog.Default()
	}
	return &LiteLLMCollector{cfg: a.LiteLLM, client: newRESTClient(a.LiteLLM.URL, a.LiteLLM.APIKey), log: log, now: time.Now}
}

// Name implements Collector.
func (s *LiteLLMCollector) Name() Provider { return ProviderLiteLLM }

// Detect implements Collector.
func (s *LiteLLMCollector) Detect() (bool, string) {
	switch {
	case s.cfg.URL == "":
		return false, "audit.litellm.url not set"
	case s.cfg.APIKey == "":
		return false, "LITELLM_API_KEY not set"
	}
	return true, "audit.litellm"
}

type litellmKey struct {
	Token          string         `json:"token"` // a SHA-256 hash
	Alias          string         `json:"key_alias"`
	KeyName        string         `json:"key_name"` // like sk-...a1b2
	UserID         string         `json:"user_id"`
	TeamID         string         `json:"team_id"`
	MaxBudget      *float64       `json:"max_budget"`
	BudgetID       string         `json:"budget_id"`
	ModelMaxBudget map[string]any `json:"model_max_budget"`
	Blocked        bool           `json:"blocked"`
	Expires        string         `json:"expires"`
	spend, agent   float64
}

type litellmTeam struct {
	ID        string   `json:"team_id"`
	Alias     string   `json:"team_alias"`
	MaxBudget *float64 `json:"max_budget"`
}

type litellmMetrics struct {
	Spend      float64 `json:"spend"`
	Prompt     int64   `json:"prompt_tokens"`
	Completion int64   `json:"completion_tokens"`
	CacheRead  int64   `json:"cache_read_input_tokens"`
	Successful int64   `json:"successful_requests"`
}

func (m *litellmMetrics) add(o litellmMetrics) {
	m.Spend += o.Spend
	m.Prompt += o.Prompt
	m.Completion += o.Completion
	m.CacheRead += o.CacheRead
	m.Successful += o.Successful
}

type litellmGroup map[string]struct {
	Keys map[string]struct {
		Metrics litellmMetrics `json:"metrics"`
	} `json:"api_key_breakdown"`
}

type litellmActivity struct {
	Results []struct {
		Breakdown struct {
			Models   litellmGroup `json:"models"`
			Entities litellmGroup `json:"entities"`
		} `json:"breakdown"`
	} `json:"results"`
	Metadata struct {
		TotalPages int `json:"total_pages"`
	} `json:"metadata"`
}

// usageKey is a model or tag, used through one key.
type usageKey struct{ name, key string }

// Discover implements Collector.
func (s *LiteLLMCollector) Discover(ctx context.Context) (*Inventory, error) {
	if ok, why := s.Detect(); !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotConfigured, why)
	}
	account := s.client.host()
	keys, err := s.keys(ctx)
	if err != nil {
		return nil, err // rejected credentials or not LiteLLM; the rest would fail too
	}
	inv := &Inventory{}
	usage, usageErr := s.activity(ctx, "/user/daily/activity", func(a *litellmActivity, i int) litellmGroup { return a.Results[i].Breakdown.Models })
	agents, agentErr := s.activity(ctx, "/tag/daily/activity", func(a *litellmActivity, i int) litellmGroup { return a.Results[i].Breakdown.Entities })
	if isStatus(agentErr, http.StatusNotFound) {
		s.log.Info("this LiteLLM version has no usage by tag; coding-agent spend is unknown")
		agentErr = nil
	}
	teams, teamErr := s.teams(ctx)

	byHash := map[string]*litellmKey{}
	for _, k := range keys {
		byHash[k.Token] = k
	}
	for u, m := range usage {
		k := byHash[u.key]
		if k != nil {
			k.spend += m.Spend
		}
		if usageErr == nil {
			inv.Resources = append(inv.Resources, litellmUsage(account, u, k, teams, m, s.now()))
		}
	}
	for u, m := range agents {
		// Every request has a tag with and one without the version.
		agent, ok := strings.CutPrefix(u.name, litellmAgentTag)
		if k := byHash[u.key]; k != nil && ok && !strings.Contains(agent, "/") && isCodingAgent(agent) {
			k.agent += m.Spend
		}
	}
	incomplete := errors.Join(usageErr, agentErr, teamErr)
	for _, k := range keys {
		r := s.key(account, k, teams)
		r.NoData = incomplete != nil
		inv.Resources = append(inv.Resources, r)
	}
	slices.SortFunc(inv.Resources, func(a, b *Resource) int { return strings.Compare(string(a.Kind)+a.ID, string(b.Kind)+b.ID) })
	inv.Scopes = append(inv.Scopes, Scope{Account: account, Kind: KindAIKey})
	if usageErr == nil {
		inv.Scopes = append(inv.Scopes, Scope{Account: account, Kind: KindAIUsage})
	}
	return inv, incomplete
}

// Metrics implements Collector; usage already carries its numbers.
func (s *LiteLLMCollector) Metrics(context.Context, []*Resource) error { return nil }

func isCodingAgent(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(codingAgents, func(a string) bool { return strings.HasPrefix(name, a) })
}

// keys lists the keys that can be used now.
func (s *LiteLLMCollector) keys(ctx context.Context) ([]*litellmKey, error) {
	var out []*litellmKey
	for page := 1; page <= litellmMaxPages; page++ {
		var res struct {
			Keys       []*litellmKey `json:"keys"`
			TotalPages int           `json:"total_pages"`
		}
		if err := s.client.getJSON(ctx, "/key/list", url.Values{"return_full_object": {"true"}, "size": {"100"}, "page": {strconv.Itoa(page)}}, &res); err != nil {
			return nil, err
		}
		for _, k := range res.Keys {
			if t, err := time.Parse(time.RFC3339, k.Expires); err == nil && t.Before(s.now()) {
				continue
			}
			if k.Token != "" && !k.Blocked && k.TeamID != "litellm-dashboard" { // sessions of LiteLLM's own UI
				out = append(out, k)
			}
		}
		if page >= res.TotalPages {
			return out, nil
		}
	}
	return nil, errors.New("GET /key/list: too many pages")
}

func (s *LiteLLMCollector) teams(ctx context.Context) (map[string]litellmTeam, error) {
	var res []litellmTeam
	if err := s.client.getJSON(ctx, "/team/list", nil, &res); err != nil {
		return nil, err
	}
	out := map[string]litellmTeam{}
	for _, t := range res {
		out[t.ID] = t
	}
	return out, nil
}

// activity sums daily usage by group (model or tag) and key.
func (s *LiteLLMCollector) activity(ctx context.Context, path string, group func(*litellmActivity, int) litellmGroup) (map[usageKey]litellmMetrics, error) {
	today := s.now().UTC()
	q := url.Values{"start_date": {today.AddDate(0, 0, 1-litellmDays).Format(time.DateOnly)}, "end_date": {today.Format(time.DateOnly)}, "page_size": {"1000"}}
	out := map[usageKey]litellmMetrics{}
	for page := 1; page <= litellmMaxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var a litellmActivity
		if err := s.client.getJSON(ctx, path, q, &a); err != nil {
			return nil, err
		}
		for i := range a.Results {
			for name, g := range group(&a, i) {
				for key, m := range g.Keys {
					sum := out[usageKey{name, key}]
					sum.add(m.Metrics)
					out[usageKey{name, key}] = sum
				}
			}
		}
		if page >= a.Metadata.TotalPages {
			return out, nil
		}
	}
	return nil, fmt.Errorf("GET %s: too many pages", path)
}

func (k *litellmKey) label() string {
	return firstNonEmpty(k.Alias, k.KeyName, "key "+k.Token[:min(8, len(k.Token))])
}

func (s *LiteLLMCollector) key(account string, k *litellmKey, teams map[string]litellmTeam) *Resource {
	team := teams[k.TeamID]
	return aiKey(account, k.Token, k.label(), firstNonEmpty(team.Alias, k.TeamID), k.UserID, AIKeySpec{
		// Keys made by the administrator belong to nobody in particular.
		Shared:     k.UserID == "" || k.UserID == "default_user_id",
		HasBudget:  k.MaxBudget != nil || k.BudgetID != "" || len(k.ModelMaxBudget) > 0 || team.MaxBudget != nil,
		SpendUSD:   k.spend,
		AgentUSD:   k.agent,
		GatewayURL: s.client.scheme() + account,
	})
}

func aiKey(account, hash, name, team, owner string, spec AIKeySpec) *Resource {
	return &Resource{Kind: KindAIKey, Provider: ProviderLiteLLM, Account: account, Type: "LiteLLMKey", ID: hash, Name: name, Team: team, Owner: owner,
		findingID: "litellm/key/" + hash, displayName: "key " + name, Key: &spec,
		Metrics: map[string]float64{"spend_30d_usd": spec.SpendUSD, "coding_agent_spend_30d_usd": spec.AgentUSD}}
}

func litellmUsage(account string, u usageKey, k *litellmKey, teams map[string]litellmTeam, m litellmMetrics, now time.Time) *Resource {
	name, team, owner := "deleted key", "", ""
	if k != nil {
		name, team, owner = k.label(), firstNonEmpty(teams[k.TeamID].Alias, k.TeamID), k.UserID
	}
	return keyUsage(account, u.key, name, team, owner, AIUsageStat{Team: team, Model: u.name, Requests: m.Successful, PromptTokens: m.Prompt,
		CompletionTokens: m.Completion, CachedTokens: m.CacheRead, CostUSD: m.Spend, Since: now.AddDate(0, 0, -litellmDays)})
}

// keyUsage is one model used through one key in the last 30 days.
func keyUsage(account, hash, key, team, owner string, u AIUsageStat) *Resource {
	r := &Resource{Kind: KindAIUsage, Provider: ProviderLiteLLM, Account: account, Type: "LiteLLMUsage", ID: hash + "/" + u.Model, Name: u.Model + " via " + key, Team: team, Owner: owner,
		findingID: "litellm/usage/" + hash + "/" + u.Model, shortID: u.Model, displayName: fmt.Sprintf("%s -> %s", key, u.Model), AI: &u, MonthlyCostUSD: u.CostUSD,
		Metrics: map[string]float64{"requests": float64(u.Requests), "prompt_tokens": float64(u.PromptTokens), "completion_tokens": float64(u.CompletionTokens)}}
	if u.PromptTokens > 0 {
		r.Metrics["cached_prompt_pct"] = 100 * float64(u.CachedTokens) / float64(u.PromptTokens)
	}
	if u.Requests > 0 {
		r.Metrics["avg_prompt_tokens"] = float64(u.PromptTokens) / float64(u.Requests)
	}
	return r
}
