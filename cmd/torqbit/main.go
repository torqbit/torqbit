// Command torqbit is a privacy-first FinOps and AI cost control agent.
//
//	torqbit audit   one-shot read-only infrastructure waste audit
//	torqbit proxy   AI token gateway with quotas, fallback and caching
//	torqbit serve   gateway + periodic audits + Prometheus metrics
//	torqbit license show the enterprise license
//	torqbit version print version information
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/torqbit/torqbit/internal/api"
	"github.com/torqbit/torqbit/internal/audit"
	"github.com/torqbit/torqbit/internal/auth"
	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/ext"
	"github.com/torqbit/torqbit/internal/gateway"
	"github.com/torqbit/torqbit/internal/license"
	"github.com/torqbit/torqbit/internal/pricing"
	"github.com/torqbit/torqbit/internal/rules"
	"github.com/torqbit/torqbit/internal/store"
	"github.com/torqbit/torqbit/internal/telemetry"
	builtinrules "github.com/torqbit/torqbit/rules"
	"github.com/torqbit/torqbit/web"
)

// Set via -ldflags "-X main.version=... -X main.commit=... -X main.date=...".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// exitSavingsAboveThreshold is returned by `audit --fail-above`.
const exitSavingsAboveThreshold = 3

const usage = `Torqbit - privacy-first FinOps & AI cost control. Nothing leaves your network.

Usage:
  torqbit <command> [flags]

Commands:
  audit     Find idle and over-provisioned resources (read-only)
  proxy     Run the AI token gateway (OpenAI / Azure OpenAI / Gemini compatible)
  serve     Run the gateway, periodic audits and /metrics together
  license   Show the enterprise license status
  version   Print version information

Run 'torqbit <command> -h' for command flags.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch args[0] {
	case "audit":
		return cmdAudit(ctx, args[1:], stdout, stderr)
	case "proxy":
		err = cmdProxy(ctx, args[1:], stderr)
	case "serve":
		err = cmdServe(ctx, args[1:], stderr)
	case "license":
		return cmdLicense(args[1:], stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "torqbit %s (commit %s, built %s)\n", version, commit, date)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

// common flags shared by all commands.
type common struct {
	configPath string
	logLevel   string
	logFormat  string
}

func (c *common) register(fs *flag.FlagSet, defLevel string) {
	fs.StringVar(&c.configPath, "config", "", "path to quotas.yaml (default $TORQBIT_CONFIG or ./quotas.yaml)")
	fs.StringVar(&c.logLevel, "log-level", envOr("TORQBIT_LOG_LEVEL", defLevel), "log level: debug, info, warn, error")
	fs.StringVar(&c.logFormat, "log-format", envOr("TORQBIT_LOG_FORMAT", "text"), "log format: text or json")
}

func (c *common) load() (*config.Config, *slog.Logger, error) {
	log, err := newLogger(c.logLevel, c.logFormat, os.Stderr)
	if err != nil {
		return nil, nil, err
	}
	path, explicit := c.configPath, c.configPath != ""
	if path == "" {
		if v := os.Getenv("TORQBIT_CONFIG"); v != "" {
			path, explicit = v, true
		} else {
			path = "quotas.yaml"
		}
	}
	cfg, err := config.Load(path, explicit)
	if err != nil {
		return nil, nil, err
	}
	slog.SetDefault(log)
	return cfg, log, nil
}

func newLogger(level, format string, w io.Writer) (*slog.Logger, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("invalid --log-level %q", level)
	}
	opts := &slog.HandlerOptions{Level: l}
	switch format {
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case "text", "":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	default:
		return nil, fmt.Errorf("invalid --log-format %q", format)
	}
}

// ---------------------------------------------------------------------------
// audit
// ---------------------------------------------------------------------------

func cmdAudit(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c common
	c.register(fs, "warn")
	demo := fs.Bool("demo", false, "use a realistic built-in dataset instead of live APIs")
	providers := fs.String("providers", "", "comma-separated providers: k8s,aws,gcp,azure,do,litellm,vllm,github,trivy (default: auto-detect credentials)")
	output := fs.String("output", "table", "output format: table, json or markdown")
	patches := fs.Bool("generate-patches", false, "include unified YAML diffs for Kubernetes and CLI commands for clouds")
	patchDir := fs.String("patch-dir", "", "also write patches and remediation.sh into this directory")
	namespaces := fs.String("namespaces", "", "comma-separated Kubernetes namespaces to audit (default all)")
	kubeconfig := fs.String("kubeconfig", "", "path to kubeconfig (default in-cluster, then $KUBECONFIG / ~/.kube/config)")
	minSavings := fs.Float64("min-savings", -1, "hide findings saving less than this many USD/month (default from config)")
	timeout := fs.Duration("timeout", 5*time.Minute, "per-provider scan timeout")
	dataDir := fs.String("data-dir", "", "also store findings in this directory (default $TORQBIT_DATA_DIR or server.data_dir; empty = do not store)")
	failAbove := fs.Float64("fail-above", 0, "exit with code 3 if total monthly savings exceed this USD amount (for CI)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: torqbit audit [flags]\n\nRead-only scan for idle and over-provisioned resources.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cfg, log, err := c.load()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if *kubeconfig != "" {
		cfg.Audit.Kubernetes.Kubeconfig = *kubeconfig
	}
	if *namespaces != "" {
		cfg.Audit.Kubernetes.Namespaces = splitList(*namespaces)
	}
	if *minSavings >= 0 {
		cfg.Audit.MinMonthlySavingsUSD = *minSavings
	}
	if *dataDir != "" {
		cfg.Server.DataDir = *dataDir
	}
	engine, err := newEngine(cfg, *demo, log)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	// Open the store first, so a bad directory fails before a long scan.
	db, err := openStore(ctx, cfg, *demo, engine)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if db != nil {
		defer db.Close()
	}

	var scanners []audit.Scanner
	explicit := false
	if *demo {
		scanners = demoScanners(engine)
	} else {
		list := splitList(*providers)
		if len(list) == 0 {
			list = cfg.Audit.Providers
		}
		explicit = len(list) > 0
		scanners, err = buildScanners(cfg, list, nil, engine, log)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
	}
	sum := audit.Run(ctx, scanners, audit.RunOptions{
		Explicit: explicit, MinMonthlySavingsUSD: cfg.Audit.MinMonthlySavingsUSD, PerProviderTimeout: *timeout, Logger: log,
	})
	sum.Demo = *demo

	if err := audit.Render(stdout, sum, *output, *patches); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if *patchDir != "" {
		files, err := audit.WritePatches(*patchDir, sum)
		if err != nil {
			fmt.Fprintln(stderr, "error writing patches:", err)
			return 1
		}
		fmt.Fprintf(stderr, "wrote %d patch file(s) to %s\n", len(files), *patchDir)
	}
	if db != nil {
		if err := db.Record(ctx, sum); err != nil {
			fmt.Fprintln(stderr, "error storing findings:", err)
			return 1
		}
	}
	if *failAbove > 0 && sum.TotalMonthlySavingsUSD > *failAbove {
		fmt.Fprintf(stderr, "potential savings $%.2f/month exceed --fail-above $%.2f\n", sum.TotalMonthlySavingsUSD, *failAbove)
		return exitSavingsAboveThreshold
	}
	return 0
}

// newEngine loads the rules and applies the thresholds from quotas.yaml. The
// demo dataset ignores those thresholds, so its output does not depend on
// them; a rules directory applies to both.
func newEngine(cfg *config.Config, demo bool, log *slog.Logger) (*audit.Engine, error) {
	var user iofs.FS
	if d := cfg.Server.RulesDir; d != "" {
		user = os.DirFS(d)
	}
	set, err := rules.Load(builtinrules.FS, user)
	if err != nil {
		return nil, err
	}
	opts := audit.EngineOptions{Rules: set, ModelPrices: pricing.NewTable(cfg.ModelPricing), Logger: log,
		K8sPricing: audit.K8sPricing{VCPUHourUSD: cfg.Audit.Pricing.VCPUHourUSD, GiBHourUSD: cfg.Audit.Pricing.GiBRAMHourUSD}}
	if demo {
		opts.ModelPrices = nil
	} else {
		opts.LookbackDays = max(cfg.Audit.LookbackDays, 1)
		if err := audit.ApplyConfig(set, cfg.Audit, log); err != nil {
			return nil, err
		}
	}
	return audit.NewEngine(opts)
}

// openStore opens the findings database, or returns nil when no data
// directory is configured.
func openStore(ctx context.Context, cfg *config.Config, demo bool, engine *audit.Engine) (*store.Store, error) {
	if cfg.Server.DataDir == "" {
		return nil, nil
	}
	db, err := store.Open(ctx, cfg.Server.DataDir, demo)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(db.SyncRules(ctx, engine.Rules()), db.ApplyRuleSwitches(ctx, engine.Rules())); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func demoScanners(engine *audit.Engine) []audit.Scanner {
	var out []audit.Scanner
	for _, c := range audit.DemoCollectors() {
		out = append(out, audit.NewScanner(c, engine))
	}
	return out
}

// buildScanners maps provider names to scanners. An empty list means every
// provider, each gated by credential auto-detection.
func buildScanners(cfg *config.Config, names []string, ai audit.AIUsageSource, engine *audit.Engine, log *slog.Logger) ([]audit.Scanner, error) {
	all := len(names) == 0
	if all {
		names = []string{"k8s", "aws", "gcp", "azure", "do"}
		// Reports list these only once they are configured.
		for n, on := range map[string]bool{"litellm": cfg.Audit.LiteLLM.URL != "", "vllm": len(cfg.Audit.VLLM.Endpoints) > 0,
			"github": len(cfg.Audit.GitHub.Repositories) > 0, "trivy": cfg.Audit.Trivy.Reports != ""} {
			if on {
				names = append(names, n)
			}
		}
		slices.Sort(names[5:])
		if ai != nil {
			names = append(names, "ai")
		}
	}
	var out []audit.Scanner
	add := func(c audit.Collector) { out = append(out, audit.NewScanner(c, engine)) }
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		switch n {
		case "kubernetes", "kube":
			n = "k8s"
		case "digitalocean":
			n = "do"
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		switch n {
		case "k8s":
			add(audit.NewK8sScanner(cfg.Audit.Kubernetes, log))
		case "aws":
			add(audit.NewAWSScanner(cfg.Audit, log))
		case "gcp":
			add(audit.NewGCPScanner(cfg.Audit, log))
		case "azure":
			add(audit.NewAzureScanner(cfg.Audit, log))
		case "do":
			add(audit.NewDOScanner(cfg.Audit, log))
		case "litellm":
			add(audit.NewLiteLLMCollector(cfg.Audit, log))
		case "vllm":
			add(audit.NewVLLMCollector(cfg.Audit))
		case "github":
			add(audit.NewGitHubCollector(cfg.Audit, log))
		case "trivy":
			add(audit.NewTrivyCollector(cfg.Audit))
		case "ai":
			add(audit.NewAICollector(ai))
		default:
			return nil, fmt.Errorf("unknown provider %q (want k8s, aws, gcp, azure, do, litellm, vllm, github, trivy)", n)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// proxy & serve
// ---------------------------------------------------------------------------

type agent struct {
	cfg     *config.Config
	log     *slog.Logger
	gw      *gateway.Gateway
	limiter *gateway.SlidingWindowLimiter
	metrics *telemetry.Metrics
	shipper *telemetry.Shipper
	demo    bool
	engine  *audit.Engine
	license *license.Manager // nil for proxy
	api     http.Handler     // nil without a data directory
	store   *store.Store     // nil without a data directory
}

func setup(c common) (*agent, error) {
	cfg, log, err := c.load()
	if err != nil {
		return nil, err
	}
	if err := cfg.ValidateGateway(); err != nil {
		return nil, err
	}
	rt := &agent{cfg: cfg, log: log, limiter: gateway.NewSlidingWindowLimiter(), metrics: telemetry.NewMetrics(version)}
	if p := cfg.Proxy.StateFile; p != "" {
		if f, err := os.Open(p); err == nil {
			if err := rt.limiter.LoadState(f); err != nil {
				log.Warn("ignoring unreadable limiter state", "path", p, "err", err)
			}
			f.Close()
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("open state file: %w", err)
		}
	}
	rt.shipper = telemetry.NewShipper(telemetry.ShipperConfig{
		URL: cfg.Telemetry.CloudURL, Token: cfg.Telemetry.CloudToken, Cluster: cfg.Telemetry.ClusterName,
		Version: version, Interval: cfg.Telemetry.ShipInterval, Anonymize: cfg.Telemetry.ShouldAnonymize(), Logger: log,
	})
	recorders := gateway.MultiRecorder{rt.metrics}
	if rt.shipper != nil {
		recorders = append(recorders, rt.shipper)
	}
	var cache *gateway.Cache
	if cc := cfg.Proxy.Cache; cc.Enabled {
		cache = gateway.NewCache(cc.TTL, cc.MaxEntries, cc.MaxEntryBytes)
	}
	rt.gw, err = gateway.New(gateway.Options{
		Config: cfg, Limiter: rt.limiter, Cache: cache, Prices: pricing.NewTable(cfg.ModelPricing), Recorder: recorders, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	rt.metrics.Registry().MustRegister(telemetry.NewUsageCollector(rt.limiter.Snapshot))
	for name, u := range cfg.Upstreams {
		if u.APIKey == "" {
			log.Warn("upstream has no api_key; requests to it will fail", "upstream", name)
		}
	}
	return rt, nil
}

func cmdProxy(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c common
	c.register(fs, "info")
	listen := fs.String("listen", "", "gateway listen address (default from config, :8080)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, err := setup(c)
	if err != nil {
		return err
	}
	if *listen != "" {
		rt.cfg.Proxy.Listen = *listen
	}
	return rt.serve(ctx, false)
}

func cmdServe(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c common
	c.register(fs, "info")
	listen := fs.String("listen", "", "gateway listen address (default from config, :8080)")
	metricsListen := fs.String("metrics-listen", "", "metrics listen address (default from config, :9090)")
	interval := fs.Duration("audit-interval", 0, "time between audits (default from config, 6h)")
	providers := fs.String("providers", "", "comma-separated providers to audit (default auto-detect)")
	demo := fs.Bool("demo", false, "audit the built-in demo dataset (for trying dashboards)")
	dataDir := fs.String("data-dir", "", "store findings in this directory (default $TORQBIT_DATA_DIR or server.data_dir; empty = do not store)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, err := setup(c)
	if err != nil {
		return err
	}
	if *listen != "" {
		rt.cfg.Proxy.Listen = *listen
	}
	if *metricsListen != "" {
		rt.cfg.Telemetry.MetricsListen = *metricsListen
	}
	if *interval > 0 {
		rt.cfg.Audit.Interval = *interval
	}
	if *providers != "" {
		rt.cfg.Audit.Providers = splitList(*providers)
	}
	rt.demo = *demo
	if *dataDir != "" {
		rt.cfg.Server.DataDir = *dataDir
	}
	if rt.engine, err = newEngine(rt.cfg, rt.demo, rt.log); err != nil {
		return err
	}
	if rt.store, err = openStore(ctx, rt.cfg, rt.demo, rt.engine); err != nil {
		return err
	}
	if rt.store != nil {
		defer rt.store.Close()
		signIn, err := auth.New(ctx, rt.store, auth.Options{Password: os.Getenv("TORQBIT_ADMIN_PASSWORD"), PasswordFile: rt.cfg.Server.AdminPasswordFile,
			DataDir: rt.cfg.Server.DataDir, Logger: rt.log})
		if err != nil {
			return err
		}
		rt.api = api.NewHandler(api.Options{Store: rt.store, Auth: signIn, Rules: rt.engine.Rules(), LookbackDays: rt.engine.LookbackDays(),
			Extensions: ext.Defaults(), Version: version, Commit: commit, Demo: rt.demo, UI: web.Files(), Logger: rt.log})
	}
	if rt.store != nil {
		rt.metrics.CountFindingsFrom(func(ctx context.Context) ([]telemetry.OpenFindings, error) {
			counts, err := rt.store.OpenCounts(ctx)
			var out []telemetry.OpenFindings
			for _, c := range counts {
				out = append(out, telemetry.OpenFindings{Rule: c.Rule, Severity: c.Severity, Count: c.Count, SavingsUSD: c.SavingMonth})
			}
			return out, err
		})
	}
	rt.license = license.Open(rt.cfg.Server.LicenseFile, rt.log)
	return rt.serve(ctx, true)
}

func (rt *agent) serve(ctx context.Context, withAudit bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errc := make(chan error, 4)

	gwSrv := &http.Server{Addr: rt.cfg.Proxy.Listen, Handler: rt.gw, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", rt.metrics.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	var latest auditHolder
	servers := []*http.Server{gwSrv}
	if rt.api == nil {
		mux.HandleFunc("GET /torqbit/v1/audit", latest.serveHTTP)
	} else {
		// The API replaces this route, which has no login.
		servers = append(servers, &http.Server{Addr: rt.cfg.Server.Listen, Handler: rt.api, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute})
		rt.log.Info("API enabled; /torqbit/v1/audit on the metrics port is off", "listen", rt.cfg.Server.Listen)
		if !isLoopback(rt.cfg.Server.Listen) {
			rt.log.Warn("the API listens on the network without TLS; put a TLS proxy in front of it", "listen", rt.cfg.Server.Listen)
		}
	}
	metricsSrv := &http.Server{Addr: rt.cfg.Telemetry.MetricsListen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	servers = append(servers, metricsSrv)
	for _, s := range servers {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", s.Addr, err)
		}
		wg.Add(1)
		go func(s *http.Server, ln net.Listener) {
			defer wg.Done()
			if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}(s, ln)
	}
	rt.log.Info("torqbit started", "version", version, "gateway", rt.cfg.Proxy.Listen, "metrics", rt.cfg.Telemetry.MetricsListen,
		"teams", len(rt.cfg.Teams), "audit", withAudit)

	if rt.shipper != nil {
		wg.Add(1)
		go func() { defer wg.Done(); rt.shipper.Run(ctx) }()
	}
	if rt.cfg.Proxy.StateFile != "" {
		wg.Add(1)
		go func() { defer wg.Done(); rt.persistLoop(ctx) }()
	}
	if rt.license != nil {
		wg.Add(1)
		go func() { defer wg.Done(); rt.license.Run(ctx) }()
	}
	if withAudit {
		wg.Add(1)
		go func() { defer wg.Done(); rt.auditLoop(ctx, &latest) }()
	}

	var runErr error
	select {
	case <-ctx.Done():
		rt.log.Info("shutting down")
	case runErr = <-errc:
	}
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer scancel()
	for _, s := range servers {
		_ = s.Shutdown(sctx)
	}
	wg.Wait()
	rt.saveState()
	return runErr
}

// isLoopback reports whether an address is only reachable from this machine.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func (rt *agent) auditLoop(ctx context.Context, latest *auditHolder) {
	aiSource := audit.AIUsageFunc(func() []audit.AIUsageStat {
		var out []audit.AIUsageStat
		for _, u := range rt.gw.AIUsage() {
			out = append(out, audit.AIUsageStat{Team: u.Team, Model: u.Model, Requests: u.Requests,
				PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, CostUSD: u.MonthSpendUSD, Since: u.Since})
		}
		return out
	})
	var scanners []audit.Scanner
	explicit := len(rt.cfg.Audit.Providers) > 0
	if rt.demo {
		scanners = demoScanners(rt.engine)
		if rt.api != nil { // the command-line demo report stays as it is
			for _, c := range audit.DemoSourceCollectors() {
				scanners = append(scanners, audit.NewScanner(c, rt.engine))
			}
		}
	} else {
		names := rt.cfg.Audit.Providers
		if explicit {
			names = append(append([]string{}, names...), "ai")
		}
		var err error
		if scanners, err = buildScanners(rt.cfg, names, aiSource, rt.engine, rt.log); err != nil {
			rt.log.Error("audit disabled", "err", err)
			return
		}
	}
	interval := rt.cfg.Audit.Interval
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	for {
		if rt.store != nil {
			if err := rt.store.ApplyRuleSwitches(ctx, rt.engine.Rules()); err != nil {
				rt.log.Error("cannot read which rules are on", "err", err)
			}
		}
		sum := audit.Run(ctx, scanners, audit.RunOptions{Explicit: explicit, MinMonthlySavingsUSD: rt.cfg.Audit.MinMonthlySavingsUSD, PerProviderTimeout: 10 * time.Minute, Logger: rt.log})
		if ctx.Err() != nil {
			return
		}
		sum.Demo = rt.demo
		rt.metrics.ObserveAudit(sum)
		if rt.shipper != nil {
			rt.shipper.ObserveAudit(sum)
		}
		if rt.store != nil {
			if err := rt.store.Record(ctx, sum); err != nil {
				rt.log.Error("cannot store findings", "err", err)
			}
		}
		latest.set(sum)
		rt.log.Info("audit complete", "findings", len(sum.Findings), "monthly_savings_usd", sum.TotalMonthlySavingsUSD, "next", interval)
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (rt *agent) persistLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			rt.saveState()
		}
	}
}

// saveState writes the limiter state atomically (temp file + rename).
func (rt *agent) saveState() {
	p := rt.cfg.Proxy.StateFile
	if p == "" {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".torqbit-state-*")
	if err != nil {
		rt.log.Warn("cannot save limiter state", "err", err)
		return
	}
	defer os.Remove(tmp.Name())
	if err := rt.limiter.SaveState(tmp); err != nil {
		tmp.Close()
		rt.log.Warn("cannot save limiter state", "err", err)
		return
	}
	if err := tmp.Close(); err == nil {
		if err := os.Rename(tmp.Name(), p); err != nil {
			rt.log.Warn("cannot save limiter state", "err", err)
		}
	}
}

// auditHolder serves the latest audit summary as JSON on the metrics port.
type auditHolder struct {
	mu  sync.RWMutex
	sum *audit.AuditSummary
}

func (h *auditHolder) set(s *audit.AuditSummary) {
	h.mu.Lock()
	h.sum = s
	h.mu.Unlock()
}

func (h *auditHolder) serveHTTP(w http.ResponseWriter, _ *http.Request) {
	h.mu.RLock()
	s := h.sum
	h.mu.RUnlock()
	if s == nil {
		http.Error(w, "first audit has not completed yet", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
