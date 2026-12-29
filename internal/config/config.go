// Package config loads Torqbit configuration from a YAML file (quotas.yaml)
// with ${ENV_VAR} expansion and TORQBIT_* environment overrides.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/torqbit/torqbit/internal/pricing"
)

// Upstream types understood by the gateway.
const (
	UpstreamOpenAI = "openai"
	UpstreamAzure  = "azure"
	UpstreamGemini = "gemini"
)

// Config is the root configuration document.
type Config struct {
	Proxy        ProxyConfig                   `yaml:"proxy"`
	Upstreams    map[string]Upstream           `yaml:"upstreams"`
	Teams        []Team                        `yaml:"teams"`
	ModelPricing map[string]pricing.ModelPrice `yaml:"model_pricing"`
	Audit        AuditConfig                   `yaml:"audit"`
	Telemetry    TelemetryConfig               `yaml:"telemetry"`
	Server       ServerConfig                  `yaml:"server"`
}

// ServerConfig configures the findings store, the API, rules and license.
type ServerConfig struct {
	// DataDir holds the findings database. Empty = findings are not stored.
	DataDir string `yaml:"data_dir"`
	// RulesDir holds YAML files that adjust the built-in audit rules.
	RulesDir string `yaml:"rules_dir"`
	// LicenseFile holds an enterprise license. Open-source features never
	// need one.
	LicenseFile string `yaml:"license_file"`
	// Listen is the address of the API. serve opens it only when DataDir
	// is set.
	Listen string `yaml:"listen"`
	// AdminPasswordFile holds the admin password, e.g. a mounted Secret.
	AdminPasswordFile string `yaml:"admin_password_file"`
}

// ProxyConfig configures the AI token gateway listener.
type ProxyConfig struct {
	Listen          string        `yaml:"listen"`
	DefaultUpstream string        `yaml:"default_upstream"`
	MaxBodyBytes    int64         `yaml:"max_body_bytes"`
	UpstreamTimeout time.Duration `yaml:"upstream_timeout"`
	Cache           CacheConfig   `yaml:"cache"`
	// StateFile persists month-to-date spend so budgets survive restarts.
	StateFile string `yaml:"state_file"`
}

// CacheConfig configures the exact-match prompt cache.
type CacheConfig struct {
	Enabled bool          `yaml:"enabled"`
	TTL     time.Duration `yaml:"ttl"`
	// MaxEntries bounds memory; least-recently-used entries are evicted.
	MaxEntries int `yaml:"max_entries"`
	// MaxEntryBytes skips caching responses larger than this.
	MaxEntryBytes int `yaml:"max_entry_bytes"`
	// DeterministicOnly caches only requests with temperature == 0.
	DeterministicOnly bool `yaml:"deterministic_only"`
	// SharedAcrossTeams lets teams share cache entries. Off by default so a
	// response is never served to a team other than the one that paid for it.
	SharedAcrossTeams bool `yaml:"shared_across_teams"`
}

// Upstream is an LLM provider endpoint.
type Upstream struct {
	Type    string `yaml:"type"`     // openai | azure | gemini
	BaseURL string `yaml:"base_url"` // e.g. https://my-res.openai.azure.com
	// APIKey is usually given as ${ENV_VAR}; it is never logged.
	APIKey     string `yaml:"api_key"`
	APIVersion string `yaml:"api_version"` // Azure only
	// InjectStreamUsage adds stream_options.include_usage to streaming
	// requests so token counts are exact rather than estimated.
	InjectStreamUsage *bool `yaml:"inject_stream_usage"`
}

// StreamUsageEnabled reports whether stream usage injection is on (default true).
func (u Upstream) StreamUsageEnabled() bool {
	return u.InjectStreamUsage == nil || *u.InjectStreamUsage
}

// Team is a consumer of the gateway identified by one or more API keys.
type Team struct {
	Name     string       `yaml:"name"`
	Keys     []string     `yaml:"keys"`
	Upstream string       `yaml:"upstream"`
	Models   []ModelQuota `yaml:"models"`
	// Default applies to models the team calls that have no explicit entry.
	Default *ModelQuota `yaml:"default"`
}

// ModelQuota holds the limits for one (team, model) pair. Zero means unlimited.
type ModelQuota struct {
	Model              string  `yaml:"model"` // model name or Azure deployment name
	TPM                int64   `yaml:"tpm"`
	TPH                int64   `yaml:"tph"`
	MonthlyBudgetUSD   float64 `yaml:"monthly_budget_usd"`
	FallbackDeployment string  `yaml:"fallback_deployment"`
	// Upstream overrides the team upstream for this model.
	Upstream string `yaml:"upstream"`
	// PricingModel names the price entry for an Azure deployment whose name
	// differs from the model (e.g. deployment "prod-chat" -> "gpt-4o").
	PricingModel string `yaml:"pricing_model"`
}

// AuditConfig configures resource scanners.
type AuditConfig struct {
	Interval  time.Duration `yaml:"interval"`
	Providers []string      `yaml:"providers"`
	// MinMonthlySavingsUSD hides findings below this value.
	MinMonthlySavingsUSD float64          `yaml:"min_monthly_savings_usd"`
	Pricing              ComputePricing   `yaml:"pricing"`
	Kubernetes           K8sAuditConfig   `yaml:"kubernetes"`
	AWS                  AWSAuditConfig   `yaml:"aws"`
	GCP                  GCPAuditConfig   `yaml:"gcp"`
	DigitalOcean         DOAuditConfig    `yaml:"digitalocean"`
	Azure                AzureAuditConfig `yaml:"azure"`
	// These sources are read only when configured here.
	LiteLLM LiteLLMAuditConfig `yaml:"litellm"`
	VLLM    VLLMAuditConfig    `yaml:"vllm"`
	GitHub  GitHubAuditConfig  `yaml:"github"`
	Trivy   TrivyAuditConfig   `yaml:"trivy"`
	// LookbackDays is the utilization window for cloud VMs and databases.
	LookbackDays int `yaml:"lookback_days"`
	// VMIdleCPUPercent flags VMs whose average CPU is below this value.
	VMIdleCPUPercent float64 `yaml:"vm_idle_cpu_percent"`
	// DBIdleCPUPercent flags databases whose average CPU is below this value.
	DBIdleCPUPercent float64 `yaml:"db_idle_cpu_percent"`

	set map[string]bool
}

// IsSet reports whether the configuration file sets an audit key, given as a
// dotted path such as "kubernetes.headroom_percent". Explicit values take
// precedence over rule files; defaults do not.
func (a AuditConfig) IsSet(key string) bool { return a.set[key] }

// ComputePricing is the blended on-demand price used for Kubernetes math.
type ComputePricing struct {
	VCPUHourUSD   float64 `yaml:"vcpu_hour_usd"`
	GiBRAMHourUSD float64 `yaml:"gib_ram_hour_usd"`
}

// K8sAuditConfig configures the Kubernetes scanner.
type K8sAuditConfig struct {
	Kubeconfig        string   `yaml:"kubeconfig"`
	Namespaces        []string `yaml:"namespaces"`
	ExcludeNamespaces []string `yaml:"exclude_namespaces"`
	// HeadroomPercent is added on top of observed peak usage.
	HeadroomPercent float64 `yaml:"headroom_percent"`
	// Samples taken per scan, SampleInterval apart; the peak is used.
	Samples        int           `yaml:"samples"`
	SampleInterval time.Duration `yaml:"sample_interval"`
	// MinCPUMillicores and MinMemoryMiB floor recommendations.
	MinCPUMillicores int64 `yaml:"min_cpu_millicores"`
	MinMemoryMiB     int64 `yaml:"min_memory_mib"`
}

// AWSAuditConfig configures the AWS scanner.
type AWSAuditConfig struct {
	Regions []string `yaml:"regions"`
	Profile string   `yaml:"profile"`
}

// GCPAuditConfig configures the GCP scanner.
type GCPAuditConfig struct {
	Projects []string `yaml:"projects"`
}

// AzureAuditConfig configures the Azure scanner. Credentials come from the
// standard Azure environment (service principal variables, workload
// identity, managed identity or `az login`), never from this file.
type AzureAuditConfig struct {
	// Subscriptions to scan. Empty = $AZURE_SUBSCRIPTION_ID, else every
	// enabled subscription the credential can read.
	Subscriptions []string `yaml:"subscriptions"`
}

// DOAuditConfig configures the DigitalOcean scanner.
type DOAuditConfig struct {
	// Token is usually ${DIGITALOCEAN_TOKEN}.
	Token string `yaml:"token"`
}

// LiteLLMAuditConfig configures reading a LiteLLM proxy.
type LiteLLMAuditConfig struct {
	URL string `yaml:"url"`
	// APIKey is usually ${LITELLM_API_KEY}, a key of a proxy_admin_viewer.
	APIKey string `yaml:"api_key"`
}

// VLLMAuditConfig configures reading vLLM servers.
type VLLMAuditConfig struct {
	// Endpoints are base URLs; /metrics is added.
	Endpoints []string `yaml:"endpoints"`
}

// GitHubAuditConfig configures reading GitHub Actions.
type GitHubAuditConfig struct {
	Repositories []string `yaml:"repositories"` // owner/name
	// Token is usually ${GITHUB_TOKEN}, with read access to Actions.
	Token string `yaml:"token"`
	// URL is the API of GitHub Enterprise Server. Empty = github.com.
	URL string `yaml:"url"`
}

// TrivyAuditConfig configures reading Trivy reports.
type TrivyAuditConfig struct {
	// Reports is a JSON report or a directory of them.
	Reports string `yaml:"reports"`
}

// TelemetryConfig configures metrics and the optional cloud shipper.
type TelemetryConfig struct {
	MetricsListen string        `yaml:"metrics_listen"`
	CloudURL      string        `yaml:"cloud_url"`
	CloudToken    string        `yaml:"cloud_token"`
	ShipInterval  time.Duration `yaml:"ship_interval"`
	ClusterName   string        `yaml:"cluster_name"`
	// AnonymizeTeams hashes team names before shipping (default true).
	AnonymizeTeams *bool `yaml:"anonymize_teams"`
}

// ShouldAnonymize reports whether team names are hashed before shipping.
func (t TelemetryConfig) ShouldAnonymize() bool {
	return t.AnonymizeTeams == nil || *t.AnonymizeTeams
}

// Default returns a configuration with safe defaults and no teams.
func Default() *Config {
	return &Config{
		Proxy: ProxyConfig{
			Listen:          ":8080",
			DefaultUpstream: "openai",
			MaxBodyBytes:    10 << 20,
			UpstreamTimeout: 5 * time.Minute,
			Cache: CacheConfig{
				Enabled:       true,
				TTL:           10 * time.Minute,
				MaxEntries:    10000,
				MaxEntryBytes: 1 << 20,
			},
		},
		Upstreams: map[string]Upstream{
			"openai": {Type: UpstreamOpenAI, BaseURL: "https://api.openai.com", APIKey: os.Getenv("OPENAI_API_KEY")},
		},
		Audit: AuditConfig{
			Interval:             6 * time.Hour,
			MinMonthlySavingsUSD: 1,
			LookbackDays:         7,
			VMIdleCPUPercent:     5,
			DBIdleCPUPercent:     10,
			Pricing: ComputePricing{
				// Blended on-demand rates derived from general-purpose
				// instances (m6i / n2 / s- droplets); override per cloud.
				VCPUHourUSD:   0.031611,
				GiBRAMHourUSD: 0.004237,
			},
			Kubernetes: K8sAuditConfig{
				ExcludeNamespaces: []string{"kube-system", "kube-public", "kube-node-lease"},
				HeadroomPercent:   25,
				Samples:           1,
				SampleInterval:    15 * time.Second,
				MinCPUMillicores:  10,
				MinMemoryMiB:      32,
			},
		},
		Telemetry: TelemetryConfig{
			MetricsListen: ":9090",
			ShipInterval:  time.Minute,
		},
		Server: ServerConfig{Listen: "127.0.0.1:8081"},
	}
}

// Load reads path (if non-empty) over the defaults and applies env overrides.
// A missing file is an error only when the path was given explicitly.
func Load(path string, explicit bool) (*Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := Parse(raw, cfg); err != nil {
				return nil, fmt.Errorf("config %s: %w", path, err)
			}
		case errors.Is(err, os.ErrNotExist) && !explicit:
			// fall through to defaults
		default:
			return nil, fmt.Errorf("read config: %w", err)
		}
	}
	cfg.applyEnv()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Parse decodes YAML into cfg after expanding ${VAR} references. Unknown
// fields are rejected so typos do not silently disable a limit.
func Parse(raw []byte, cfg *Config) error {
	expanded := os.Expand(string(raw), func(key string) string {
		if key == "$" { // "$$" escapes a literal dollar sign
			return "$"
		}
		return os.Getenv(key)
	})
	dec := yaml.NewDecoder(bytes.NewReader([]byte(expanded)))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var doc struct {
		Audit map[string]any `yaml:"audit"`
	}
	if err := yaml.Unmarshal([]byte(expanded), &doc); err != nil {
		return err
	}
	cfg.Audit.set = map[string]bool{}
	markSet(cfg.Audit.set, "", doc.Audit)
	return nil
}

func markSet(set map[string]bool, prefix string, m map[string]any) {
	for k, v := range m {
		switch v := v.(type) {
		case nil: // "key:" without a value keeps the default
		case map[string]any:
			markSet(set, prefix+k+".", v)
		default:
			set[prefix+k] = true
		}
	}
}

func (c *Config) applyEnv() {
	if v := os.Getenv("TORQBIT_PROXY_LISTEN"); v != "" {
		c.Proxy.Listen = v
	}
	if v := os.Getenv("TORQBIT_METRICS_LISTEN"); v != "" {
		c.Telemetry.MetricsListen = v
	}
	if v := os.Getenv("TORQBIT_CLOUD_URL"); v != "" {
		c.Telemetry.CloudURL = v
	}
	if v := os.Getenv("TORQBIT_CLOUD_TOKEN"); v != "" {
		c.Telemetry.CloudToken = v
	}
	if v := os.Getenv("TORQBIT_CLUSTER_NAME"); v != "" {
		c.Telemetry.ClusterName = v
	}
	if v := os.Getenv("TORQBIT_DATA_DIR"); v != "" {
		c.Server.DataDir = v
	}
	if v := os.Getenv("TORQBIT_LICENSE_FILE"); v != "" {
		c.Server.LicenseFile = v
	}
	if v := os.Getenv("TORQBIT_ADMIN_PASSWORD_FILE"); v != "" {
		c.Server.AdminPasswordFile = v
	}
	if c.Audit.DigitalOcean.Token == "" {
		c.Audit.DigitalOcean.Token = firstEnv("DIGITALOCEAN_TOKEN", "DIGITALOCEAN_ACCESS_TOKEN")
	}
	if c.Audit.LiteLLM.APIKey == "" {
		c.Audit.LiteLLM.APIKey = os.Getenv("LITELLM_API_KEY")
	}
	if c.Audit.GitHub.Token == "" {
		c.Audit.GitHub.Token = firstEnv("GITHUB_TOKEN", "GH_TOKEN")
	}
}

// repository is owner/name; both end up in URLs and commands.
var repository = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

func (a AuditConfig) validateSources() (errs []error) {
	urls := map[string][]string{"audit.litellm.url": {a.LiteLLM.URL}, "audit.github.url": {a.GitHub.URL}, "audit.vllm.endpoints": a.VLLM.Endpoints}
	for _, key := range []string{"audit.litellm.url", "audit.github.url", "audit.vllm.endpoints"} {
		for _, v := range urls[key] {
			if v == "" && key != "audit.vllm.endpoints" {
				continue
			}
			// The value may hold a password, so it is not repeated.
			if u, err := url.Parse(v); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.User != nil {
				errs = append(errs, fmt.Errorf("%s must be a URL such as http://host:4000, without a user name or query", key))
			}
		}
	}
	for _, r := range a.GitHub.Repositories {
		if !repository.MatchString(r) || strings.HasSuffix(r, "/.") || strings.HasSuffix(r, "/..") {
			errs = append(errs, fmt.Errorf("audit.github.repositories: %q must look like owner/name", r))
		}
	}
	return errs
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// Validate checks cross references and value ranges.
func (c *Config) Validate() error {
	var errs []error
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		errs = append(errs, fmt.Errorf("server.listen %q must be an address such as 127.0.0.1:8081", c.Server.Listen))
	}
	for name, u := range c.Upstreams {
		switch u.Type {
		case UpstreamOpenAI, UpstreamAzure, UpstreamGemini:
		default:
			errs = append(errs, fmt.Errorf("upstream %q: unknown type %q (want openai, azure or gemini)", name, u.Type))
		}
		if u.Type == UpstreamAzure && u.BaseURL == "" {
			errs = append(errs, fmt.Errorf("upstream %q: azure requires base_url", name))
		}
	}
	seenKeys := map[string]string{}
	seenTeams := map[string]bool{}
	for i, t := range c.Teams {
		if t.Name == "" {
			errs = append(errs, fmt.Errorf("teams[%d]: name is required", i))
			continue
		}
		if seenTeams[t.Name] {
			errs = append(errs, fmt.Errorf("team %q defined twice", t.Name))
		}
		seenTeams[t.Name] = true
		for _, k := range t.Keys {
			if strings.TrimSpace(k) == "" {
				continue // reported by ValidateGateway; audits do not need team keys
			}
			if other, dup := seenKeys[k]; dup {
				errs = append(errs, fmt.Errorf("team %q reuses a key already assigned to team %q", t.Name, other))
			}
			seenKeys[k] = t.Name
		}
		up := t.Upstream
		if up == "" {
			up = c.Proxy.DefaultUpstream
		}
		if len(c.Upstreams) > 0 {
			if _, ok := c.Upstreams[up]; !ok {
				errs = append(errs, fmt.Errorf("team %q: upstream %q is not defined", t.Name, up))
			}
		}
		models := map[string]bool{}
		for _, m := range t.Models {
			if m.Model == "" {
				errs = append(errs, fmt.Errorf("team %q: model entry without a model name", t.Name))
			}
			if models[m.Model] {
				errs = append(errs, fmt.Errorf("team %q: model %q listed twice", t.Name, m.Model))
			}
			models[m.Model] = true
			if m.TPM < 0 || m.TPH < 0 || m.MonthlyBudgetUSD < 0 {
				errs = append(errs, fmt.Errorf("team %q model %q: limits must be >= 0", t.Name, m.Model))
			}
			if m.FallbackDeployment == m.Model && m.Model != "" {
				errs = append(errs, fmt.Errorf("team %q model %q: fallback points to itself", t.Name, m.Model))
			}
			if m.Upstream != "" {
				if _, ok := c.Upstreams[m.Upstream]; !ok {
					errs = append(errs, fmt.Errorf("team %q model %q: upstream %q is not defined", t.Name, m.Model, m.Upstream))
				}
			}
		}
	}
	errs = append(errs, c.Audit.validateSources()...)
	k := c.Audit.Kubernetes
	if k.HeadroomPercent < 0 || k.HeadroomPercent > 500 {
		errs = append(errs, fmt.Errorf("audit.kubernetes.headroom_percent must be between 0 and 500"))
	}
	if c.Audit.Pricing.VCPUHourUSD < 0 || c.Audit.Pricing.GiBRAMHourUSD < 0 {
		errs = append(errs, fmt.Errorf("audit.pricing values must be >= 0"))
	}
	if c.Telemetry.CloudURL != "" && !strings.HasPrefix(c.Telemetry.CloudURL, "https://") &&
		!strings.HasPrefix(c.Telemetry.CloudURL, "http://localhost") && !strings.HasPrefix(c.Telemetry.CloudURL, "http://127.0.0.1") {
		errs = append(errs, fmt.Errorf("telemetry.cloud_url must use https"))
	}
	return errors.Join(errs...)
}

// ValidateGateway adds checks that only matter when serving traffic.
func (c *Config) ValidateGateway() error {
	var errs []error
	for _, t := range c.Teams {
		if len(t.Keys) == 0 {
			errs = append(errs, fmt.Errorf("team %q has no keys", t.Name))
		}
		for _, k := range t.Keys {
			if strings.TrimSpace(k) == "" {
				errs = append(errs, fmt.Errorf("team %q: empty key (unset environment variable?)", t.Name))
			}
		}
	}
	return errors.Join(errs...)
}

// Quota returns the quota for (team, model), falling back to the team default.
func (t *Team) Quota(model string) (ModelQuota, bool) {
	for _, m := range t.Models {
		if strings.EqualFold(m.Model, model) {
			return m, true
		}
	}
	if t.Default != nil {
		q := *t.Default
		q.Model = model
		q.FallbackDeployment = "" // a default fallback could loop; require it per model
		return q, true
	}
	return ModelQuota{Model: model}, false
}
