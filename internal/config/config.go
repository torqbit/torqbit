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
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/torqbit/torqbit/internal/pricing"
)

// Config is the root configuration document.
type Config struct {
	// ModelPricing overrides the built-in LLM token prices used by the AI
	// rules.
	ModelPricing map[string]pricing.ModelPrice `yaml:"model_pricing"`
	Audit        AuditConfig                   `yaml:"audit"`
	Telemetry    TelemetryConfig               `yaml:"telemetry"`
	Server       ServerConfig                  `yaml:"server"`

	// Ignored lists settings of removed features that the file still has.
	// They change nothing, so they are reported as a warning, not an error.
	Ignored []string `yaml:"-"`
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

// AuditConfig configures resource scanners.
type AuditConfig struct {
	Interval  time.Duration `yaml:"interval"`
	Providers []string      `yaml:"providers"`
	// MinMonthlySavingsUSD hides findings below this value.
	MinMonthlySavingsUSD float64          `yaml:"min_monthly_savings_usd"`
	AWS                  AWSAuditConfig   `yaml:"aws"`
	GCP                  GCPAuditConfig   `yaml:"gcp"`
	DigitalOcean         DOAuditConfig    `yaml:"digitalocean"`
	Azure                AzureAuditConfig `yaml:"azure"`
	// These sources are read only when configured here.
	LiteLLM LiteLLMAuditConfig `yaml:"litellm"`
	VLLM    VLLMAuditConfig    `yaml:"vllm"`
	// LookbackDays is the utilization window for cloud VMs and databases.
	LookbackDays int `yaml:"lookback_days"`
	// VMIdleCPUPercent flags VMs whose average CPU is below this value.
	VMIdleCPUPercent float64 `yaml:"vm_idle_cpu_percent"`
	// DBIdleCPUPercent flags databases whose average CPU is below this value.
	DBIdleCPUPercent float64 `yaml:"db_idle_cpu_percent"`

	set map[string]bool
}

// IsSet reports whether the configuration file sets an audit key, given as a
// dotted path such as "vm_idle_cpu_percent". Explicit values take
// precedence over rule files; defaults do not.
func (a AuditConfig) IsSet(key string) bool { return a.set[key] }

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

// TelemetryConfig configures metrics and the optional cloud shipper.
type TelemetryConfig struct {
	MetricsListen string        `yaml:"metrics_listen"`
	CloudURL      string        `yaml:"cloud_url"`
	CloudToken    string        `yaml:"cloud_token"`
	ShipInterval  time.Duration `yaml:"ship_interval"`
	ClusterName   string        `yaml:"cluster_name"`
}

// Default returns a configuration with safe defaults.
func Default() *Config {
	return &Config{
		Audit: AuditConfig{
			Interval:             6 * time.Hour,
			MinMonthlySavingsUSD: 1,
			LookbackDays:         7,
			VMIdleCPUPercent:     5,
			DBIdleCPUPercent:     10,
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
	if err := rejectRemoved(raw); err != nil {
		return err
	}
	expanded := os.Expand(string(raw), func(key string) string {
		if key == "$" { // "$$" escapes a literal dollar sign
			return "$"
		}
		return os.Getenv(key)
	})
	expanded, cfg.Ignored = dropRetired(expanded)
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

// removedKeys are top-level sections of the AI gateway, which was removed.
// They are reported on their own, because ignoring them would leave people
// believing that their budgets and rate limits still apply.
var removedKeys = []string{"proxy", "upstreams", "teams"}

func rejectRemoved(raw []byte) error {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil // reported by the strict decoder
	}
	var found []string
	for _, k := range removedKeys {
		if _, ok := doc[k]; ok {
			found = append(found, k+":")
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("the AI gateway has been removed from Torqbit; delete these sections, which no longer do anything: %s",
		strings.Join(found, ", "))
}

// retiredAuditKeys are audit sections of the Kubernetes, GitHub Actions and
// Trivy scanners, which were removed. Older quotas.yaml files have them, and
// dropping them changes no result, so they are skipped with a warning.
var retiredAuditKeys = []string{"kubernetes", "pricing", "github", "trivy"}

// dropRetired removes retired sections from the document and names them.
func dropRetired(doc string) (string, []string) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &root); err != nil || len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return doc, nil // reported by the strict decoder
	}
	var audit *yaml.Node
	top := root.Content[0].Content
	for i := 0; i+1 < len(top); i += 2 {
		if top[i].Value == "audit" && top[i+1].Kind == yaml.MappingNode {
			audit = top[i+1]
		}
	}
	if audit == nil {
		return doc, nil
	}
	var dropped []string
	kept := audit.Content[:0:0]
	for i := 0; i+1 < len(audit.Content); i += 2 {
		if k := audit.Content[i].Value; slices.Contains(retiredAuditKeys, k) {
			dropped = append(dropped, "audit."+k)
			continue
		}
		kept = append(kept, audit.Content[i], audit.Content[i+1])
	}
	if len(dropped) == 0 {
		return doc, nil
	}
	audit.Content = kept
	out, err := yaml.Marshal(&root)
	if err != nil {
		return doc, nil
	}
	return string(out), dropped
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
}

func (a AuditConfig) validateSources() (errs []error) {
	urls := map[string][]string{"audit.litellm.url": {a.LiteLLM.URL}, "audit.vllm.endpoints": a.VLLM.Endpoints}
	for _, key := range []string{"audit.litellm.url", "audit.vllm.endpoints"} {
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
	errs = append(errs, c.Audit.validateSources()...)
	if c.Telemetry.CloudURL != "" && !strings.HasPrefix(c.Telemetry.CloudURL, "https://") &&
		!strings.HasPrefix(c.Telemetry.CloudURL, "http://localhost") && !strings.HasPrefix(c.Telemetry.CloudURL, "http://127.0.0.1") {
		errs = append(errs, fmt.Errorf("telemetry.cloud_url must use https"))
	}
	return errors.Join(errs...)
}
