package audit

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/pricing"
	"github.com/torqbit/torqbit/internal/rules"
	builtinrules "github.com/torqbit/torqbit/rules"
)

// EngineOptions configures an Engine.
type EngineOptions struct {
	Rules        *rules.Set // nil = built-in rules
	LookbackDays int        // utilization window, for texts (default 7)
	K8sPricing   K8sPricing
	ModelPrices  *pricing.Table // nil = built-in prices
	Logger       *slog.Logger
}

// Engine evaluates rules against collected resources.
type Engine struct {
	rules    *rules.Set
	lookback int
	k8sPrice K8sPricing
	prices   *pricing.Table
	log      *slog.Logger
	now      func() time.Time
}

// evaluator is the algorithm behind a rule.
type evaluator struct {
	kinds []Kind
	// params and vars are what the algorithm reads from the rule and offers
	// to fix templates, so mistakes surface at startup and not mid-scan.
	params []string
	vars   []string
	eval   func(*Engine, *rules.Rule, []*Resource) []WasteFinding
}

var evaluators = map[string]evaluator{
	"vm-idle": {[]Kind{KindVM}, []string{"avg_cpu_below_pct", "one_step_p95_below_pct", "one_step_busiest_below_pct",
		"two_step_avg_below_pct", "two_step_p95_below_pct", "two_step_busiest_below_pct"},
		[]string{"id", "name", "account", "region", "group", "current", "recommended"}, evalVMs},
	"volume-orphaned": {[]Kind{KindVolume}, nil, []string{"id", "name", "account", "region", "group"}, evalVolumes},
	"database-idle": {[]Kind{KindDatabase}, []string{"avg_cpu_below_pct", "busiest_hour_below_pct"},
		[]string{"id", "account", "region", "group", "server", "database", "service", "tier", "nodes", "current", "recommended", "restart_days", "date"}, evalDatabases},
	"container-oversized": {[]Kind{KindContainer}, []string{"headroom_pct", "min_reduction_pct", "min_cpu_millicores", "min_memory_mib"},
		[]string{"namespace", "kind", "owner_kind", "name", "pod", "container", "cpu", "memory"}, evalContainers},
	"node-idle":          {[]Kind{KindNode}, []string{"low_request_pct", "low_usage_pct", "target_fill_pct"}, []string{"name"}, evalNodes},
	"ai-model-oversized": {[]Kind{KindAIUsage}, []string{"min_requests", "max_avg_completion_tokens"}, []string{"team", "model", "recommended"}, evalAIUsage},
	"ai-uncached": {[]Kind{KindAIUsage, KindAIModel}, []string{"min_requests", "min_avg_prompt_tokens", "max_cached_pct", "repeated_share_pct", "cached_discount_pct"},
		[]string{"model"}, evalUncached},
	"ai-key-budget":    {[]Kind{KindAIKey}, []string{"min_monthly_spend_usd", "budget_headroom_pct"}, []string{"name", "url", "body", "budget"}, evalKeyBudget},
	"ai-agent-outlier": {[]Kind{KindAIKey}, []string{"min_monthly_spend_usd", "times_median", "min_keys"}, []string{"name", "url", "body", "budget"}, evalAgentOutlier},
	"ci-flaky-job":     {[]Kind{KindCIJob}, []string{"min_flaky_runs"}, []string{"repository", "workflow", "job", "run", "attempt"}, evalFlakyJobs},
}

// LoadBuiltinRules returns a fresh copy of the embedded rules.
func LoadBuiltinRules() (*rules.Set, error) { return rules.Load(builtinrules.FS, nil) }

// NewEngine checks that every rule matches its evaluator and builds an engine.
func NewEngine(o EngineOptions) (*Engine, error) {
	if o.Rules == nil {
		var err error
		if o.Rules, err = LoadBuiltinRules(); err != nil {
			return nil, err
		}
	}
	for _, r := range o.Rules.All() {
		ev, ok := evaluators[r.Evaluator]
		if !ok {
			return nil, fmt.Errorf("rule %s: unknown evaluator %q", r.ID, r.Evaluator)
		}
		want := slices.Sorted(slices.Values(ev.params))
		if got := slices.Sorted(maps.Keys(r.Params)); !slices.Equal(got, want) {
			return nil, fmt.Errorf("rule %s: parameters are %v, evaluator %s needs %v", r.ID, got, r.Evaluator, want)
		}
		vars := map[string]string{}
		for _, v := range ev.vars {
			vars[v] = "x"
		}
		for _, name := range slices.Sorted(maps.Keys(r.Fixes)) {
			if _, _, err := r.Fixes[name].Render(vars); err != nil {
				return nil, fmt.Errorf("rule %s: fixes.%s: %w (available values: %v)", r.ID, name, err, ev.vars)
			}
		}
	}
	e := &Engine{rules: o.Rules, lookback: o.LookbackDays, k8sPrice: o.K8sPricing, prices: o.ModelPrices, log: o.Logger, now: time.Now}
	if e.lookback < 1 {
		e.lookback = 7
	}
	if e.prices == nil {
		e.prices = pricing.NewTable(nil)
	}
	if e.log == nil {
		e.log = slog.Default()
	}
	return e, nil
}

// ApplyConfig applies the thresholds set explicitly in quotas.yaml, which
// take precedence over rule files.
func ApplyConfig(s *rules.Set, a config.AuditConfig, log *slog.Logger) error {
	for _, o := range []struct {
		key, rule, param string
		value            float64
		skip             bool
	}{
		{"vm_idle_cpu_percent", "CLOUD-01", "avg_cpu_below_pct", a.VMIdleCPUPercent, false},
		{"db_idle_cpu_percent", "CLOUD-03", "avg_cpu_below_pct", a.DBIdleCPUPercent, false},
		{"kubernetes.headroom_percent", "K8S-01", "headroom_pct", a.Kubernetes.HeadroomPercent, false},
		// Zero has always meant "use the default" for the two floors.
		{"kubernetes.min_cpu_millicores", "K8S-01", "min_cpu_millicores", float64(a.Kubernetes.MinCPUMillicores), a.Kubernetes.MinCPUMillicores <= 0},
		{"kubernetes.min_memory_mib", "K8S-01", "min_memory_mib", float64(a.Kubernetes.MinMemoryMiB), a.Kubernetes.MinMemoryMiB <= 0},
	} {
		if o.skip || !a.IsSet(o.key) {
			continue
		}
		file, err := s.Override(o.rule, o.param, o.value)
		if err != nil {
			return err
		}
		if file != "" && log != nil {
			log.Warn("quotas.yaml overrides a value from the rules directory", "setting", "audit."+o.key, "value", o.value, "rule", o.rule, "file", file)
		}
	}
	return nil
}

// Rules returns the rules in use.
func (e *Engine) Rules() *rules.Set { return e.rules }

// LookbackDays returns the utilization window.
func (e *Engine) LookbackDays() int { return e.lookback }

// Evaluate runs every enabled rule. It also fills in resource prices.
func (e *Engine) Evaluate(rs []*Resource) []WasteFinding {
	byKind := map[Kind][]*Resource{}
	for _, r := range rs {
		e.price(r)
		byKind[r.Kind] = append(byKind[r.Kind], r)
	}
	var out []WasteFinding
	for _, rule := range e.rules.All() {
		if !rule.Enabled {
			continue
		}
		ev := evaluators[rule.Evaluator]
		var of []*Resource
		for _, k := range ev.kinds {
			of = append(of, byKind[k]...)
		}
		fs := ev.eval(e, rule, of)
		for i := range fs {
			fs[i].RuleID, fs[i].RuleTitle = rule.ID, rule.Title
			if rule.Severity != rules.SeverityAuto {
				fs[i].Severity = Severity(rule.Severity)
			}
		}
		out = append(out, fs...)
	}
	e.logSkipped(byKind[KindVM], out)
	return out
}

// logSkipped explains why each VM was not flagged.
func (e *Engine) logSkipped(vms []*Resource, findings []WasteFinding) {
	if len(vms) == 0 {
		return
	}
	type key struct {
		p       Provider
		account string
	}
	var order []key
	total, flagged, reasons := map[key]int{}, map[key]int{}, map[key]map[string]int{}
	for _, r := range vms {
		k := key{r.Provider, r.Account}
		if total[k] == 0 {
			order, reasons[k] = append(order, k), map[string]int{}
		}
		total[k]++
		if r.Skip != "" {
			reasons[k][r.Skip]++
			e.log.Debug("vm skipped", append([]any{"provider", r.Provider, "account", r.Account, "region", r.Region, "vm", firstNonEmpty(r.Name, r.ID),
				"size", r.VM.Size, "reason", r.Skip}, r.logAttrs...)...)
		}
	}
	for _, f := range findings {
		if f.Resource != nil && f.Resource.Kind == KindVM {
			flagged[key{f.Resource.Provider, f.Resource.Account}]++
		}
	}
	for _, k := range order {
		attrs := []any{"provider", k.p, "account", k.account, "vms", total[k], "flagged", flagged[k]}
		for _, why := range sortedKeys(reasons[k]) {
			attrs = append(attrs, "skipped: "+why, reasons[k][why])
		}
		e.log.Info("vms evaluated (--log-level debug lists each skipped VM)", attrs...)
	}
}

// price sets the monthly list price of resources that do not carry one.
func (e *Engine) price(r *Resource) {
	var hourly float64
	switch {
	case r.MonthlyCostUSD > 0:
		return
	case r.VM != nil:
		hourly, _ = vmHourly(r, r.VM.Size)
	case r.DB != nil:
		hourly, _ = dbHourly(r)
	case r.Node != nil:
		r.MonthlyCostUSD = MonthlyCost(r.Node.Allocatable, e.k8sPrice)
		return
	}
	r.MonthlyCostUSD = hourly * HoursPerMonth
}

// newFinding fills in everything a finding takes from its resource.
func newFinding(r *Resource, c Category) WasteFinding {
	return WasteFinding{
		ID: r.findingID, Provider: r.Provider, Category: c, Account: r.Account, Region: r.Region, Namespace: r.Namespace,
		ResourceType: r.Type, ResourceID: firstNonEmpty(r.shortID, r.ID), ResourceName: firstNonEmpty(r.displayName, r.Name),
		Metrics: r.Metrics, Resource: r,
	}
}

// fix renders a rule's fix template.
func (e *Engine) fix(rule *rules.Rule, name string, vars map[string]string) []DownsizeAction {
	f, ok := rule.Fixes[name]
	if !ok {
		e.log.Error("rule has no such fix", "rule", rule.ID, "fix", name)
		return nil
	}
	action, command, err := f.Render(vars)
	if err != nil {
		e.log.Error("cannot render fix", "rule", rule.ID, "fix", name, "err", err)
		return nil
	}
	kind := ActionCLI
	if command == "" {
		kind = ActionConfig
	}
	return []DownsizeAction{{Kind: kind, Description: action, Command: command, Destructive: f.Destructive}}
}

// --- CLOUD-01 idle VMs -------------------------------------------------------

func evalVMs(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	var out []WasteFinding
	for _, r := range rs {
		if r.NoData || r.Skip != "" {
			continue
		}
		f, why := e.evalVM(rule, r)
		if why != "" {
			r.Skip = why
			continue
		}
		out = append(out, f)
	}
	return out
}

func (e *Engine) evalVM(rule *rules.Rule, r *Resource) (WasteFinding, string) {
	size, cpu := r.VM.Size, r.VM.CPU
	cur, ok := vmHourly(r, size)
	if !ok {
		return WasteFinding{}, skipUnknownSize
	}
	if cpu.Avg >= rule.Param("avg_cpu_below_pct") {
		return WasteFinding{}, skipAvgCPU
	}
	steps := vmSteps(rule, cpu)
	if steps == 0 {
		return WasteFinding{}, skipPeakCPU
	}
	rec, fix, note := "", string(r.Provider), ""
	switch r.Provider {
	case ProviderAWS:
		rec, _ = DownsizeInstanceType(size, steps, "nano")
	case ProviderGCP:
		rec, _ = DownsizeGCPMachineType(size)
	case ProviderAzure:
		var why string
		if rec, why = azureDownsize(size, steps); rec == "" {
			return WasteFinding{}, why
		}
	case ProviderDO:
		if sz, inPlace, ok := downsizeDroplet(r.VM.DOSize, r.VM.DODiskGB, r.VM.DOSizes); ok {
			rec = sz.Slug
			if !inPlace {
				fix, note = "do-recreate", " The disk cannot shrink in place: snapshot and recreate on the smaller plan."
			}
		}
	}
	if rec == "" {
		return WasteFinding{}, skipSmallest
	}
	next, ok := vmHourly(r, rec)
	if !ok {
		return WasteFinding{}, skipUnknownSize
	}

	// After resizing, the 95th-percentile hour stays under this.
	after := 2 * rule.Param("one_step_p95_below_pct")
	f := newFinding(r, CategoryVMIdle)
	f.Current, f.Recommended = size, rec
	f.Utilization = fmt.Sprintf("cpu avg %.1f%% / p95 hour %.1f%% / busiest hour %.1f%% (%dd)", cpu.Avg, cpu.P95Hourly, cpu.MaxHourly, e.lookback)
	f.Reason = fmt.Sprintf("Average CPU over %d days is %.1f%% and the 95th-percentile hour is %.1f%%; after resizing, that hour stays under %.0f%%. Short spikes (busiest sample %.0f%%) are ignored.",
		e.lookback, cpu.Avg, cpu.P95Hourly, after, cpu.Max1m) + note
	f.MonthlyCostUSD = cur * HoursPerMonth
	f.MonthlySavingsUSD = f.MonthlyCostUSD - next*HoursPerMonth
	f.Actions = e.fix(rule, fix, map[string]string{"id": f.ResourceID, "name": r.Name, "account": r.Account, "region": r.Region,
		"group": r.VM.Group, "current": size, "recommended": rec})
	return f, ""
}

// vmHourly is the list price of a VM size on r's provider.
func vmHourly(r *Resource, size string) (float64, bool) {
	switch r.Provider {
	case ProviderAWS:
		return AWSHourlyPrice(size)
	case ProviderGCP:
		return GCPHourlyPrice(size)
	case ProviderAzure:
		return AzureVMHourlyPrice(size)
	case ProviderDO:
		if size == r.VM.DOSize.Slug {
			return r.VM.DOSize.PriceMonthly / HoursPerMonth, true
		}
		for _, s := range r.VM.DOSizes {
			if s.Slug == size {
				return s.PriceMonthly / HoursPerMonth, true
			}
		}
	}
	return 0, false
}

// vmSteps picks how far to downsize. Each step halves the vCPUs, which
// roughly doubles CPU %. Sizing uses hourly averages, not per-hour maxima:
// those are the busiest single minute, and nearly every VM briefly hits
// 90-100% (boot, patching, cron), which would rule out every VM. With the
// default thresholds:
//   - 1 step: the 95th-percentile hour stays under 60% and the busiest hour
//     under 100% afterwards.
//   - 2 steps: the VM is nearly idle (average under 2%) and even quartered
//     its 95th-percentile hour stays under 60% and its busiest hour under 100%.
func vmSteps(rule *rules.Rule, c VMCPU) int {
	switch {
	case c.Avg < rule.Param("two_step_avg_below_pct") && c.P95Hourly < rule.Param("two_step_p95_below_pct") && c.MaxHourly < rule.Param("two_step_busiest_below_pct"):
		return 2
	case c.P95Hourly < rule.Param("one_step_p95_below_pct") && c.MaxHourly < rule.Param("one_step_busiest_below_pct"):
		return 1
	default:
		return 0
	}
}

// --- CLOUD-02 orphaned volumes -------------------------------------------------

var volumeReason = map[Provider]string{
	ProviderAWS:   "Volume is not attached to any instance; a snapshot costs ~$0.05/GB-month and keeps the data.",
	ProviderGCP:   "Disk has no attached VM; a snapshot is far cheaper and keeps the data.",
	ProviderAzure: "Disk is not attached to any VM. An incremental snapshot costs ~$0.05/GiB-month of used data and keeps it restorable.",
	ProviderDO:    "Volume is not attached to any Droplet.",
}

func evalVolumes(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	var out []WasteFinding
	for _, r := range rs {
		f := newFinding(r, CategoryOrphanedVolume)
		f.Current, f.Recommended = r.Volume.Size+", unattached", "snapshot and delete"
		f.Utilization, f.Reason = r.Volume.Idle, volumeReason[r.Provider]
		f.MonthlyCostUSD, f.MonthlySavingsUSD = r.MonthlyCostUSD, r.MonthlyCostUSD
		f.Actions = e.fix(rule, string(r.Provider), map[string]string{"id": r.ID, "name": r.Name, "account": r.Account, "region": r.Region, "group": r.Volume.Group})
		out = append(out, f)
	}
	return out
}

// --- CLOUD-03 idle databases -----------------------------------------------------

func evalDatabases(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	evals := map[Provider]func(*rules.Rule, *Resource) (WasteFinding, bool){
		ProviderAWS: e.evalRDS, ProviderGCP: e.evalCloudSQL, ProviderAzure: e.evalAzureDB, ProviderDO: e.evalDODatabase,
	}
	var out []WasteFinding
	for _, r := range rs {
		eval := evals[r.Provider]
		if r.NoData || eval == nil {
			continue
		}
		if f, ok := eval(rule, r); ok {
			out = append(out, f)
		}
	}
	return out
}

func dbHourly(r *Resource) (float64, bool) {
	d := r.DB
	switch r.Provider {
	case ProviderAWS:
		h, ok := AWSHourlyPrice(d.Class)
		if d.HA {
			h *= 2
		}
		return h, ok
	case ProviderGCP:
		return CloudSQLHourlyPrice(d.Class, d.HA)
	case ProviderAzure:
		return d.Azure.hourly()
	case ProviderDO:
		m, ok := doDBMonthly[d.Class]
		return m * float64(d.Nodes) / HoursPerMonth, ok
	}
	return 0, false
}

func lowCPU(rule *rules.Rule, d *DBSpec) bool {
	return d.AvgCPU < rule.Param("avg_cpu_below_pct") && d.MaxCPU < rule.Param("busiest_hour_below_pct")
}

func (e *Engine) evalRDS(rule *rules.Rule, r *Resource) (WasteFinding, bool) {
	d := r.DB
	hourly, ok := dbHourly(r)
	if !ok {
		e.log.Debug("no price for db class", "class", d.Class)
		return WasteFinding{}, false
	}
	f := newFinding(r, CategoryDatabaseIdle)
	f.Current = d.Class + map[bool]string{true: " multi-az"}[d.HA]
	f.Utilization = fmt.Sprintf("cpu avg %.1f%%, max conns %.0f (%dd)", d.AvgCPU, d.MaxConns, e.lookback)
	f.MonthlyCostUSD = hourly * HoursPerMonth
	vars := map[string]string{"id": r.ID, "region": r.Region, "account": r.Account, "date": e.now().UTC().Format("20060102")}
	switch {
	case d.MaxConns < 1:
		f.Recommended = "snapshot and delete"
		f.Reason = fmt.Sprintf("No client connections in %d days.", e.lookback)
		f.MonthlySavingsUSD = f.MonthlyCostUSD
		f.Actions = e.fix(rule, "rds-unused", vars)
	case lowCPU(rule, d):
		rec, ok := DownsizeInstanceType(d.Class, 1, "micro")
		if !ok {
			return f, false
		}
		next, ok := AWSHourlyPrice(rec)
		if !ok {
			return f, false
		}
		if d.HA {
			next *= 2
		}
		f.Recommended = rec
		f.Reason = fmt.Sprintf("Average CPU %.1f%% is below %.0f%% over %d days.", d.AvgCPU, rule.Param("avg_cpu_below_pct"), e.lookback)
		f.MonthlySavingsUSD = f.MonthlyCostUSD - next*HoursPerMonth
		vars["recommended"] = rec
		f.Actions = e.fix(rule, "rds-downsize", vars)
	default:
		return f, false
	}
	return f, true
}

func (e *Engine) evalCloudSQL(rule *rules.Rule, r *Resource) (WasteFinding, bool) {
	d := r.DB
	hourly, ok := dbHourly(r)
	if !ok {
		return WasteFinding{}, false
	}
	f := newFinding(r, CategoryDatabaseIdle)
	f.Current = d.Class + map[bool]string{true: " HA"}[d.HA]
	f.Utilization = fmt.Sprintf("cpu avg %.1f%%, max conns %.0f (%dd)", d.AvgCPU, d.MaxConns, e.lookback)
	f.MonthlyCostUSD = hourly * HoursPerMonth
	vars := map[string]string{"id": r.ID, "account": r.Account, "region": r.Region}
	switch {
	case d.HaveConns && d.MaxConns < 1:
		f.Recommended = "stop (activation-policy NEVER)"
		f.Reason = fmt.Sprintf("No client connections in %d days. Stopped instances bill only for storage.", e.lookback)
		f.MonthlySavingsUSD = f.MonthlyCostUSD
		f.Actions = e.fix(rule, "cloudsql-unused", vars)
	case lowCPU(rule, d):
		rec, ok := DownsizeCloudSQLTier(d.Class)
		if !ok {
			return f, false
		}
		next, _ := CloudSQLHourlyPrice(rec, d.HA)
		f.Recommended = rec
		f.Reason = fmt.Sprintf("Average CPU %.1f%% is below %.0f%% over %d days. Tier changes restart the instance.", d.AvgCPU, rule.Param("avg_cpu_below_pct"), e.lookback)
		f.MonthlySavingsUSD = f.MonthlyCostUSD - next*HoursPerMonth
		vars["recommended"] = rec
		f.Actions = e.fix(rule, "cloudsql-downsize", vars)
	default:
		return f, false
	}
	return f, true
}

func (e *Engine) evalDODatabase(rule *rules.Rule, r *Resource) (WasteFinding, bool) {
	d := r.DB
	idle := rule.Param("avg_cpu_below_pct")
	monthly, ok := doDBMonthly[d.Class]
	if !ok || d.MaxCPU >= idle {
		return WasteFinding{}, false
	}
	rec, ok := DownsizeDODatabase(d.Class)
	if !ok {
		return WasteFinding{}, false
	}
	f := newFinding(r, CategoryDatabaseIdle)
	f.Current, f.Recommended = fmt.Sprintf("%s x%d", d.Class, d.Nodes), fmt.Sprintf("%s x%d", rec, d.Nodes)
	f.Utilization = fmt.Sprintf("cpu max %.1f%%, conns max %.0f (%s)", d.MaxCPU, d.MaxConns, d.Window)
	f.Reason = fmt.Sprintf("CPU stays below %.0f%%. Confirm with the Insights graph before resizing; resizes are online but cannot shrink disk.", idle)
	f.MonthlyCostUSD = monthly * float64(d.Nodes)
	f.MonthlySavingsUSD = f.MonthlyCostUSD - doDBMonthly[rec]*float64(d.Nodes)
	f.Actions = e.fix(rule, "do-downsize", map[string]string{"id": r.ID, "account": r.Account, "region": r.Region, "recommended": rec, "nodes": fmt.Sprint(d.Nodes)})
	return f, true
}
