package audit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/rules"
	builtinrules "github.com/torqbit/torqbit/rules"
)

func userRules(t *testing.T, yaml string) *rules.Set {
	t.Helper()
	s, err := rules.Load(builtinrules.FS, fstest.MapFS{"r.yaml": &fstest.MapFile{Data: []byte(yaml)}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func parseAudit(t *testing.T, yaml string) config.AuditConfig {
	t.Helper()
	c := config.Default()
	if err := config.Parse([]byte(yaml), c); err != nil {
		t.Fatal(err)
	}
	return c.Audit
}

func vmAt(avg float64) *Resource {
	r := awsVM("a", "r", "i-1", "vm", "m5.2xlarge")
	r.setCPU(VMCPU{Avg: avg, P95Hourly: avg, MaxHourly: avg, Max1m: avg})
	return r
}

func TestThresholdPrecedence(t *testing.T) {
	const user = "id: CLOUD-01\ntrigger: {params: {avg_cpu_below_pct: 8}}\n"
	for name, c := range map[string]struct {
		rules, config string
		want          float64
		warn          bool
	}{
		"built-in":                {"", "", 5, false},
		"config default":          {user, "audit: {lookback_days: 7}", 8, false},
		"config without value":    {user, "audit: {vm_idle_cpu_percent: }", 8, false},
		"explicit config":         {"", "audit: {vm_idle_cpu_percent: 3}", 3, false},
		"explicit config vs user": {user, "audit: {vm_idle_cpu_percent: 3}", 3, true},
	} {
		t.Run(name, func(t *testing.T) {
			set, err := LoadBuiltinRules()
			if err != nil {
				t.Fatal(err)
			}
			if c.rules != "" {
				set = userRules(t, c.rules)
			}
			var log bytes.Buffer
			if err := ApplyConfig(set, parseAudit(t, c.config), slog.New(slog.NewTextHandler(&log, nil))); err != nil {
				t.Fatal(err)
			}
			if got := set.Get("CLOUD-01").Param("avg_cpu_below_pct"); got != c.want {
				t.Errorf("threshold %v, want %v", got, c.want)
			}
			if warned := strings.Contains(log.String(), "r.yaml"); warned != c.warn {
				t.Errorf("warning logged: %v, want %v", warned, c.warn)
			}
			e, err := NewEngine(EngineOptions{Rules: set})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(e.Evaluate([]*Resource{vmAt(c.want - 0.5)})); n != 1 {
				t.Errorf("VM under the threshold not flagged")
			}
			if n := len(e.Evaluate([]*Resource{vmAt(c.want)})); n != 0 {
				t.Errorf("VM at the threshold flagged")
			}
		})
	}
}

func TestUserRuleSeverityFixAndDisable(t *testing.T) {
	e, err := NewEngine(EngineOptions{Rules: userRules(t, "id: CLOUD-01\nseverity: high\nfixes: {aws: {action: 'Ask {{.id}}', command: 'echo {{quote .name}}'}}\n")})
	if err != nil {
		t.Fatal(err)
	}
	r := vmAt(1)
	r.Name = "a; rm -rf /"
	fs := e.Evaluate([]*Resource{r})
	if len(fs) != 1 || fs[0].Severity != SeverityHigh || fs[0].Actions[0].Command != "echo 'a; rm -rf /'" {
		t.Fatalf("findings %+v", fs)
	}
	if e, err = NewEngine(EngineOptions{Rules: userRules(t, "id: CLOUD-01\nenabled: false\n")}); err != nil {
		t.Fatal(err)
	}
	if fs := e.Evaluate([]*Resource{vmAt(1)}); len(fs) != 0 {
		t.Fatal("disabled rule still reports")
	}
	_, err = NewEngine(EngineOptions{Rules: userRules(t, "id: CLOUD-01\nfixes: {aws: {action: 'Resize {{.nmae}}'}}\n")})
	if err == nil || !strings.Contains(err.Error(), "nmae") {
		t.Fatalf("typo in a fix template: %v", err)
	}
}

func TestFingerprints(t *testing.T) {
	a, b := gcpDisk("p1", "z", "data", "pd-ssd", 1, ""), gcpDisk("p2", "z", "data", "pd-ssd", 1, "")
	if a.Fingerprint() == b.Fingerprint() {
		t.Error("same disk name in two projects collides")
	}
	if a.Fingerprint() != gcpDisk("p1", "z", "data", "pd-ssd", 9, "x").Fingerprint() {
		t.Error("fingerprint depends on more than identity")
	}
	seen := map[string]string{}
	for _, c := range DemoCollectors() {
		inv, _ := c.Discover(t.Context())
		for _, r := range inv.Resources {
			if other := seen[r.Fingerprint()]; other != "" {
				t.Errorf("%s and %s collide", other, r.findingID)
			}
			seen[r.Fingerprint()] = r.findingID
		}
	}
}

// unmeasured lists two VMs and then fails to read their CPU.
type unmeasured struct{}

func (unmeasured) Name() Provider         { return ProviderAWS }
func (unmeasured) Detect() (bool, string) { return true, "" }
func (unmeasured) Discover(context.Context) (*Inventory, error) {
	a, b := awsVM("1", "us-east-1", "i-a", "a", "m5.large"), awsVM("1", "us-east-1", "i-b", "b", "m5.large")
	a.NoData, b.NoData = true, true
	return &Inventory{Resources: []*Resource{a, b}, Scopes: []Scope{{Kind: KindVM}}}, nil
}
func (unmeasured) Metrics(context.Context, []*Resource) error { return errors.New("cloudwatch down") }

// When measuring fails, resources are still listed but marked unmeasured, so
// the store does not take silence for a fix.
func TestFailedMetricsLeaveResourcesUnjudged(t *testing.T) {
	sum := Run(t.Context(), []Scanner{NewScanner(unmeasured{}, defaultEngine())}, RunOptions{Explicit: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if sum.Providers[0].Status != StatusError || len(sum.Findings) != 0 {
		t.Fatalf("status %+v, %d findings", sum.Providers[0], len(sum.Findings))
	}
	rs := sum.Results[0].Resources
	if len(rs) == 0 {
		t.Fatal("no resources kept")
	}
	for _, r := range rs {
		if !r.NoData {
			t.Errorf("%s counted as measured", r.findingID)
		}
	}
}

func TestResultsIgnoreMinSavings(t *testing.T) {
	sum := Run(t.Context(), []Scanner{demoScannerFor(ProviderAWS, demoAWS)}, RunOptions{MinMonthlySavingsUSD: 1e6})
	if len(sum.Findings) != 0 || len(sum.Results[0].Findings) != 8 {
		t.Fatalf("%d shown, %d kept", len(sum.Findings), len(sum.Results[0].Findings))
	}
}
