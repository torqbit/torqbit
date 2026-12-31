package audit

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/torqbit/torqbit/internal/config"
)

// replay serves recorded responses. A status such as "500" stands for a
// failing endpoint. Anything but an authorized GET fails the test.
func replay(t *testing.T, dir, token string, files map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: collectors must only read", r.Method, r.URL)
		}
		if got := r.Header.Get("Authorization"); token != "" && got != "Bearer "+token {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		name, ok := files[r.URL.Path+"#"+r.URL.Query().Get("page")]
		if !ok {
			name, ok = files[r.URL.Path]
		}
		var status int
		if !ok {
			status = 404
		} else if _, err := fmt.Sscanf(name, "%3d", &status); err != nil {
			status = 0
		}
		if status != 0 {
			http.Error(w, "recorded failure", status)
			return
		}
		raw, err := os.ReadFile(filepath.Join("testdata", dir, name))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func byName(t *testing.T, rs []*Resource, k Kind, name string) *Resource {
	t.Helper()
	i := slices.IndexFunc(rs, func(r *Resource) bool { return r.Kind == k && r.Name == name })
	if i < 0 {
		t.Fatalf("no %s %q", k, name)
	}
	return rs[i]
}

func findings(fs []WasteFinding) (out []string) {
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s %s %s $%.2f", f.RuleID, f.ResourceName, f.Severity, f.MonthlySavingsUSD))
	}
	slices.Sort(out)
	return out
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func approx(t *testing.T, name string, got, want float64) {
	t.Helper()
	if !near(got, want) {
		t.Fatalf("%s = %.4f, want %.4f", name, got, want)
	}
}

var recordedAt = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// --- LiteLLM -----------------------------------------------------------------

var litellmFiles = map[string]string{
	"/key/list#1": "keys-1.json", "/key/list#2": "keys-2.json", "/team/list": "teams.json",
	"/user/daily/activity#1": "usage-1.json", "/user/daily/activity#2": "usage-2.json", "/tag/daily/activity": "tags.json",
}

func litellm(url, token string) *LiteLLMCollector {
	c := NewLiteLLMCollector(config.AuditConfig{LiteLLM: config.LiteLLMAuditConfig{URL: url + "/", APIKey: token}}, nil)
	c.now = func() time.Time { return recordedAt }
	return c
}

func TestLiteLLM(t *testing.T) {
	c := litellm(replay(t, "litellm", "sk-secret", litellmFiles), "sk-secret")
	inv, err := c.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Scopes) != 2 {
		t.Errorf("scopes %+v", inv.Scopes)
	}
	var keys []string
	for _, r := range inv.Resources {
		if r.Kind == KindAIKey {
			keys = append(keys, r.Name)
		}
	}
	slices.Sort(keys)
	if got := strings.Join(keys, " "); got != "admin-made capped-team dev-1 dev-2 dev-3 dev-4 dev-5 quiet rag shared tiered" {
		t.Errorf("keys: %s", got) // without blocked, expired and dashboard keys
	}
	rag := inv.Resources[slices.IndexFunc(inv.Resources, func(r *Resource) bool { return r.Kind == KindAIUsage && r.Name == "openai/gpt-4o via rag" })]
	if u := rag.AI; rag.Team != "legal" || u.Requests != 20_000 || u.PromptTokens != 100_000_000 || u.CachedTokens != 2_000_000 || u.CostUSD != 260 || !near(rag.Metrics["cached_prompt_pct"], 2) {
		t.Errorf("pages were not added up: %+v %v", rag.AI, rag.Metrics)
	}

	fs := defaultEngine().Evaluate(inv.Resources)
	sum := Summarize(fs, nil)
	wantLines(t, findings(sum.Findings),
		// 40M tokens x $100 / (40M + 5 x 2M) x 25%, as the model has no list price
		"AI-01 capped-team -> acme-tuned low $20.00",
		// 98M tokens x $2.50 x 25%
		"AI-01 rag -> openai/gpt-4o medium $61.25",
		"AI-03 key admin-made medium $0.00",
		"AI-03 key shared medium $0.00",
		"AI-04 key dev-5 medium $0.00",
	)
	for _, f := range sum.Findings {
		cmd := f.Actions[0].Command
		if f.ResourceName == "key shared" && (!strings.Contains(cmd, `"max_budget":60`) || !strings.Contains(cmd, c.client.base+"/key/update")) {
			t.Errorf("fix: %s", cmd)
		}
		if f.RuleID == "AI-04" && (!strings.Contains(f.Reason, "10.0 times the median of $70.00") || !strings.Contains(cmd, `"max_budget":210`)) {
			t.Errorf("outlier: %s\n%s", f.Reason, cmd)
		}
	}
}

func TestLiteLLMIncomplete(t *testing.T) {
	with := func(path, status string) map[string]string {
		m := map[string]string{}
		for k, v := range litellmFiles {
			m[k] = v
		}
		m[path] = status
		return m
	}
	t.Run("teams unreadable", func(t *testing.T) { // a team budget may exist
		inv, err := litellm(replay(t, "litellm", "k", with("/team/list", "403")), "k").Discover(t.Context())
		if err == nil || !byName(t, inv.Resources, KindAIKey, "shared").NoData {
			t.Errorf("err %v", err)
		}
		for _, f := range defaultEngine().Evaluate(inv.Resources) {
			if f.RuleID != "AI-01" {
				t.Errorf("%s judged with missing data", f.RuleID)
			}
		}
	})
	t.Run("usage unreadable", func(t *testing.T) {
		inv, err := litellm(replay(t, "litellm", "k", with("/user/daily/activity#2", "500")), "k").Discover(t.Context())
		if err == nil || len(inv.Scopes) != 1 || inv.Scopes[0].Kind != KindAIKey {
			t.Errorf("err %v, scopes %+v", err, inv.Scopes) // missing usage must not resolve findings
		}
	})
	t.Run("old version without tags", func(t *testing.T) {
		inv, err := litellm(replay(t, "litellm", "k", with("/tag/daily/activity", "404")), "k").Discover(t.Context())
		if err != nil || byName(t, inv.Resources, KindAIKey, "shared").NoData {
			t.Errorf("err %v", err)
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		_, err := litellm(replay(t, "litellm", "right", litellmFiles), "sk-wrong").Discover(t.Context())
		if err == nil || !strings.Contains(err.Error(), "credentials were rejected") || strings.Contains(err.Error(), "sk-wrong") {
			t.Errorf("err %v", err)
		}
	})
	if _, err := litellm("", "").Discover(t.Context()); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("err %v", err)
	}
}

func TestAgentOutlierNeedsPeers(t *testing.T) {
	var rs []*Resource
	for i, usd := range []float64{10, 10, 10, 5000} {
		rs = append(rs, aiKey("gw", fmt.Sprint(i), fmt.Sprint(i), "", "someone", AIKeySpec{AgentUSD: usd}))
	}
	if fs := defaultEngine().Evaluate(rs); len(fs) != 0 {
		t.Errorf("four keys are too few to compare: %v", findings(fs))
	}
}

// --- vLLM --------------------------------------------------------------------

func TestVLLM(t *testing.T) {
	url := replay(t, "vllm", "", map[string]string{"/metrics": "metrics.txt"})
	down := replay(t, "vllm", "", map[string]string{"/metrics": "503"})
	inv, err := NewVLLMCollector(config.AuditConfig{VLLM: config.VLLMAuditConfig{Endpoints: []string{url, down}}}).Discover(t.Context())
	if err == nil || len(inv.Scopes) != 1 || "http://"+inv.Scopes[0].Account != url {
		t.Errorf("err %v, scopes %+v", err, inv.Scopes)
	}
	chat, coder := byName(t, inv.Resources, KindAIModel, "org/chat, {v2}").Metrics, byName(t, inv.Resources, KindAIModel, "coder").Metrics
	if chat["requests"] != 3000 || chat["requests_running"] != 4 || chat["kv_cache_used_pct"] != 50 || chat["prefix_cache_queries"] != 0 || chat["avg_prompt_tokens"] != 3000 {
		t.Errorf("chat %v", chat)
	}
	if coder["prefix_cache_hit_pct"] != 60 {
		t.Errorf("coder %v", coder)
	}
	wantLines(t, findings(Summarize(defaultEngine().Evaluate(inv.Resources), nil).Findings), "AI-01 org/chat, {v2} low $0.00")

	delete(chat, "prefix_cache_queries") // a version without the metric proves nothing
	if fs := defaultEngine().Evaluate(inv.Resources); len(fs) != 0 {
		t.Errorf("got %v", findings(fs))
	}
}

func TestVLLMOtherServer(t *testing.T) {
	url := replay(t, "litellm", "", map[string]string{"/metrics": "tags.json"})
	if _, err := NewVLLMCollector(config.AuditConfig{VLLM: config.VLLMAuditConfig{Endpoints: []string{url}}}).Discover(t.Context()); err == nil {
		t.Error("a server without vLLM metrics was accepted")
	}
}

// --- all -----------------------------------------------------------------------

func TestAdvisoryFindingsIgnoreMinimumSaving(t *testing.T) {
	var scanners []Scanner
	for _, c := range DemoSourceCollectors() {
		scanners = append(scanners, NewScanner(c, defaultEngine()))
	}
	sum := Run(t.Context(), scanners, RunOptions{MinMonthlySavingsUSD: 1e6})
	wantLines(t, findings(sum.Findings),
		"AI-01 contracts-rag -> claude-sonnet-4 medium $336.60",
		"AI-01 llama-3.3-70b-instruct low $0.00",
		"AI-03 key ci-shared medium $0.00",
		"AI-03 key notebooks medium $0.00",
		"AI-04 key dev-emeka medium $0.00",
	)
}
