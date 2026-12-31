package config

import (
	"os"
	"path/filepath"
	"slices"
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
	t.Setenv("DIGITALOCEAN_TOKEN", "do-test")
	cfg, err := Load("../../quotas.yaml", true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Audit.DigitalOcean.Token != "do-test" || cfg.ModelPricing["gpt-4o"].InputPerMTok != 2.50 {
		t.Fatalf("example not loaded: %+v", cfg.Audit)
	}
}

func TestEnvExpansionAndDefaults(t *testing.T) {
	t.Setenv("MY_KEY", "secret-123")
	p := writeFile(t, `
audit:
  interval: 30m
  digitalocean: {token: "${MY_KEY}"}
`)
	cfg, err := Load(p, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Audit.DigitalOcean.Token != "secret-123" {
		t.Fatal("env not expanded")
	}
	if cfg.Audit.Interval != 30*time.Minute {
		t.Fatalf("overrides not applied: %+v", cfg.Audit)
	}
	if cfg.Audit.LookbackDays != 7 || cfg.Audit.VMIdleCPUPercent != 5 {
		t.Fatal("defaults lost")
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("TORQBIT_CLOUD_URL", "https://cloud.example.com")
	t.Setenv("TORQBIT_CLOUD_TOKEN", "tok")
	t.Setenv("TORQBIT_METRICS_LISTEN", ":1234")
	cfg, err := Load("", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Telemetry.CloudURL != "https://cloud.example.com" || cfg.Telemetry.CloudToken != "tok" || cfg.Telemetry.MetricsListen != ":1234" {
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
		"unknown field": `audit: {intervall: 1h}`,
		"http cloud":    `telemetry: {cloud_url: "http://cloud.example.com"}`,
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

func TestDollarEscape(t *testing.T) {
	cfg := Default()
	if err := Parse([]byte(`telemetry: {cluster_name: "cost$$center"}`), cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg.Telemetry.ClusterName, "$") {
		t.Fatalf("got %q", cfg.Telemetry.ClusterName)
	}
}

func TestRemovedGatewaySections(t *testing.T) {
	for _, doc := range []string{"proxy: {listen: ':8080'}", "upstreams: {}", "teams: [{name: a, keys: [k]}]"} {
		_, err := Load(writeFile(t, doc), true)
		if err == nil || !strings.Contains(err.Error(), "AI gateway has been removed") {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

func TestRetiredAuditSectionsAreIgnored(t *testing.T) {
	doc := "audit:\n  interval: 1h\n  pricing: {vcpu_hour_usd: 0.03}\n  kubernetes: {headroom_percent: 25, namespaces: [shop]}\n" +
		"  github: {repositories: [acme/shop], token: x}\n  trivy: {reports: /r}\n  aws: {regions: [eu-west-1]}\n"
	c, err := Load(writeFile(t, doc), true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"audit.pricing", "audit.kubernetes", "audit.github", "audit.trivy"}; !slices.Equal(c.Ignored, want) {
		t.Errorf("ignored = %v, want %v", c.Ignored, want)
	}
	if c.Audit.Interval != time.Hour || !slices.Equal(c.Audit.AWS.Regions, []string{"eu-west-1"}) {
		t.Errorf("other settings lost: %+v", c.Audit)
	}
	// A misspelt key next to them is still an error.
	if _, err := Load(writeFile(t, "audit: {kubernetes: {}, intervall: 1h}"), true); err == nil {
		t.Error("unknown key accepted")
	}
	if c, err := Load(writeFile(t, "audit: {interval: 1h}"), true); err != nil || c.Ignored != nil {
		t.Errorf("clean file: %v %v", c.Ignored, err)
	}
}

func TestServerSettingsAndExplicitKeys(t *testing.T) {
	c := Default()
	if c.Server.DataDir != "" || c.Audit.IsSet("vm_idle_cpu_percent") {
		t.Errorf("defaults: %+v", c.Server)
	}
	if err := Parse([]byte("server: {data_dir: /data, rules_dir: /rules}\naudit: {vm_idle_cpu_percent: 5, vllm: {endpoints: ['http://v:8000']}, litellm: {url: }}\n"), c); err != nil {
		t.Fatal(err)
	}
	if c.Server.DataDir != "/data" || c.Server.RulesDir != "/rules" {
		t.Errorf("server: %+v", c.Server)
	}
	for key, want := range map[string]bool{"vm_idle_cpu_percent": true, "vllm.endpoints": true,
		"litellm.url": false, "db_idle_cpu_percent": false} {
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
	load := func(yaml string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "q.yaml")
		if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p, true)
	}
	c, err := load("audit: {litellm: {url: 'http://litellm:4000'}, vllm: {endpoints: ['http://a:8000/base']}}")
	if err != nil {
		t.Fatal(err)
	}
	if c.Audit.LiteLLM.APIKey != "from-env" {
		t.Error("secrets were not read from the environment")
	}
	for _, bad := range []string{"litellm: {url: litellm:4000}", "litellm: {url: 'http://u:hunter2@h'}", "vllm: {endpoints: ['']}",
		"vllm: {endpoints: ['ftp://x']}", "trivvy: {}"} {
		if _, err := load("audit: {" + bad + "}"); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
