package audit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/torqbit/torqbit/internal/config"
)

// VLLMCollector reads the Prometheus metrics of vLLM servers.
type VLLMCollector struct{ endpoints []string }

// NewVLLMCollector builds a vLLM collector.
func NewVLLMCollector(a config.AuditConfig) *VLLMCollector {
	return &VLLMCollector{a.VLLM.Endpoints}
}

// Name implements Collector.
func (s *VLLMCollector) Name() Provider { return ProviderVLLM }

// Detect implements Collector.
func (s *VLLMCollector) Detect() (bool, string) {
	if len(s.endpoints) == 0 {
		return false, "audit.vllm.endpoints not set"
	}
	return true, "audit.vllm"
}

// Discover implements Collector.
func (s *VLLMCollector) Discover(ctx context.Context) (*Inventory, error) {
	if len(s.endpoints) == 0 {
		return nil, ErrNotConfigured
	}
	inv := &Inventory{}
	var errs []error
	for _, e := range s.endpoints {
		c := newRESTClient(e, "")
		rs, err := scrapeVLLM(ctx, c)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.host(), err))
			continue
		}
		inv.add(Scope{Account: c.host(), Kind: KindAIModel}, rs)
	}
	return inv, errors.Join(errs...)
}

// Metrics implements Collector; discovery already reads the numbers.
func (s *VLLMCollector) Metrics(context.Context, []*Resource) error { return nil }

func scrapeVLLM(ctx context.Context, c *restClient) ([]*Resource, error) {
	body, err := c.get(ctx, "/metrics", nil)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	models, err := parseVLLM(body)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, errors.New("GET /metrics: no vLLM metrics found")
	}
	var out []*Resource
	for _, name := range sortedKeys(models) {
		out = append(out, servedModel(c.host(), name, models[name]))
	}
	return out, nil
}

// vllmMetrics maps vLLM's names, including those before 0.8, to ours.
var vllmMetrics = map[string]string{
	"vllm:request_success_total":          "requests",
	"vllm:prompt_tokens_total":            "prompt_tokens",
	"vllm:generation_tokens_total":        "completion_tokens",
	"vllm:prefix_cache_queries_total":     "prefix_cache_queries",
	"vllm:gpu_prefix_cache_queries_total": "prefix_cache_queries",
	"vllm:prefix_cache_hits_total":        "prefix_cache_hits",
	"vllm:gpu_prefix_cache_hits_total":    "prefix_cache_hits",
	"vllm:num_requests_running":           "requests_running",
	"vllm:num_requests_waiting":           "requests_waiting",
	"vllm:kv_cache_usage_perc":            "kv_cache_used",
	"vllm:gpu_cache_usage_perc":           "kv_cache_used",
}

// parseVLLM returns the metrics of every served model, added up over engines
// and finish reasons.
func parseVLLM(r io.Reader) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), "{")
		key := vllmMetrics[name]
		if !ok || key == "" {
			continue
		}
		model, rest, ok := promLabel(rest, "model_name")
		fields := strings.Fields(rest)
		if !ok || len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		if out[model] == nil {
			out[model] = map[string]float64{}
		}
		if key == "kv_cache_used" {
			out[model][key] = max(out[model][key], v)
		} else {
			out[model][key] += v
		}
	}
	return out, sc.Err()
}

// promLabel reads labels up to the closing brace and returns the value of one
// of them and the text after the brace. Values may contain braces and commas.
func promLabel(s, want string) (value, rest string, ok bool) {
	for {
		s = strings.TrimLeft(s, ", ")
		if after, end := strings.CutPrefix(s, "}"); end {
			return value, after, ok
		}
		name, quoted, found := strings.Cut(s, "=")
		if !found {
			return "", "", false
		}
		q, err := strconv.QuotedPrefix(quoted)
		if err != nil {
			return "", "", false
		}
		if name == want {
			if value, err = strconv.Unquote(q); err != nil {
				return "", "", false
			}
			ok = true
		}
		s = quoted[len(q):]
	}
}

// servedModel is a model on a vLLM server. Counters are since it started.
func servedModel(host, model string, m map[string]float64) *Resource {
	if kv, ok := m["kv_cache_used"]; ok {
		m["kv_cache_used_pct"] = 100 * kv
		delete(m, "kv_cache_used")
	}
	if m["prefix_cache_queries"] > 0 {
		m["prefix_cache_hit_pct"] = 100 * m["prefix_cache_hits"] / m["prefix_cache_queries"]
	}
	if m["requests"] > 0 {
		m["avg_prompt_tokens"] = m["prompt_tokens"] / m["requests"]
	}
	return &Resource{Kind: KindAIModel, Provider: ProviderVLLM, Account: host, Type: "VLLMModel", ID: model, Name: model,
		findingID: "vllm/" + host + "/" + model, Metrics: m}
}
