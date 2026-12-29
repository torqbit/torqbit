package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "quotas.yaml")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadExampleQuotas(t *testing.T) {
	// The repository example must always parse and validate.
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("AZURE_OPENAI_API_KEY", "az-test")
	t.Setenv("GEMINI_API_KEY", "g-test")
	t.Setenv("TEAM_SEARCH_KEY", "k1")
	t.Setenv("TEAM_SUPPORT_KEY", "k2")
	t.Setenv("TEAM_DATA_KEY", "k3")
	cfg, err := Load("../../quotas.yaml", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Teams) == 0 || cfg.Upstreams["openai"].APIKey != "sk-test" {
		t.Fatalf("example not loaded: %+v", cfg.Teams)
	}
}

func TestEnvExpansionAndDefaults(t *testing.T) {
	t.Setenv("MY_KEY", "secret-123")
	p := writeFile(t, `
proxy:
  listen: ":9999"
  cache:
    ttl: 30s
upstreams:
  openai: {type: openai, base_url: "https://api.openai.com", api_key: "${MY_KEY}"}
teams:
  - name: a
    keys: ["${MY_KEY}-team"]
    models:
      - {model: gpt-4o, tpm: 1000, fallback_deployment: gpt-4o-mini}
`)
	cfg, err := Load(p, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Upstreams["openai"].APIKey != "secret-123" || cfg.Teams[0].Keys[0] != "secret-123-team" {
		t.Fatal("env not expanded")
	}
	if cfg.Proxy.Listen != ":9999" || cfg.Proxy.Cache.TTL != 30*time.Second {
		t.Fatalf("overrides not applied: %+v", cfg.Proxy)
	}
	if cfg.Proxy.MaxBodyBytes != 10<<20 || cfg.Audit.Kubernetes.HeadroomPercent != 25 {
		t.Fatal("defaults lost")
	}
	q, ok := cfg.Teams[0].Quota("GPT-4O")
	if !ok || q.TPM != 1000 {
		t.Fatal("quota lookup should be case-insensitive")
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("TORQBIT_CLOUD_URL", "https://cloud.example.com")
	t.Setenv("TORQBIT_CLOUD_TOKEN", "tok")
	t.Setenv("TORQBIT_PROXY_LISTEN", ":1234")
	cfg, err := Load("", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Telemetry.CloudURL != "https://cloud.example.com" || cfg.Telemetry.CloudToken != "tok" || cfg.Proxy.Listen != ":1234" {
		t.Fatalf("env overrides: %+v", cfg.Telemetry)
	}
}

func TestMissingFile(t *testing.T) {
	if _, err := Load("/nonexistent/quotas.yaml", false); err != nil {
		t.Fatalf("implicit missing file should fall back to defaults: %v", err)
	}
	if _, err := Load("/nonexistent/quotas.yaml", true); err == nil {
		t.Fatal("explicit missing file must fail")
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"unknown field": `teams: [{name: a, keyz: [x]}]`,
		"duplicate key": `teams: [{name: a, keys: [k]}, {name: b, keys: [k]}]`,
		"bad upstream":  `upstreams: {x: {type: anthropic-ish}}`,
		"self fallback": `teams: [{name: a, keys: [k], models: [{model: m, fallback_deployment: m}]}]`,
		"undefined up":  `teams: [{name: a, keys: [k], upstream: nope}]`,
		"http cloud":    `telemetry: {cloud_url: "http://cloud.example.com"}`,
		"negative tpm":  `teams: [{name: a, keys: [k], models: [{model: m, tpm: -1}]}]`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeFile(t, doc), true)
			if err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestTeamDefaultQuota(t *testing.T) {
	team := Team{Name: "a", Default: &ModelQuota{TPM: 50, FallbackDeployment: "x"}}
	q, ok := team.Quota("anything")
	if !ok || q.TPM != 50 || q.Model != "anything" || q.FallbackDeployment != "" {
		t.Fatalf("default quota: %+v", q)
	}
}

func TestDollarEscape(t *testing.T) {
	cfg := Default()
	if err := Parse([]byte(`telemetry: {cluster_name: "cost$$center"}`), cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg.Telemetry.ClusterName, "$") {
		t.Fatalf("got %q", cfg.Telemetry.ClusterName)
	}
}

func TestEmptyKeysOnlyFailGateway(t *testing.T) {
	cfg, err := Load(writeFile(t, `teams: [{name: a, keys: ["${UNSET_VAR_FOR_TEST}"]}]`), true)
	if err != nil {
		t.Fatalf("audit-only load should accept unset team keys: %v", err)
	}
	if err := cfg.ValidateGateway(); err == nil {
		t.Fatal("gateway validation must reject empty keys")
	}
}

func TestServerSettingsAndExplicitKeys(t *testing.T) {
	c := Default()
	if c.Server.DataDir != "" || c.Audit.IsSet("vm_idle_cpu_percent") {
		t.Errorf("defaults: %+v", c.Server)
	}
	if err := Parse([]byte("server: {data_dir: /data, rules_dir: /rules}\naudit: {vm_idle_cpu_percent: 5, kubernetes: {headroom_percent: 25, min_memory_mib: }}\n"), c); err != nil {
		t.Fatal(err)
	}
	if c.Server.DataDir != "/data" || c.Server.RulesDir != "/rules" {
		t.Errorf("server: %+v", c.Server)
	}
	for key, want := range map[string]bool{"vm_idle_cpu_percent": true, "kubernetes.headroom_percent": true,
		"kubernetes.min_memory_mib": false, "db_idle_cpu_percent": false} {
		if c.Audit.IsSet(key) != want {
			t.Errorf("IsSet(%s) = %v", key, !want)
		}
	}
	t.Setenv("TORQBIT_DATA_DIR", "/env")
	p := filepath.Join(t.TempDir(), "q.yaml")
	if err := os.WriteFile(p, []byte("server: {data_dir: /data}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p, true); err != nil || c.Server.DataDir != "/env" {
		t.Errorf("TORQBIT_DATA_DIR does not win: %+v %v", c, err)
	}
}

func TestServerListen(t *testing.T) {
	if l := Default().Server.Listen; l != "127.0.0.1:8081" {
		t.Errorf("default listen address %q is not local", l)
	}
	for listen, ok := range map[string]bool{"127.0.0.1:8081": true, ":8081": true, "": false, "localhost": false} {
		c := Default()
		c.Server.Listen = listen
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("listen %q: %v", listen, err)
		}
	}
}

func TestSourceValidation(t *testing.T) {
	t.Setenv("LITELLM_API_KEY", "from-env")
	t.Setenv("GITHUB_TOKEN", "gh-env")
	load := func(yaml string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "q.yaml")
		if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p, true)
	}
	c, err := load("audit: {litellm: {url: 'http://litellm:4000'}, vllm: {endpoints: ['http://a:8000/base']}, github: {repositories: [acme/shop.js]}, trivy: {reports: /r}}")
	if err != nil {
		t.Fatal(err)
	}
	if c.Audit.LiteLLM.APIKey != "from-env" || c.Audit.GitHub.Token != "gh-env" {
		t.Error("secrets were not read from the environment")
	}
	for _, bad := range []string{"litellm: {url: litellm:4000}", "litellm: {url: 'http://u:hunter2@h'}", "vllm: {endpoints: ['']}", "github: {url: 'ftp://x'}",
		"github: {repositories: [shop]}", "github: {repositories: [a/b/c]}", "github: {repositories: [a/..]}", "github: {repositories: ['a/b?x']}", "trivvy: {}"} {
		if _, err := load("audit: {" + bad + "}"); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
