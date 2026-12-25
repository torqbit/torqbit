// Package gateway implements an OpenAI-, Azure OpenAI- and Gemini-compatible
// reverse proxy that enforces per-team token and budget limits, falls back
// to cheaper models, and caches repeated prompts. Prompt and completion text
// is never logged or exported.
package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/pricing"
)

// Header names.
const (
	HeaderKey      = "X-Torqbit-Key"
	HeaderTeam     = "X-Torqbit-Team"
	HeaderModel    = "X-Torqbit-Model"
	HeaderFallback = "X-Torqbit-Fallback"
	HeaderCache    = "X-Torqbit-Cache"
	HeaderEstimate = "X-Torqbit-Tokens-Estimated"
)

const (
	maxFallbackHops     = 3
	maxResponseBytes    = 64 << 20
	defaultAzureVersion = "2024-10-21"
)

// Endpoint kinds.
const (
	endpointChat       = "chat/completions"
	endpointEmbeddings = "embeddings"
)

// RequestEvent describes a finished request for metrics. It carries no
// prompt or completion text.
type RequestEvent struct {
	Team             string
	Model            string // model actually used
	RequestedModel   string
	Upstream         string
	Endpoint         string
	Status           int
	PromptTokens     int64
	CompletionTokens int64
	CostUSD          float64
	Latency          time.Duration
	Cached           bool
	Streamed         bool
	Estimated        bool
}

// Recorder receives gateway events (Prometheus, cloud shipper, ...).
type Recorder interface {
	RequestCompleted(RequestEvent)
	Throttled(team, model string, limit LimitKind)
	Fallback(team, from, to string, reason LimitKind)
	CacheLookup(hit bool)
}

// NopRecorder discards events.
type NopRecorder struct{}

// RequestCompleted implements Recorder.
func (NopRecorder) RequestCompleted(RequestEvent) {}

// Throttled implements Recorder.
func (NopRecorder) Throttled(string, string, LimitKind) {}

// Fallback implements Recorder.
func (NopRecorder) Fallback(string, string, string, LimitKind) {}

// CacheLookup implements Recorder.
func (NopRecorder) CacheLookup(bool) {}

// MultiRecorder fans events out to several recorders.
type MultiRecorder []Recorder

// RequestCompleted implements Recorder.
func (m MultiRecorder) RequestCompleted(e RequestEvent) {
	for _, r := range m {
		r.RequestCompleted(e)
	}
}

// Throttled implements Recorder.
func (m MultiRecorder) Throttled(team, model string, l LimitKind) {
	for _, r := range m {
		r.Throttled(team, model, l)
	}
}

// Fallback implements Recorder.
func (m MultiRecorder) Fallback(team, from, to string, l LimitKind) {
	for _, r := range m {
		r.Fallback(team, from, to, l)
	}
}

// CacheLookup implements Recorder.
func (m MultiRecorder) CacheLookup(hit bool) {
	for _, r := range m {
		r.CacheLookup(hit)
	}
}

// Options configures a Gateway.
type Options struct {
	Config     *config.Config
	Limiter    Limiter
	Cache      *Cache // nil disables caching
	Prices     *pricing.Table
	Recorder   Recorder
	Logger     *slog.Logger
	HTTPClient *http.Client
}

// Gateway is the HTTP handler for the AI token gateway.
type Gateway struct {
	cfg      *config.Config
	teams    map[[32]byte]*config.Team
	limiter  Limiter
	cache    *Cache
	prices   *pricing.Table
	rec      Recorder
	log      *slog.Logger
	client   *http.Client
	mux      *http.ServeMux
	unpriced sync.Map // models already warned about
}

// New validates options and builds a Gateway.
func New(o Options) (*Gateway, error) {
	if o.Config == nil {
		return nil, errors.New("gateway: config is required")
	}
	if o.Limiter == nil {
		o.Limiter = NewSlidingWindowLimiter()
	}
	if o.Prices == nil {
		o.Prices = pricing.NewTable(o.Config.ModelPricing)
	}
	if o.Recorder == nil {
		o.Recorder = NopRecorder{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.HTTPClient == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = 100
		t.ResponseHeaderTimeout = o.Config.Proxy.UpstreamTimeout
		o.HTTPClient = &http.Client{Transport: t}
	}
	g := &Gateway{
		cfg: o.Config, teams: map[[32]byte]*config.Team{}, limiter: o.Limiter, cache: o.Cache,
		prices: o.Prices, rec: o.Recorder, log: o.Logger, client: o.HTTPClient,
	}
	for i := range o.Config.Teams {
		t := &o.Config.Teams[i]
		for _, k := range t.Keys {
			g.teams[sha256.Sum256([]byte(k))] = t
		}
	}
	if len(g.teams) == 0 {
		g.log.Warn("no team keys configured: every request will be rejected with 401")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", g.route(config.UpstreamOpenAI, endpointChat))
	mux.HandleFunc("POST /v1/embeddings", g.route(config.UpstreamOpenAI, endpointEmbeddings))
	mux.HandleFunc("POST /openai/deployments/{deployment}/chat/completions", g.route(config.UpstreamAzure, endpointChat))
	mux.HandleFunc("POST /openai/deployments/{deployment}/embeddings", g.route(config.UpstreamAzure, endpointEmbeddings))
	mux.HandleFunc("POST /v1beta/openai/chat/completions", g.route(config.UpstreamGemini, endpointChat))
	mux.HandleFunc("POST /v1beta/openai/embeddings", g.route(config.UpstreamGemini, endpointEmbeddings))
	mux.HandleFunc("GET /torqbit/v1/usage", g.handleUsage)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unsupported_endpoint", fmt.Sprintf("torqbit does not proxy %s %s", r.Method, r.URL.Path), nil)
	})
	g.mux = mux
	return g, nil
}

// ServeHTTP implements http.Handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) { g.mux.ServeHTTP(w, r) }

// AIUsage exports month-to-date usage (no prompt data).
func (g *Gateway) AIUsage() []Usage { return g.limiter.Snapshot() }

func (g *Gateway) authenticate(r *http.Request) *config.Team {
	key := r.Header.Get(HeaderKey)
	if key == "" {
		if a := r.Header.Get("Authorization"); len(a) > 7 && strings.EqualFold(a[:7], "bearer ") {
			key = strings.TrimSpace(a[7:])
		}
	}
	if key == "" {
		key = r.Header.Get("api-key") // Azure SDKs send the key here
	}
	if key == "" {
		return nil
	}
	return g.teams[sha256.Sum256([]byte(key))]
}

// attempt is one step of the fallback chain.
type attempt struct {
	model string
	quota config.ModelQuota
}

func (g *Gateway) route(style, endpoint string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		team := g.authenticate(r)
		if team == nil {
			writeError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_api_key",
				"missing or unknown Torqbit key: send X-Torqbit-Key or Authorization: Bearer <key>", nil)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, g.maxBody()))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				writeError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "request body too large", nil)
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_request_error", "read_error", "cannot read request body", nil)
			return
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object", nil)
			return
		}
		model := r.PathValue("deployment")
		if model == "" {
			_ = json.Unmarshal(body["model"], &model)
		}
		if model == "" {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "model_required", "model (or Azure deployment) is required", nil)
			return
		}
		var stream bool
		_ = json.Unmarshal(body["stream"], &stream)
		promptEst := estimatePromptTokens(body, endpoint)

		// Walk the fallback chain until a model has capacity.
		var (
			res      *Reservation
			chosen   attempt
			first    Decision
			hops     []string
			visited  = map[string]bool{}
			current  = model
			fallback LimitKind
		)
		for i := 0; i <= maxFallbackHops && current != "" && !visited[current]; i++ {
			visited[current] = true
			q, _ := team.Quota(current)
			cost := g.cost(q, current, promptEst, 0)
			rr, d := g.limiter.Reserve(team.Name, current, Limits{TPM: q.TPM, TPH: q.TPH, MonthlyBudgetUSD: q.MonthlyBudgetUSD}, promptEst, cost)
			if d.Allowed {
				res, chosen = rr, attempt{current, q}
				break
			}
			if i == 0 {
				first, fallback = d, d.Limit
			}
			g.rec.Throttled(team.Name, current, d.Limit)
			hops = append(hops, current)
			if q.FallbackDeployment != "" {
				g.rec.Fallback(team.Name, current, q.FallbackDeployment, d.Limit)
			}
			current = q.FallbackDeployment
		}
		if res == nil {
			g.reject(w, team.Name, model, first, hops)
			g.rec.RequestCompleted(RequestEvent{Team: team.Name, Model: model, RequestedModel: model, Endpoint: endpoint, Status: http.StatusTooManyRequests, Latency: time.Since(start)})
			return
		}
		fallbackHeader := ""
		if chosen.model != model {
			fallbackHeader = fmt.Sprintf("%s->%s; reason=%s", model, chosen.model, fallback)
			w.Header().Set(HeaderFallback, fallbackHeader)
		}
		w.Header().Set(HeaderTeam, team.Name)
		w.Header().Set(HeaderModel, chosen.model)

		upName := firstNonEmpty(chosen.quota.Upstream, team.Upstream, g.cfg.Proxy.DefaultUpstream)
		up, ok := g.cfg.Upstreams[upName]
		if !ok {
			res.Cancel()
			writeError(w, http.StatusBadGateway, "server_error", "upstream_not_configured", fmt.Sprintf("upstream %q is not configured", upName), nil)
			return
		}

		ev := RequestEvent{Team: team.Name, Model: chosen.model, RequestedModel: model, Upstream: upName, Endpoint: endpoint, Streamed: stream}

		// Exact-match cache for non-streaming requests.
		cacheKey := ""
		if g.cache != nil && !stream && g.cacheable(body) {
			scope := team.Name
			if g.cfg.Proxy.Cache.SharedAcrossTeams {
				scope = ""
			}
			cacheKey = CacheKey(scope, endpoint, chosen.model, body)
			if hit, ok := g.cache.Get(cacheKey); ok {
				g.rec.CacheLookup(true)
				res.Cancel()
				copyHeader(w.Header(), hit.Header)
				w.Header().Set(HeaderCache, "HIT")
				w.WriteHeader(hit.Status)
				_, _ = w.Write(hit.Body)
				ev.Status, ev.Cached, ev.Latency = hit.Status, true, time.Since(start)
				g.rec.RequestCompleted(ev)
				g.logRequest(ev, fallbackHeader)
				return
			}
			g.rec.CacheLookup(false)
			w.Header().Set(HeaderCache, "MISS")
		}

		outReq, err := g.buildUpstreamRequest(r, up, endpoint, chosen.model, body, stream, fallbackHeader)
		if err != nil {
			res.Cancel()
			writeError(w, http.StatusBadGateway, "server_error", "upstream_request", err.Error(), nil)
			return
		}
		resp, err := g.client.Do(outReq)
		if err != nil {
			res.Cancel()
			status := http.StatusBadGateway
			if errors.Is(err, context.DeadlineExceeded) {
				status = http.StatusGatewayTimeout
			}
			if r.Context().Err() != nil {
				status = 499 // client closed request
			}
			g.log.Warn("upstream request failed", "team", team.Name, "model", chosen.model, "upstream", upName, "err", err)
			writeError(w, status, "server_error", "upstream_unavailable", "upstream request failed", nil)
			ev.Status, ev.Latency = status, time.Since(start)
			g.rec.RequestCompleted(ev)
			return
		}
		defer resp.Body.Close()

		copyHeader(w.Header(), resp.Header)
		ok2xx := resp.StatusCode >= 200 && resp.StatusCode < 300
		if stream && ok2xx && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			g.forwardStream(w, resp, res, promptEst, chosen, &ev)
		} else {
			g.forwardJSON(w, resp, res, promptEst, chosen, &ev, cacheKey)
		}
		ev.Latency = time.Since(start)
		g.rec.RequestCompleted(ev)
		g.logRequest(ev, fallbackHeader)
	}
}

func (g *Gateway) maxBody() int64 {
	if g.cfg.Proxy.MaxBodyBytes > 0 {
		return g.cfg.Proxy.MaxBodyBytes
	}
	return 10 << 20
}

func (g *Gateway) cacheable(body map[string]json.RawMessage) bool {
	if !g.cfg.Proxy.Cache.DeterministicOnly {
		return true
	}
	var t float64
	raw, ok := body["temperature"]
	return ok && json.Unmarshal(raw, &t) == nil && t == 0
}

func (g *Gateway) cost(q config.ModelQuota, model string, prompt, completion int64) float64 {
	pm := firstNonEmpty(q.PricingModel, model)
	p, ok := g.prices.Lookup(pm)
	if !ok {
		if _, warned := g.unpriced.LoadOrStore(pm, true); !warned {
			g.log.Warn("no price for model; budget limits treat it as free (add it under model_pricing)", "model", pm)
		}
		return 0
	}
	return p.Cost(prompt, completion)
}

func (g *Gateway) reject(w http.ResponseWriter, team, model string, d Decision, hops []string) {
	secs := int(math.Ceil(d.RetryAfter.Seconds()))
	if secs > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	w.Header().Set(HeaderTeam, team)
	var msg string
	switch d.Limit {
	case LimitBudget:
		msg = fmt.Sprintf("team %q exhausted its monthly budget for %q: $%.2f of $%.2f spent", team, model, d.Used, d.Max)
	case LimitTPH:
		msg = fmt.Sprintf("team %q exceeded its tokens-per-hour limit for %q: %.0f used + %.0f requested > %.0f", team, model, d.Used, d.Requested, d.Max)
	default:
		msg = fmt.Sprintf("team %q exceeded its tokens-per-minute limit for %q: %.0f used + %.0f requested > %.0f", team, model, d.Used, d.Requested, d.Max)
	}
	if len(hops) > 1 {
		msg += fmt.Sprintf("; fallbacks also exhausted (%s)", strings.Join(hops[1:], ", "))
	}
	writeError(w, http.StatusTooManyRequests, "torqbit_quota_exceeded", string(d.Limit)+"_exceeded", msg, map[string]any{
		"team": team, "model": model, "limit": d.Limit, "limit_value": d.Max, "used": d.Used,
		"requested": d.Requested, "retry_after_seconds": secs, "tried_models": hops,
	})
}

func (g *Gateway) buildUpstreamRequest(in *http.Request, up config.Upstream, endpoint, model string, body map[string]json.RawMessage, stream bool, fallbackHeader string) (*http.Request, error) {
	var target string
	base := strings.TrimRight(up.BaseURL, "/")
	switch up.Type {
	case config.UpstreamAzure:
		v := firstNonEmpty(in.URL.Query().Get("api-version"), up.APIVersion, defaultAzureVersion)
		target = fmt.Sprintf("%s/openai/deployments/%s/%s?api-version=%s", base, url.PathEscape(model), endpoint, url.QueryEscape(v))
	case config.UpstreamGemini:
		if base == "" {
			base = "https://generativelanguage.googleapis.com"
		}
		base = strings.TrimSuffix(base, "/v1beta/openai")
		target = fmt.Sprintf("%s/v1beta/openai/%s", base, endpoint)
	default:
		if base == "" {
			base = "https://api.openai.com"
		}
		base = strings.TrimSuffix(base, "/v1")
		target = fmt.Sprintf("%s/v1/%s", base, endpoint)
	}

	// Rewrite the model and ensure streamed usage is reported.
	out := make(map[string]json.RawMessage, len(body)+1)
	for k, v := range body {
		out[k] = v
	}
	mj, _ := json.Marshal(model)
	out["model"] = mj
	if stream && endpoint == endpointChat && up.StreamUsageEnabled() {
		var so map[string]json.RawMessage
		_ = json.Unmarshal(out["stream_options"], &so)
		if so == nil {
			so = map[string]json.RawMessage{}
		}
		if _, set := so["include_usage"]; !set {
			so["include_usage"] = json.RawMessage("true")
			b, _ := json.Marshal(so)
			out["stream_options"] = b
		}
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	ctx := in.Context()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"Accept", "OpenAI-Beta", "OpenAI-Organization", "OpenAI-Project", "X-Request-Id", "Traceparent"} {
		if v := in.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "torqbit-gateway")
	if fallbackHeader != "" {
		req.Header.Set(HeaderFallback, fallbackHeader)
	}
	switch up.Type {
	case config.UpstreamAzure:
		req.Header.Set("api-key", up.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+up.APIKey)
	}
	return req, nil
}

// forwardStream relays SSE chunks as they arrive, flushing after every read.
func (g *Gateway) forwardStream(w http.ResponseWriter, resp *http.Response, res *Reservation, promptEst int64, a attempt, ev *RequestEvent) {
	w.Header().Del("Content-Length")
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	counter := &SSECounter{}
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			_, _ = counter.Write(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				break // client went away; still bill what was generated so far
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			break
		}
	}
	u := counter.Result(promptEst)
	cost := g.cost(a.quota, a.model, u.PromptTokens, u.CompletionTokens)
	res.Commit(u.PromptTokens, u.CompletionTokens, cost)
	ev.Status, ev.PromptTokens, ev.CompletionTokens, ev.CostUSD, ev.Estimated = resp.StatusCode, u.PromptTokens, u.CompletionTokens, cost, !u.FromUsage
}

type jsonResponse struct {
	Usage   *usagePayload `json:"usage"`
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

func (g *Gateway) forwardJSON(w http.ResponseWriter, resp *http.Response, res *Reservation, promptEst int64, a attempt, ev *RequestEvent, cacheKey string) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		res.Cancel()
		writeError(w, http.StatusBadGateway, "server_error", "upstream_read", "failed reading upstream response", nil)
		ev.Status = http.StatusBadGateway
		return
	}
	ev.Status = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.Cancel() // providers do not bill failed requests
	} else {
		var jr jsonResponse
		_ = json.Unmarshal(data, &jr)
		prompt, completion, estimated := promptEst, int64(0), true
		if jr.Usage != nil && (jr.Usage.PromptTokens > 0 || jr.Usage.TotalTokens > 0) {
			prompt, completion, estimated = jr.Usage.PromptTokens, jr.Usage.CompletionTokens, false
		} else {
			for _, c := range jr.Choices {
				var s string
				if json.Unmarshal(c.Message.Content, &s) == nil {
					completion += EstimateTokens(s)
				}
			}
		}
		cost := g.cost(a.quota, a.model, prompt, completion)
		res.Commit(prompt, completion, cost)
		ev.PromptTokens, ev.CompletionTokens, ev.CostUSD, ev.Estimated = prompt, completion, cost, estimated
		if estimated {
			w.Header().Set(HeaderEstimate, "true")
		}
		if cacheKey != "" && resp.StatusCode == http.StatusOK {
			h := http.Header{}
			h.Set("Content-Type", resp.Header.Get("Content-Type"))
			g.cache.Set(cacheKey, &CachedResponse{Status: resp.StatusCode, Header: h, Body: data, PromptTokens: prompt, CompletionTokens: completion})
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

func (g *Gateway) logRequest(ev RequestEvent, fallback string) {
	attrs := []any{"team", ev.Team, "model", ev.Model, "status", ev.Status, "prompt_tokens", ev.PromptTokens,
		"completion_tokens", ev.CompletionTokens, "cost_usd", ev.CostUSD, "latency_ms", ev.Latency.Milliseconds(),
		"stream", ev.Streamed, "cached", ev.Cached}
	if fallback != "" {
		attrs = append(attrs, "fallback", fallback)
	}
	if ev.Estimated {
		attrs = append(attrs, "estimated", true)
	}
	g.log.Info("ai request", attrs...)
}

// handleUsage lets a team inspect its own quotas and consumption.
func (g *Gateway) handleUsage(w http.ResponseWriter, r *http.Request) {
	team := g.authenticate(r)
	if team == nil {
		writeError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_api_key", "missing or unknown Torqbit key", nil)
		return
	}
	type modelView struct {
		Usage
		Limits config.ModelQuota `json:"limits"`
	}
	seen := map[string]bool{}
	var models []modelView
	for _, q := range team.Models {
		seen[q.Model] = true
		models = append(models, modelView{g.limiter.Usage(team.Name, q.Model), q})
	}
	for _, u := range g.limiter.Snapshot() {
		if u.Team == team.Name && !seen[u.Model] {
			q, _ := team.Quota(u.Model)
			models = append(models, modelView{u, q})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"team": team.Name, "models": models})
}

// estimatePromptTokens estimates input tokens from messages or input.
func estimatePromptTokens(body map[string]json.RawMessage, endpoint string) int64 {
	if endpoint == endpointEmbeddings {
		var s string
		if json.Unmarshal(body["input"], &s) == nil {
			return max(EstimateTokens(s), 1)
		}
		var arr []string
		if json.Unmarshal(body["input"], &arr) == nil {
			var n int64
			for _, x := range arr {
				n += EstimateTokens(x)
			}
			return max(n, 1)
		}
		return 1
	}
	var msgs []struct {
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(body["messages"], &msgs)
	var chars int
	for _, m := range msgs {
		chars += contentChars(m.Content)
	}
	// ~4 tokens of per-message overhead (role, separators) plus priming.
	n := EstimateTokensFromChars(chars) + int64(4*len(msgs)) + 3
	if raw, ok := body["tools"]; ok {
		n += EstimateTokensFromChars(len(raw))
	}
	return n
}

func contentChars(raw json.RawMessage) int {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return utf8.RuneCountInString(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return 0
	}
	n := 0
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text":
			n += utf8.RuneCountInString(p.Text)
		case "image_url", "input_image":
			n += 85 * 4 // low-detail image tile cost
		}
	}
	return n
}

var hopHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true, "Content-Length": true,
	"Content-Encoding": true, "Set-Cookie": true,
}

func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		if hopHeaders[http.CanonicalHeaderKey(k)] {
			continue
		}
		dst[k] = append([]string(nil), vv...)
	}
}

func writeError(w http.ResponseWriter, status int, typ, code, msg string, extra map[string]any) {
	e := map[string]any{"message": msg, "type": typ, "code": code}
	for k, v := range extra {
		e[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Del("Content-Length")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": e})
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
