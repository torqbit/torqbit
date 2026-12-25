package audit

import (
	"bufio"
	"strings"
	"testing"
	"time"

	"github.com/digitalocean/godo"
	"github.com/digitalocean/godo/metrics"

	"github.com/torqbit/torqbit/internal/pricing"
)

func TestDownsizeInstanceType(t *testing.T) {
	cases := []struct {
		in    string
		steps int
		want  string
		ok    bool
	}{
		{"m5.2xlarge", 1, "m5.xlarge", true},
		{"c5.4xlarge", 2, "c5.xlarge", true},
		{"m5.large", 1, "", false}, // non-burstable floor is large
		{"t3.xlarge", 2, "t3.medium", true},
		{"db.r5.2xlarge", 1, "db.r5.xlarge", true},
		{"bogus", 1, "", false},
	}
	for _, c := range cases {
		got, ok := DownsizeInstanceType(c.in, c.steps, "nano")
		if got != c.want || ok != c.ok {
			t.Errorf("DownsizeInstanceType(%s, %d) = %s, %v", c.in, c.steps, got, ok)
		}
	}
}

func TestAWSPricesScaleWithSize(t *testing.T) {
	l, _ := AWSHourlyPrice("m5.large")
	x2, _ := AWSHourlyPrice("m5.2xlarge")
	if x2 != l*4 {
		t.Fatalf("2xlarge %.4f != 4 x large %.4f", x2, l)
	}
	if _, ok := AWSHourlyPrice("zz9.large"); ok {
		t.Fatal("unknown family should not be priced")
	}
}

func TestRecommendVMSteps(t *testing.T) {
	if recommendVMSteps(1, 10) != 2 || recommendVMSteps(3, 20) != 1 || recommendVMSteps(3, 45) != 0 {
		t.Fatal("unexpected step policy")
	}
}

func TestRDSRules(t *testing.T) {
	f, ok := rdsFinding("a", "r", "db1", "db.m5.large", "mysql", false, 0.171, 1, 2, 0, 10, 7)
	if !ok || f.Recommended != "snapshot and delete" || !f.Actions[0].Destructive || !strings.Contains(f.Actions[0].Command, "--final-db-snapshot-identifier") {
		t.Fatalf("zero-connection rule: %+v", f)
	}
	f, ok = rdsFinding("a", "r", "db2", "db.r5.2xlarge", "postgres", true, 2.0, 4, 18, 30, 10, 7)
	if !ok || f.Recommended != "db.r5.xlarge" {
		t.Fatalf("low cpu rule: %+v", f)
	}
	approx(t, "multi-az saving", f.MonthlySavingsUSD, (2.0-0.5*2)*HoursPerMonth)
	if _, ok := rdsFinding("a", "r", "db3", "db.r5.large", "postgres", false, 0.25, 35, 80, 200, 10, 7); ok {
		t.Fatal("busy database flagged")
	}
}

func TestEBSCost(t *testing.T) {
	approx(t, "gp2", ebsMonthlyCost("gp2", 100, 0, 0), 10)
	approx(t, "io1", ebsMonthlyCost("io1", 100, 1000, 0), 12.5+65)
	approx(t, "gp3 extras", ebsMonthlyCost("gp3", 100, 4000, 250), 8+5+5)
}

func TestGCPMachineTypes(t *testing.T) {
	if r, ok := DownsizeGCPMachineType("n2-standard-16"); !ok || r != "n2-standard-8" {
		t.Fatalf("got %s", r)
	}
	if _, ok := DownsizeGCPMachineType("e2-standard-2"); ok {
		t.Fatal("2 vCPU should be the floor")
	}
	p, ok := GCPHourlyPrice("n2-standard-4")
	approx(t, "n2-standard-4", p, 4*0.031611+16*0.004237)
	if !ok {
		t.Fatal("not priced")
	}
}

func TestCloudSQLTiers(t *testing.T) {
	v, m, ok := ParseCloudSQLTier("db-custom-8-30720")
	if !ok || v != 8 || m != 30720 {
		t.Fatalf("parse: %d %d %v", v, m, ok)
	}
	if r, _ := DownsizeCloudSQLTier("db-custom-8-30720"); r != "db-custom-4-15360" {
		t.Fatalf("downsize = %s", r)
	}
	if v, _, ok := ParseCloudSQLTier("db-n1-standard-4"); !ok || v != 4 {
		t.Fatal("legacy tier not parsed")
	}
	ha, _ := CloudSQLHourlyPrice("db-custom-2-7680", true)
	single, _ := CloudSQLHourlyPrice("db-custom-2-7680", false)
	approx(t, "HA doubles", ha, single*2)
}

func TestDownsizeDroplet(t *testing.T) {
	sizes := []godo.Size{
		{Slug: "s-2vcpu-4gb", Memory: 4096, Disk: 80, PriceMonthly: 24, Available: true},
		{Slug: "s-4vcpu-8gb", Memory: 8192, Disk: 160, PriceMonthly: 48, Available: true},
		{Slug: "s-4vcpu-8gb-amd", Memory: 8192, Disk: 160, PriceMonthly: 56, Available: true},
		{Slug: "s-8vcpu-16gb", Memory: 16384, Disk: 320, PriceMonthly: 96, Available: true},
	}
	rec, inPlace, ok := downsizeDroplet(sizes[3], 160, sizes)
	if !ok || rec.Slug != "s-4vcpu-8gb" || !inPlace {
		t.Fatalf("got %s inPlace=%v ok=%v", rec.Slug, inPlace, ok)
	}
	if _, inPlace, _ := downsizeDroplet(sizes[3], 320, sizes); inPlace {
		t.Fatal("320GB disk cannot shrink to a 160GB plan in place")
	}
	if dropletFamily("s-4vcpu-8gb-amd") == dropletFamily("s-4vcpu-8gb") {
		t.Fatal("amd and regular plans are different families")
	}
}

func TestDropletCPU(t *testing.T) {
	// Two modes over three samples: 100s of CPU time per interval.
	m := &godo.MetricsResponse{Data: godo.MetricsData{Result: []metrics.SampleStream{
		{Metric: metrics.Metric{"mode": "idle"}, Values: []metrics.SamplePair{{Timestamp: 0, Value: 0}, {Timestamp: 60000, Value: 98}, {Timestamp: 120000, Value: 188}}},
		{Metric: metrics.Metric{"mode": "user"}, Values: []metrics.SamplePair{{Timestamp: 0, Value: 0}, {Timestamp: 60000, Value: 2}, {Timestamp: 120000, Value: 12}}},
	}}}
	avg, mx, ok := dropletCPU(m)
	if !ok {
		t.Fatal("not ok")
	}
	approx(t, "avg", avg, 6)
	approx(t, "max", mx, 10)
}

func TestParseDBMetrics(t *testing.T) {
	text := `# HELP cpu_usage_idle idle
cpu_usage_idle{cpu="cpu0",host="h"} 50
cpu_usage_idle{cpu="cpu-total",host="h"} 96.5
pg_stat_database_numbackends{datname="app"} 3
pg_stat_database_numbackends{datname="postgres"} 1
`
	cpu, conns, err := ParseDBMetrics(bufio.NewScanner(strings.NewReader(text)))
	if err != nil {
		t.Fatal(err)
	}
	approx(t, "cpu", cpu, 3.5)
	approx(t, "conns", conns, 4)
}

func TestAIScannerDowngradeRule(t *testing.T) {
	prices := pricing.NewTable(nil)
	now := time.Now()
	stats := []AIUsageStat{
		{Team: "t", Model: "gpt-4o", Requests: 1000, PromptTokens: 500_000, CompletionTokens: 50_000, Since: now.Add(-73 * time.Hour)},
		{Team: "t", Model: "gpt-4o", Requests: 10, PromptTokens: 5_000, CompletionTokens: 500, Since: now.Add(-73 * time.Hour)}, // too few requests
		{Team: "long", Model: "gpt-4o", Requests: 1000, PromptTokens: 500_000, CompletionTokens: 2_000_000, Since: now.Add(-73 * time.Hour)},
	}
	for i := range stats {
		stats[i].CostUSD = prices.Cost(stats[i].Model, stats[i].PromptTokens, stats[i].CompletionTokens)
	}
	s := NewAIScanner(AIUsageFunc(func() []AIUsageStat { return stats }), prices)
	s.now = func() time.Time { return now }
	fs, err := s.Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].Recommended != "gpt-4o-mini" {
		t.Fatalf("findings: %+v", fs)
	}
	cur := stats[0].CostUSD
	alt := prices.Cost("gpt-4o-mini", 500_000, 50_000)
	approx(t, "projected saving", fs[0].MonthlySavingsUSD, (cur-alt)*HoursPerMonth/73)
}
