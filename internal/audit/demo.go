package audit

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/digitalocean/godo"

	"github.com/torqbit/torqbit/internal/pricing"
)

// DemoCollectors returns a realistic multi-cloud dataset. The engine judges
// it with the same rules as live data, so demo numbers reflect the real math.
func DemoCollectors() []Collector {
	return []Collector{
		demoCollector{ProviderK8s, demoK8s},
		demoCollector{ProviderAWS, demoAWS},
		demoCollector{ProviderGCP, demoGCP},
		demoCollector{ProviderAzure, demoAzure},
		demoCollector{ProviderDO, demoDO},
		demoCollector{ProviderAI, demoAI},
	}
}

// DemoSourceCollectors returns demo data of the sources that have to be
// configured. Only the web interface shows it.
func DemoSourceCollectors() []Collector {
	return []Collector{
		demoCollector{ProviderLiteLLM, demoLiteLLM},
		demoCollector{ProviderVLLM, demoVLLM},
		demoCollector{ProviderGitHub, demoGitHub},
		demoCollector{ProviderTrivy, demoTrivy},
	}
}

type demoCollector struct {
	p  Provider
	fn func() []*Resource
}

func (d demoCollector) Name() Provider                             { return d.p }
func (d demoCollector) Detect() (bool, string)                     { return true, "demo" }
func (d demoCollector) Metrics(context.Context, []*Resource) error { return nil }
func (d demoCollector) Discover(context.Context) (*Inventory, error) {
	inv := &Inventory{Resources: d.fn()}
	for _, k := range []Kind{KindVM, KindVolume, KindDatabase, KindContainer, KindNode, KindAIUsage, KindAIModel, KindAIKey, KindCIJob, KindSecurityScan} {
		inv.Scopes = append(inv.Scopes, Scope{Kind: k})
	}
	return inv, nil
}

func demoVM(r *Resource, cpu VMCPU) *Resource {
	r.setCPU(cpu)
	return r
}

func demoK8s() []*Resource {
	const cluster = "prod-eks-us-east-1"
	type wl struct {
		ns, kind, name, container string
		replicas                  int
		req, use                  Resources
		hpa                       bool
	}
	workloads := []wl{
		{"shop", "Deployment", "checkout-api", "api", 6, Resources{2000, 4096}, Resources{310, 890}, false},
		{"shop", "Deployment", "cart", "cart", 4, Resources{1000, 2048}, Resources{120, 340}, true},
		{"payments", "StatefulSet", "ledger", "postgres", 3, Resources{4000, 16384}, Resources{620, 5200}, false},
		{"data", "Deployment", "etl-worker", "worker", 8, Resources{2000, 8192}, Resources{150, 1210}, false},
		{"monitoring", "DaemonSet", "fluent-bit", "fluent-bit", 12, Resources{500, 1024}, Resources{38, 118}, false},
		{"ml", "Deployment", "embedding-svc", "server", 2, Resources{4000, 16384}, Resources{910, 6100}, false},
		{"ml", "Deployment", "embedding-svc", "envoy", 2, Resources{500, 512}, Resources{30, 61}, false},
		{"web", "Deployment", "frontend", "nginx", 3, Resources{250, 256}, Resources{190, 205}, false}, // already right-sized
	}
	var samples []ContainerSample
	for _, w := range workloads {
		for r := 0; r < w.replicas; r++ {
			u := w.use
			// replicas differ slightly; the peak is what counts
			u.CPUMilli = u.CPUMilli * int64(90+r%3*5) / 100
			u.MemoryMiB = u.MemoryMiB * int64(92+r%3*4) / 100
			samples = append(samples, ContainerSample{
				Cluster: cluster, Namespace: w.ns, OwnerKind: w.kind, OwnerName: w.name,
				Pod: fmt.Sprintf("%s-%d", w.name, r), Container: w.container,
				Requests: w.req, Usage: u, HasHPA: w.hpa,
			})
		}
	}
	out := containerResources(samples)

	alloc := Resources{7910, 30310} // m6i.2xlarge allocatable
	nodes := []NodeSample{
		{Name: "ip-10-0-1-21.ec2.internal", Requested: Resources{6100, 22000}, Usage: Resources{2900, 15100}},
		{Name: "ip-10-0-1-87.ec2.internal", Requested: Resources{5200, 19800}, Usage: Resources{2100, 12900}},
		{Name: "ip-10-0-2-14.ec2.internal", Requested: Resources{4800, 17000}, Usage: Resources{1700, 9800}},
		{Name: "ip-10-0-2-55.ec2.internal", Requested: Resources{1100, 3900}, Usage: Resources{240, 2100}},
		{Name: "ip-10-0-3-09.ec2.internal", Requested: Resources{900, 2600}, Usage: Resources{180, 1500}},
		{Name: "ip-10-0-3-72.ec2.internal", Requested: Resources{5900, 21500}, Usage: Resources{2600, 14200}},
	}
	for i := range nodes {
		nodes[i].Cluster, nodes[i].Allocatable, nodes[i].InstanceType = cluster, alloc, "m6i.2xlarge"
		nodes[i].Zone = []string{"us-east-1a", "us-east-1b", "us-east-1c"}[i%3]
	}
	for _, n := range nodes {
		out = append(out, nodeResource(n))
	}
	return out
}

func demoAWS() []*Resource {
	const acct, region = "412345678901", "us-east-1"
	return []*Resource{
		demoVM(awsVM(acct, region, "i-0a7c3e5b9d1f24680", "reporting-batch", "m5.2xlarge"), VMCPU{Avg: 2.4, P95Hourly: 9.8, MaxHourly: 13.5, Max1m: 88}),
		demoVM(awsVM(acct, region, "i-0f1e2d3c4b5a69788", "legacy-jenkins", "c5.4xlarge"), VMCPU{Avg: 1.3, P95Hourly: 4.6, MaxHourly: 8.9, Max1m: 97}),
		demoVM(awsVM(acct, region, "i-02468ace13579bdf0", "bastion-old", "t3.xlarge"), VMCPU{Avg: 0.6, P95Hourly: 1.1, MaxHourly: 4.2, Max1m: 61}),
		awsDatabase(acct, region, "orders-replica-analytics", "db.r5.2xlarge", "postgres", true).setUsage(4.1, 17.8, 34, true),
		awsDatabase(acct, region, "staging-mysql-2023", "db.m5.large", "mysql", false).setUsage(1.2, 3.4, 0, true),
		awsVolume(acct, region, "vol-0bb1c2d3e4f5a6b7c", "old-elasticsearch-data-2", "gp2", 1000, 142, ebsMonthlyCost("gp2", 1000, 0, 0)),
		awsVolume(acct, region, "vol-0a9b8c7d6e5f4a3b2", "pg-migration-scratch", "io1", 200, 61, ebsMonthlyCost("io1", 200, 4000, 0)),
		awsVolume(acct, region, "vol-07f6e5d4c3b2a1908", "", "gp3", 500, 23, ebsMonthlyCost("gp3", 500, 3000, 125)),
	}
}

func demoGCP() []*Resource {
	const project = "acme-analytics-prod"
	return []*Resource{
		demoVM(gcpVM(project, "us-central1-a", "airflow-scheduler-1", "n2-standard-16"), VMCPU{Avg: 3.1, P95Hourly: 14.2, MaxHourly: 21.7, Max1m: 93}),
		gcpDatabase(project, "us-central1", "metrics-pg", "POSTGRES_15", "db-custom-8-30720", true).setUsage(5.2, 21.0, 12, true),
		gcpDisk(project, "us-central1-b", "spark-shuffle-ssd-3", "pd-ssd", 1000, "2026-09-14T10:22:31.000-07:00"),
		gcpDisk(project, "us-central1-a", "ml-notebook-home-jdoe", "pd-balanced", 250, ""),
	}
}

func demoDO() []*Resource {
	const acct, region = "acme-platform", "nyc3"
	sizes := []godo.Size{
		{Slug: "s-2vcpu-4gb", Memory: 4096, Vcpus: 2, Disk: 80, PriceMonthly: 24, Available: true},
		{Slug: "s-4vcpu-8gb", Memory: 8192, Vcpus: 4, Disk: 160, PriceMonthly: 48, Available: true},
		{Slug: "s-8vcpu-16gb", Memory: 16384, Vcpus: 8, Disk: 320, PriceMonthly: 96, Available: true},
	}
	db := doDatabase(acct, region, "9cc10173-e9ea-4176-9dbc-a4cee4c4ff30", "sessions-db", "pg", "db-s-4vcpu-8gb", 3).setUsage(0, 4.3, 9, true)
	db.DB.Window, db.Metrics = "peak over 28 samples / 7d", nil
	return []*Resource{
		// This droplet was resized CPU/RAM-only, so its disk is still 160GB.
		demoVM(doVM(acct, region, 381245097, "wp-marketing-01", sizes[2], 160, sizes), VMCPU{Avg: 1.8, P95Hourly: 6.3, MaxHourly: 12.4, Max1m: 84}),
		db,
		doVolume(acct, region, "506f78a4-e098-11e5-ad9f-000f53306ae1", "minio-data-old", 500, 97),
	}
}

func demoAI() []*Resource {
	now := time.Now()
	since := now.Add(-10 * 24 * time.Hour)
	stats := []AIUsageStat{
		// Ticket triage: huge volume, tiny outputs, premium model.
		{Team: "support-triage", Model: "gpt-4o", Requests: 412_000, PromptTokens: 371_000_000, CompletionTokens: 24_700_000},
		// Search query rewriting on gpt-4.1.
		{Team: "search", Model: "gpt-4.1", Requests: 96_000, PromptTokens: 52_800_000, CompletionTokens: 5_300_000},
		// Long-form drafting: legitimately needs the big model; not flagged.
		{Team: "marketing", Model: "gpt-4o", Requests: 3_100, PromptTokens: 6_200_000, CompletionTokens: 4_650_000},
	}
	prices := pricing.NewTable(nil)
	var out []*Resource
	for _, u := range stats {
		u.Since, u.CostUSD = since, prices.Cost(u.Model, u.PromptTokens, u.CompletionTokens)
		r := aiUsage(u)
		r.observedAt = now
		out = append(out, r)
	}
	return out
}

func demoAzure() []*Resource {
	const sub, region = "8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13", "eastus"
	armID := func(rg, typ, name string) string {
		return "/subscriptions/" + sub + "/resourceGroups/" + rg + "/providers/Microsoft.Compute/" + typ + "/" + name
	}
	vm := func(rg, name, size string, cpu VMCPU) *Resource {
		return demoVM(azureVM(sub, region, rg, name, armID(rg, "virtualMachines", name), size), cpu)
	}
	disk := func(rg, name, sku string, size int64, age int) *Resource {
		return azureDisk(sub, region, rg, name, armID(rg, "disks", name), sku, size, age)
	}
	return []*Resource{
		vm("rg-analytics", "vm-powerbi-gateway", "Standard_D16s_v5", VMCPU{Avg: 2.2, P95Hourly: 8.4, MaxHourly: 14.1, Max1m: 71}),
		vm("rg-legacy", "vm-build-agent-03", "Standard_E8s_v5", VMCPU{Avg: 1.1, P95Hourly: 3.9, MaxHourly: 9.6, Max1m: 94}),
		azureDatabase(AzureDB{Kind: AzurePostgresFlex, Subscription: sub, Region: region, Group: "rg-orders", Server: "pg-orders-reporting", Engine: "PostgreSQL 16",
			SKU: "Standard_D8ds_v5", Tier: "GeneralPurpose", HA: true}).setUsage(3.8, 19.5, 22, true),
		azureDatabase(AzureDB{Kind: AzureMySQLFlex, Subscription: sub, Region: region, Group: "rg-wordpress", Server: "mysql-wp-staging", Engine: "MySQL",
			SKU: "Standard_D4ds_v4", Tier: "GeneralPurpose"}).setUsage(0.9, 2.1, 0, true),
		azureDatabase(AzureDB{Kind: AzureSQLDatabase, Subscription: sub, Region: region, Group: "rg-crm", Server: "sql-crm-prod", Name: "crm-archive", Engine: "Azure SQL",
			SKU: "GP_Gen5", Tier: "GeneralPurpose", VCores: 8}).setUsage(0.4, 1.2, 0, true),
		disk("rg-legacy", "vm-build-agent-01_DataDisk_0", "Premium_LRS", 1024, 88),
		disk("rg-analytics", "sqlvm-old-logs", "StandardSSD_LRS", 512, 203),
	}
}

func demoLiteLLM() []*Resource {
	const gateway = "litellm.internal"
	hash := func(name string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte("demo "+name))) }
	var out []*Resource
	for _, k := range []struct {
		name, team, owner string
		budget            bool
		agent             float64
		usage             AIUsageStat
	}{
		{"contracts-rag", "legal-tech", "", true, 0, AIUsageStat{Model: "claude-sonnet-4", Requests: 48_200, PromptTokens: 457_900_000, CompletionTokens: 19_300_000, CachedTokens: 9_100_000, CostUSD: 1663.20}},
		{"ci-shared", "platform", "", false, 0, AIUsageStat{Model: "gpt-4.1-mini", Requests: 21_400, PromptTokens: 38_500_000, CompletionTokens: 9_600_000, CachedTokens: 21_000_000, CostUSD: 24.46}},
		{"notebooks", "data-science", "", false, 0, AIUsageStat{Model: "gpt-4o", Requests: 9_800, PromptTokens: 16_700_000, CompletionTokens: 6_100_000, CachedTokens: 2_400_000, CostUSD: 99.75}},
		{"dev-amara", "web", "amara", true, 118.40, AIUsageStat{Model: "claude-sonnet-4", Requests: 5_100, PromptTokens: 201_000_000, CompletionTokens: 2_300_000, CachedTokens: 189_000_000, CostUSD: 127.20}},
		{"dev-bruno", "web", "bruno", true, 96.10, AIUsageStat{Model: "claude-sonnet-4", Requests: 4_300, PromptTokens: 164_000_000, CompletionTokens: 1_900_000, CachedTokens: 155_000_000, CostUSD: 102.00}},
		{"dev-chen", "payments", "chen", true, 141.75, AIUsageStat{Model: "claude-sonnet-4", Requests: 6_200, PromptTokens: 248_000_000, CompletionTokens: 2_700_000, CachedTokens: 235_000_000, CostUSD: 150.00}},
		{"dev-dalia", "payments", "dalia", true, 87.30, AIUsageStat{Model: "claude-sonnet-4", Requests: 3_700, PromptTokens: 149_000_000, CompletionTokens: 1_700_000, CachedTokens: 141_000_000, CostUSD: 91.80}},
		{"dev-emeka", "platform", "emeka", true, 934.60, AIUsageStat{Model: "claude-sonnet-4", Requests: 38_900, PromptTokens: 1_590_000_000, CompletionTokens: 16_900_000, CachedTokens: 1_502_000_000, CostUSD: 968.10}},
	} {
		h := hash(k.name)
		k.usage.Team = k.team
		out = append(out, aiKey(gateway, h, k.name, k.team, k.owner, AIKeySpec{Shared: k.owner == "", HasBudget: k.budget, SpendUSD: k.usage.CostUSD, AgentUSD: k.agent, GatewayURL: "https://" + gateway}),
			keyUsage(gateway, h, k.name, k.team, k.owner, k.usage))
	}
	return out
}

func demoVLLM() []*Resource {
	return []*Resource{
		servedModel("vllm-chat.ml:8000", "llama-3.3-70b-instruct", map[string]float64{"requests": 182_000, "prompt_tokens": 611_000_000, "completion_tokens": 58_000_000,
			"prefix_cache_queries": 0, "prefix_cache_hits": 0, "requests_running": 6, "requests_waiting": 2, "kv_cache_used": 0.71}),
		servedModel("vllm-code.ml:8000", "qwen2.5-coder-32b", map[string]float64{"requests": 64_000, "prompt_tokens": 292_000_000, "completion_tokens": 21_000_000,
			"prefix_cache_queries": 292_000_000, "prefix_cache_hits": 201_000_000, "requests_running": 2, "requests_waiting": 0, "kv_cache_used": 0.38}),
	}
}

func demoGitHub() []*Resource {
	job := func(repo, file, workflow, name string, monthly, wasted float64, runs, failures, flaky, minutes, wastedMin float64) *Resource {
		return ciJob(".github/workflows/"+file+"/"+name, name, CIJobSpec{Repository: repo, Workflow: workflow, FlakyRun: 18_402_771_935, FlakyAttempt: 1, WastedUSD: wasted}, monthly,
			map[string]float64{"job_runs": runs, "job_failures": failures, "flaky_runs": flaky, "job_minutes": minutes, "wasted_minutes": wastedMin})
	}
	return []*Resource{
		job("acme/shop", "ci.yml", "CI", "e2e (chromium)", 98.26, 14.08, 268, 47, 31, 7_536, 1_080),
		job("acme/shop", "ci.yml", "CI", "unit", 13.98, 0, 241, 9, 0, 1_072, 0),
		job("acme/ios-app", "build.yml", "Build", "ui-tests", 389.70, 37.99, 112, 19, 8, 2_891, 282),
		job("acme/payments", "ci.yml", "CI", "integration", 41.72, 0.86, 160, 6, 2, 3_200, 66),
	}
}

func demoTrivy() []*Resource {
	scan := func(image string, critical, high, medium, low, fixable, misconfigurations, secrets, age float64) *Resource {
		return &Resource{Kind: KindSecurityScan, Provider: ProviderTrivy, Type: "container_image", ID: image, Name: image, findingID: "trivy/" + image,
			Metrics: map[string]float64{"critical": critical, "high": high, "medium": medium, "low": low, "fixable": fixable,
				"misconfigurations": misconfigurations, "secrets": secrets, "report_age_days": age}}
	}
	return []*Resource{
		scan("registry.acme.dev/shop/checkout-api:4.18.2", 0, 3, 21, 48, 2, 1, 0, 1),
		scan("registry.acme.dev/legacy/billing-batch:2.0.7", 6, 41, 133, 212, 38, 3, 1, 1),
		scan("registry.acme.dev/ml/embedding-svc:1.9.0", 1, 12, 60, 95, 9, 0, 0, 6),
	}
}
