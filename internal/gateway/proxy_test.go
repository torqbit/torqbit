package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/torqbit/torqbit/internal/config"
)

// fakeUpstream records requests and answers like OpenAI / Azure.
type fakeUpstream struct {
	mu    sync.Mutex
	calls []recorded
	srv   *httptest.Server
}

type recorded struct {
	Path, Query, Auth, APIKey, Fallback string
	Body                                map[string]any
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	f := &fakeUpstream{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		f.mu.Lock()
		f.calls = append(f.calls, recorded{r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("api-key"), r.Header.Get(HeaderFallback), b})
		f.mu.Unlock()
		model, _ := b["model"].(string)
		if s, _ := b["stream"].(bool); s {
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			for _, chunk := range []string{"Hel", "lo"} {
				fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", model, chunk)
				fl.Flush()
			}
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":2,\"total_tokens\":22}}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"x","model":%q,"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`, model)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeUpstream) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }
func (f *fakeUpstream) last() recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func testConfig(upstreamURL string) *config.Config {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.Upstream{
		"openai": {Type: config.UpstreamOpenAI, BaseURL: upstreamURL, APIKey: "sk-upstream"},
		"azure":  {Type: config.UpstreamAzure, BaseURL: upstreamURL, APIKey: "az-upstream", APIVersion: "2024-10-21"},
	}
	cfg.Proxy.DefaultUpstream = "openai"
	cfg.Teams = []config.Team{
		{Name: "search", Keys: []string{"tb-search"}, Models: []config.ModelQuota{
			{Model: "gpt-4o", TPM: 300, FallbackDeployment: "gpt-4o-mini"},
			{Model: "gpt-4o-mini", TPM: 100000},
		}},
		{Name: "strict", Keys: []string{"tb-strict"}, Models: []config.ModelQuota{{Model: "gpt-4o", TPM: 160}}},
		{Name: "azure-team", Keys: []string{"tb-azure"}, Upstream: "azure"},
		{Name: "broke", Keys: []string{"tb-broke"}, Models: []config.ModelQuota{{Model: "gpt-4o", MonthlyBudgetUSD: 0.0001}}},
	}
	return cfg
}

type countingRecorder struct {
	NopRecorder
	mu        sync.Mutex
	events    []RequestEvent
	throttled []LimitKind
	fallbacks int
}

func (c *countingRecorder) RequestCompleted(e RequestEvent) {
	c.mu.Lock()
	c.events = append(c.events, e)
	c.mu.Unlock()
}
func (c *countingRecorder) Throttled(_, _ string, l LimitKind) {
	c.mu.Lock()
	c.throttled = append(c.throttled, l)
	c.mu.Unlock()
}
func (c *countingRecorder) Fallback(string, string, string, LimitKind) {
	c.mu.Lock()
	c.fallbacks++
	c.mu.Unlock()
}

func newTestGateway(t *testing.T, cfg *config.Config, cache *Cache) (*Gateway, *countingRecorder) {
	t.Helper()
	rec := &countingRecorder{}
	g, err := New(Options{Config: cfg, Cache: cache, Recorder: rec})
	if err != nil {
		t.Fatal(err)
	}
	return g, rec
}

func do(g http.Handler, method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

const chatBody = `{"model":"gpt-4o","messages":[{"role":"user","content":"Summarize the quarterly report for me please."}],"temperature":0}`

func TestRejectsUnknownKey(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	for _, key := range []string{"", "nope"} {
		if w := do(g, "POST", "/v1/chat/completions", key, chatBody); w.Code != http.StatusUnauthorized {
			t.Fatalf("key %q: status %d", key, w.Code)
		}
	}
	if up.count() != 0 {
		t.Fatal("unauthenticated request reached upstream")
	}
}

func TestForwardsAndSwapsCredentials(t *testing.T) {
	up := newFakeUpstream(t)
	g, rec := newTestGateway(t, testConfig(up.srv.URL), nil)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody))
	req.Header.Set(HeaderKey, "tb-search")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	c := up.last()
	if c.Path != "/v1/chat/completions" || c.Auth != "Bearer sk-upstream" {
		t.Fatalf("upstream got path=%s auth=%q", c.Path, c.Auth)
	}
	if w.Header().Get(HeaderTeam) != "search" || w.Header().Get(HeaderModel) != "gpt-4o" {
		t.Fatalf("headers: %v", w.Header())
	}
	u := g.limiter.Usage("search", "gpt-4o")
	if u.PromptTokens != 100 || u.CompletionTokens != 50 || u.Requests != 1 {
		t.Fatalf("usage not recorded from upstream usage: %+v", u)
	}
	if len(rec.events) != 1 || rec.events[0].CostUSD <= 0 || rec.events[0].Estimated {
		t.Fatalf("events: %+v", rec.events)
	}
}

func TestFallbackRewritesModel(t *testing.T) {
	up := newFakeUpstream(t)
	g, rec := newTestGateway(t, testConfig(up.srv.URL), nil)
	// First call consumes 150 of the 300 TPM; the 2nd pushes it to 300.
	for i := 0; i < 2; i++ {
		if w := do(g, "POST", "/v1/chat/completions", "tb-search", chatBody); w.Code != 200 || w.Header().Get(HeaderFallback) != "" {
			t.Fatalf("call %d: status %d fallback %q", i, w.Code, w.Header().Get(HeaderFallback))
		}
	}
	w := do(g, "POST", "/v1/chat/completions", "tb-search", chatBody)
	if w.Code != 200 {
		t.Fatalf("fallback call status %d: %s", w.Code, w.Body)
	}
	if fb := w.Header().Get(HeaderFallback); !strings.HasPrefix(fb, "gpt-4o->gpt-4o-mini") || !strings.Contains(fb, "reason=tpm") {
		t.Fatalf("fallback header = %q", fb)
	}
	c := up.last()
	if c.Body["model"] != "gpt-4o-mini" || c.Fallback == "" {
		t.Fatalf("upstream body model = %v, fallback header %q", c.Body["model"], c.Fallback)
	}
	if w.Header().Get(HeaderModel) != "gpt-4o-mini" {
		t.Fatalf("model header = %q", w.Header().Get(HeaderModel))
	}
	if g.limiter.Usage("search", "gpt-4o-mini").Requests != 1 {
		t.Fatal("fallback usage should be charged to the fallback model")
	}
	if rec.fallbacks != 1 || len(rec.throttled) != 1 {
		t.Fatalf("recorder fallbacks=%d throttled=%v", rec.fallbacks, rec.throttled)
	}
}

func TestReturns429WithoutFallback(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	do(g, "POST", "/v1/chat/completions", "tb-strict", chatBody) // 150 tokens of 160
	w := do(g, "POST", "/v1/chat/completions", "tb-strict", chatBody)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After")
	}
	var e struct {
		Error struct {
			Type, Code, Message, Limit string
			Team                       string  `json:"team"`
			LimitValue                 float64 `json:"limit_value"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.Error.Type != "torqbit_quota_exceeded" || e.Error.Code != "tpm_exceeded" || e.Error.Limit != "tpm" || e.Error.LimitValue != 160 || e.Error.Team != "strict" {
		t.Fatalf("error body: %s", w.Body)
	}
	if up.count() != 1 {
		t.Fatalf("throttled request reached upstream (%d calls)", up.count())
	}
}

func TestMonthlyBudgetRejects(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	do(g, "POST", "/v1/chat/completions", "tb-broke", chatBody)
	w := do(g, "POST", "/v1/chat/completions", "tb-broke", chatBody)
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "monthly_budget_usd") {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
}

func TestAzureRouting(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	req := httptest.NewRequest("POST", "/openai/deployments/prod-gpt4o/chat/completions?api-version=2025-01-01-preview",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("api-key", "tb-azure")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	c := up.last()
	if c.Path != "/openai/deployments/prod-gpt4o/chat/completions" || c.Query != "api-version=2025-01-01-preview" || c.APIKey != "az-upstream" || c.Auth != "" {
		t.Fatalf("azure upstream call: %+v", c)
	}
}

func TestOpenAIStyleClientToAzureUpstream(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	if w := do(g, "POST", "/v1/chat/completions", "tb-azure", chatBody); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if c := up.last(); c.Path != "/openai/deployments/gpt-4o/chat/completions" || c.Query != "api-version=2024-10-21" {
		t.Fatalf("translated call: %+v", c)
	}
}

func TestStreamingPassThroughAndCounting(t *testing.T) {
	up := newFakeUpstream(t)
	g, rec := newTestGateway(t, testConfig(up.srv.URL), nil)
	srv := httptest.NewServer(g)
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer tb-search")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(data), `"content":"Hel"`) || !strings.Contains(string(data), "[DONE]") {
		t.Fatalf("stream not passed through: %s", data)
	}
	so, _ := up.last().Body["stream_options"].(map[string]any)
	if so["include_usage"] != true {
		t.Fatalf("stream_options.include_usage not injected: %v", up.last().Body)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		n := len(rec.events)
		rec.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	u := g.limiter.Usage("search", "gpt-4o")
	if u.PromptTokens != 20 || u.CompletionTokens != 2 {
		t.Fatalf("stream usage = %+v", u)
	}
}

func TestCacheHitSkipsUpstreamAndQuota(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), NewCache(time.Minute, 100, 0))
	w1 := do(g, "POST", "/v1/chat/completions", "tb-search", chatBody)
	w2 := do(g, "POST", "/v1/chat/completions", "tb-search", chatBody)
	if w1.Header().Get(HeaderCache) != "MISS" || w2.Header().Get(HeaderCache) != "HIT" {
		t.Fatalf("cache headers: %q then %q", w1.Header().Get(HeaderCache), w2.Header().Get(HeaderCache))
	}
	if w1.Body.String() != w2.Body.String() {
		t.Fatal("cached body differs")
	}
	if up.count() != 1 {
		t.Fatalf("upstream called %d times, want 1", up.count())
	}
	if u := g.limiter.Usage("search", "gpt-4o"); u.Requests != 1 || u.TokensLastMinute != 150 {
		t.Fatalf("cache hit should not consume quota: %+v", u)
	}
	// Another team never sees this team's cached answer.
	do(g, "POST", "/v1/chat/completions", "tb-strict", chatBody)
	if up.count() != 2 {
		t.Fatal("cache leaked across teams")
	}
}

func TestUpstreamErrorRefundsReservation(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	defer bad.Close()
	g, _ := newTestGateway(t, testConfig(bad.URL), nil)
	w := do(g, "POST", "/v1/chat/completions", "tb-search", chatBody)
	if w.Code != 500 {
		t.Fatalf("status %d", w.Code)
	}
	if u := g.limiter.Usage("search", "gpt-4o"); u.TokensLastMinute != 0 || u.Requests != 0 {
		t.Fatalf("failed request charged: %+v", u)
	}
}

func TestBadRequests(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	if w := do(g, "POST", "/v1/chat/completions", "tb-search", `not json`); w.Code != 400 {
		t.Fatalf("invalid json: %d", w.Code)
	}
	if w := do(g, "POST", "/v1/chat/completions", "tb-search", `{"messages":[]}`); w.Code != 400 {
		t.Fatalf("missing model: %d", w.Code)
	}
	if w := do(g, "GET", "/v1/files", "tb-search", ``); w.Code != 404 {
		t.Fatalf("unsupported endpoint: %d", w.Code)
	}
}

func TestUsageEndpoint(t *testing.T) {
	up := newFakeUpstream(t)
	g, _ := newTestGateway(t, testConfig(up.srv.URL), nil)
	do(g, "POST", "/v1/chat/completions", "tb-search", chatBody)
	w := do(g, "GET", "/torqbit/v1/usage", "tb-search", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"month_requests":1`) {
		t.Fatalf("usage endpoint: %d %s", w.Code, w.Body)
	}
}

func TestEstimatePromptTokens(t *testing.T) {
	b := body(t, `{"messages":[{"role":"system","content":"abcd"},{"role":"user","content":[{"type":"text","text":"abcdefgh"}]}]}`)
	// 12 chars -> 3 tokens, + 2 messages * 4 + 3 priming
	if got := estimatePromptTokens(b, endpointChat); got != 14 {
		t.Fatalf("estimate = %d, want 14", got)
	}
	if got := estimatePromptTokens(body(t, `{"input":["abcd","abcdefgh"]}`), endpointEmbeddings); got != 3 {
		t.Fatalf("embedding estimate = %d, want 3", got)
	}
}
