package audit

import (
	"context"

	"github.com/torqbit/torqbit/internal/pricing"
	"github.com/torqbit/torqbit/internal/rules"
)

// Helpers with the signatures the scanners had before rules moved to YAML.
// The older tests keep their inputs and expectations, and run through the
// engine with the built-in rule files.

func testEngine(prices *pricing.Table) *Engine {
	e, err := NewEngine(EngineOptions{ModelPrices: prices})
	if err != nil {
		panic(err)
	}
	return e
}

func defaultEngine() *Engine { return testEngine(nil) }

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

func (s *AzureScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	e := defaultEngine()
	e.log = s.log
	return NewScanner(s, e).Scan(ctx)
}

func DemoScanners() []Scanner {
	var out []Scanner
	for _, c := range DemoCollectors() {
		out = append(out, NewScanner(c, defaultEngine()))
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
