package audit

import (
	"context"
	"time"

	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/pricing"
	"github.com/torqbit/torqbit/internal/rules"
)

// Helpers with the signatures the scanners had before rules moved to YAML.
// The older tests keep their inputs and expectations, and run through the
// engine with the built-in rule files.

func testEngine(k K8sPricing, prices *pricing.Table) *Engine {
	e, err := NewEngine(EngineOptions{K8sPricing: k, ModelPrices: prices})
	if err != nil {
		panic(err)
	}
	return e
}

func defaultEngine() *Engine {
	p := config.Default().Audit.Pricing
	return testEngine(K8sPricing{VCPUHourUSD: p.VCPUHourUSD, GiBHourUSD: p.GiBRAMHourUSD}, nil)
}

func builtinRule(id string) *rules.Rule { return defaultEngine().rules.Get(id) }

func one(fs []WasteFinding) (WasteFinding, bool) {
	if len(fs) != 1 {
		return WasteFinding{}, false
	}
	return fs[0], true
}

func scanWith(ctx context.Context, c Collector) ([]WasteFinding, error) {
	return NewScanner(c, defaultEngine()).Scan(ctx)
}

func (s *AWSScanner) Scan(ctx context.Context) ([]WasteFinding, error) { return scanWith(ctx, s) }
func (s *GCPScanner) Scan(ctx context.Context) ([]WasteFinding, error) { return scanWith(ctx, s) }
func (s *DOScanner) Scan(ctx context.Context) ([]WasteFinding, error)  { return scanWith(ctx, s) }
func (s *K8sScanner) Scan(ctx context.Context) ([]WasteFinding, error) { return scanWith(ctx, s) }

func (s *AzureScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	e := defaultEngine()
	e.log = s.log
	return NewScanner(s, e).Scan(ctx)
}

func DemoScanners(k K8sPricing) []Scanner {
	var out []Scanner
	for _, c := range DemoCollectors() {
		out = append(out, NewScanner(c, testEngine(k, nil)))
	}
	return out
}

func demoScannerFor(p Provider, fn func() []*Resource) Scanner {
	return NewScanner(demoCollector{p, fn}, defaultEngine())
}

func defaultVMSteps(c VMCPU) int { return vmSteps(builtinRule("CLOUD-01"), c) }

func azureVMFinding(sub, region, rg, name, size string, cpu VMCPU, lookback int) (WasteFinding, string) {
	r := azureVM(sub, region, rg, name, "/id/"+name, size)
	r.setCPU(cpu)
	f, _ := one(defaultEngine().Evaluate([]*Resource{r}))
	return f, r.Skip
}

type azureDBCase struct {
	AzureDB
	AvgCPU, MaxCPU, MaxConns float64
	HaveConns                bool
}

func AzureDBFinding(d azureDBCase, idlePct float64, lookback int) (WasteFinding, bool) {
	return one(defaultEngine().Evaluate([]*Resource{azureDatabase(d.AzureDB).setUsage(d.AvgCPU, d.MaxCPU, d.MaxConns, d.HaveConns)}))
}

func rdsFinding(account, region, id, class, engine string, multiAZ bool, _, avgCPU, maxCPU, maxConns, _ float64, _ int) (WasteFinding, bool) {
	return one(defaultEngine().Evaluate([]*Resource{awsDatabase(account, region, id, class, engine, multiAZ).setUsage(avgCPU, maxCPU, maxConns, true)}))
}

func DefaultRightsizeParams(p K8sPricing) RightsizeParams {
	r := builtinRule("K8S-01")
	return RightsizeParams{Pricing: p, HeadroomPercent: r.Param("headroom_pct"), MinCPUMilli: int64(r.Param("min_cpu_millicores")),
		MinMemoryMiB: int64(r.Param("min_memory_mib")), MinReductionPercent: r.Param("min_reduction_pct")}
}

func BuildK8sFindings(samples []ContainerSample, p RightsizeParams) []WasteFinding {
	return testEngine(p.Pricing, nil).Evaluate(containerResources(samples))
}

func FindNodeConsolidation(nodes []NodeSample, p K8sPricing) []WasteFinding {
	var rs []*Resource
	for _, n := range nodes {
		rs = append(rs, nodeResource(n))
	}
	return testEngine(p, nil).Evaluate(rs)
}

type testAIScanner struct {
	src    AIUsageSource
	prices *pricing.Table
	now    func() time.Time
}

func NewAIScanner(src AIUsageSource, prices *pricing.Table) *testAIScanner {
	return &testAIScanner{src, prices, time.Now}
}

func (s *testAIScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	e := testEngine(K8sPricing{}, s.prices)
	e.now = s.now
	return NewScanner(NewAICollector(s.src), e).Scan(ctx)
}
