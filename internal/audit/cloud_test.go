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

func TestVMSteps(t *testing.T) {
	cases := []struct {
		cpu  VMCPU
		want int
	}{
		{VMCPU{Avg: 1, P95Hourly: 3, MaxHourly: 10, Max1m: 99}, 2},  // one-minute spikes do not matter
		{VMCPU{Avg: 1, P95Hourly: 3, MaxHourly: 30, Max1m: 99}, 1},  // one busy hour: halve only
		{VMCPU{Avg: 3, P95Hourly: 20, MaxHourly: 45, Max1m: 99}, 1}, // not idle enough for two steps
		{VMCPU{Avg: 3, P95Hourly: 31, MaxHourly: 45, Max1m: 99}, 0}, // sustained busy hours
		{VMCPU{Avg: 1, P95Hourly: 2, MaxHourly: 55, Max1m: 99}, 0},  // one hour would saturate
	}
	for _, c := range cases {
		if got := defaultVMSteps(c.cpu); got != c.want {
			t.Errorf("vmSteps(%+v) = %d, want %d", c.cpu, got, c.want)
		}
	}
}

func TestHourlyCPU(t *testing.T) {
	hourly := make([]float64, 168)
	for i := range hourly {
		hourly[i] = 1
	}
	hourly[10], hourly[20] = 40, 12 // one busy hour, one moderate hour
	c := hourlyCPU(hourly, 99)
	approx(t, "avg", c.Avg, (166+40+12)/168.0)
	if c.P95Hourly != 1 || c.MaxHourly != 40 || c.Max1m != 99 || c.Hours != 168 {
		t.Fatalf("hourlyCPU = %+v", c)
	}
	if hourlyCPU(nil, 50) != (VMCPU{}) {
		t.Fatal("empty input")
	}
}

func TestAWSMetricStatCPU(t *testing.T) {
	m := metricStat{avg: 2, max: 97, points: 4, hourly: []float64{1, 2, 3, 2}}
	c := m.cpu()
	if c.MaxHourly != 3 || c.Max1m != 97 || c.Hours != 4 {
		t.Fatalf("cpu() = %+v", c)
	}
}

func TestGCPPercentCPU(t *testing.T) {
	st := seriesStat{avg: 0.02, max: 0.9, hourly: []float64{0.01, 0.02, 0.03}}
	c := st.percentCPU(0.95)
	approx(t, "avg", c.Avg, 2)
	approx(t, "busiest hour", c.MaxHourly, 3)
	approx(t, "busiest sample", c.Max1m, 95)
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
	cpu, ok := dropletCPU(m)
	if !ok {
		t.Fatal("not ok")
	}
	approx(t, "avg", cpu.Avg, 6)
	approx(t, "busiest sample", cpu.Max1m, 10)
	if cpu.Hours != 1 {
		t.Fatalf("hours = %d", cpu.Hours)
	}
}

// A one-minute 100% spike inside an otherwise idle hour must not make the
// hour look busy, and samples spaced over 2 hours still cover both hours.
func TestDropletCPUHourly(t *testing.T) {
	const minute, hour = 60_000, 3_600_000
	// Cumulative CPU-seconds: 60s of CPU per minute; idle except one busy minute.
	var idle, user []metrics.SamplePair
	var idleSec, userSec float64
	for i := 0; i <= 120; i++ {
		ts := metrics.Time(int64(i) * minute)
		idle = append(idle, metrics.SamplePair{Timestamp: ts, Value: metrics.SampleValue(idleSec)})
		user = append(user, metrics.SamplePair{Timestamp: ts, Value: metrics.SampleValue(userSec)})
		if i == 30 {
			userSec += 60 // the spike minute
		} else {
			idleSec += 59.4
			userSec += 0.6
		}
	}
	m := &godo.MetricsResponse{Data: godo.MetricsData{Result: []metrics.SampleStream{
		{Metric: metrics.Metric{"mode": "idle"}, Values: idle},
		{Metric: metrics.Metric{"mode": "user"}, Values: user},
	}}}
	cpu, ok := dropletCPU(m)
	if !ok || cpu.Hours != 2 {
		t.Fatalf("cpu = %+v %v", cpu, ok)
	}
	approx(t, "busiest sample", cpu.Max1m, 100)
	if cpu.MaxHourly > 3 {
		t.Fatalf("one busy minute made the hour %.1f%%", cpu.MaxHourly)
	}

	// Sparse samples: one every 2 hours still count as 2 covered hours each.
	sparse := &godo.MetricsResponse{Data: godo.MetricsData{Result: []metrics.SampleStream{
		{Metric: metrics.Metric{"mode": "idle"}, Values: []metrics.SamplePair{{Timestamp: 0, Value: 0}, {Timestamp: 2 * hour, Value: 7000}, {Timestamp: 4 * hour, Value: 14000}}},
		{Metric: metrics.Metric{"mode": "user"}, Values: []metrics.SamplePair{{Timestamp: 0, Value: 0}, {Timestamp: 2 * hour, Value: 200}, {Timestamp: 4 * hour, Value: 400}}},
	}}}
	if cpu, ok := dropletCPU(sparse); !ok || cpu.Hours != 4 {
		t.Fatalf("sparse: %+v %v", cpu, ok)
	}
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
