package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/monitor/armmonitor"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/mysql/armmysqlflexibleservers"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/postgresql/armpostgresqlflexibleservers/v5"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/sql/armsql"

	"github.com/torqbit/torqbit/internal/config"
)

const azureManagementScope = "https://management.azure.com/.default"

// AzureScanner finds idle VMs, idle PostgreSQL / MySQL flexible servers and
// Azure SQL databases, and unattached managed disks. The built-in Reader
// role (plus Monitoring Reader, which Reader already implies for metrics) is
// sufficient.
type AzureScanner struct {
	cfg       config.AzureAuditConfig
	lookback  int
	vmIdlePct float64
	dbIdlePct float64
	log       *slog.Logger
	now       func() time.Time
	cred      azcore.TokenCredential
	opts      *arm.ClientOptions
}

// NewAzureScanner builds an Azure scanner.
func NewAzureScanner(a config.AuditConfig, log *slog.Logger) *AzureScanner {
	if log == nil {
		log = slog.Default()
	}
	return &AzureScanner{
		cfg: a.Azure, lookback: max(a.LookbackDays, 1), vmIdlePct: a.VMIdleCPUPercent, dbIdlePct: a.DBIdleCPUPercent,
		log: log, now: time.Now,
		opts: &arm.ClientOptions{ClientOptions: policy.ClientOptions{Telemetry: policy.TelemetryOptions{ApplicationID: "torqbit-auditor"}}},
	}
}

// Name implements Scanner.
func (s *AzureScanner) Name() Provider { return ProviderAzure }

// Detect implements Scanner. Managed identity on a VM is not probed (IMDS
// would stall off-Azure); use `--providers azure` there.
func (s *AzureScanner) Detect() (bool, string) {
	switch {
	case os.Getenv("AZURE_FEDERATED_TOKEN_FILE") != "" && os.Getenv("AZURE_CLIENT_ID") != "":
		return true, "workload identity"
	case os.Getenv("AZURE_CLIENT_ID") != "" && os.Getenv("AZURE_TENANT_ID") != "" &&
		(os.Getenv("AZURE_CLIENT_SECRET") != "" || os.Getenv("AZURE_CLIENT_CERTIFICATE_PATH") != ""):
		return true, "service principal"
	}
	if home, err := os.UserHomeDir(); err == nil {
		dir := os.Getenv("AZURE_CONFIG_DIR")
		if dir == "" {
			dir = filepath.Join(home, ".azure")
		}
		if _, err := os.Stat(filepath.Join(dir, "azureProfile.json")); err == nil {
			return true, "az login"
		}
	}
	return false, "no Azure credentials found (service principal env vars, workload identity or az login)"
}

// Scan implements Scanner.
func (s *AzureScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	if s.cred == nil {
		cred, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotConfigured, err)
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err = cred.GetToken(tctx, policy.TokenRequestOptions{Scopes: []string{azureManagementScope}})
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotConfigured, err)
		}
		s.cred = cred
	}
	subs, err := s.subscriptions(ctx)
	if err != nil {
		return nil, err
	}
	var out []WasteFinding
	var errs []error
	for _, sub := range subs {
		mc, err := armmonitor.NewMetricsClient(sub, s.cred, s.opts)
		if err != nil {
			errs = append(errs, fmt.Errorf("subscription %s: %w", sub, err))
			continue
		}
		f, err := s.scanSubscription(ctx, sub, mc)
		out = append(out, f...)
		if err != nil {
			errs = append(errs, fmt.Errorf("subscription %s: %w", sub, err))
		}
	}
	return out, errors.Join(errs...)
}

func (s *AzureScanner) subscriptions(ctx context.Context) ([]string, error) {
	if len(s.cfg.Subscriptions) > 0 {
		return s.cfg.Subscriptions, nil
	}
	if v := os.Getenv("AZURE_SUBSCRIPTION_ID"); v != "" {
		return []string{v}, nil
	}
	c, err := armsubscriptions.NewClient(s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var subs []string
	p := c.NewListPager(nil)
	for p.More() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list subscriptions: %w", err)
		}
		for _, sub := range page.Value {
			if sub.State != nil && string(*sub.State) == "Enabled" && sub.SubscriptionID != nil {
				subs = append(subs, *sub.SubscriptionID)
			}
		}
	}
	if len(subs) == 0 {
		return nil, errors.New("credential can see no enabled subscriptions: grant Reader on a subscription or set audit.azure.subscriptions")
	}
	return subs, nil
}

func (s *AzureScanner) scanSubscription(ctx context.Context, sub string, mc *armmonitor.MetricsClient) ([]WasteFinding, error) {
	type part func(context.Context, string, *armmonitor.MetricsClient) ([]WasteFinding, error)
	parts := map[string]part{"vms": s.scanVMs, "disks": s.scanDisks, "postgres": s.scanPostgres, "mysql": s.scanMySQL, "sql": s.scanSQL}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		out  []WasteFinding
		errs []error
	)
	for name, fn := range parts {
		wg.Add(1)
		go func(name string, fn part) {
			defer wg.Done()
			f, err := fn(ctx, sub, mc)
			mu.Lock()
			defer mu.Unlock()
			out = append(out, f...)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}(name, fn)
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

func (s *AzureScanner) scanVMs(ctx context.Context, sub string, mc *armmonitor.MetricsClient) ([]WasteFinding, error) {
	c, err := armcompute.NewVirtualMachinesClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	type vm struct{ id, name, rg, region, size string }
	var vms []vm
	power := map[string]string{} // lower-cased VM ID -> "running", "deallocated", ...
	// statusOnly returns power state for every VM in one listing.
	sp := c.NewListAllPager(&armcompute.VirtualMachinesClientListAllOptions{StatusOnly: to("true")})
	for sp.More() {
		page, err := sp.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Value {
			if v.ID == nil || v.Properties == nil || v.Properties.InstanceView == nil {
				continue
			}
			for _, st := range v.Properties.InstanceView.Statuses {
				if st.Code != nil && strings.HasPrefix(*st.Code, "PowerState/") {
					power[strings.ToLower(*v.ID)] = strings.TrimPrefix(*st.Code, "PowerState/")
				}
			}
		}
	}

	var (
		mu      sync.Mutex
		out     []WasteFinding
		skipped = map[string]int{}
	)
	skip := func(name, rg, size, reason string, attrs ...any) {
		mu.Lock()
		skipped[reason]++
		mu.Unlock()
		s.log.Debug("azure vm skipped", append([]any{"subscription", sub, "resource_group", rg, "vm", name, "size", size, "reason", reason}, attrs...)...)
	}

	p := c.NewListAllPager(nil)
	for p.More() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Value {
			if v.ID == nil || v.Name == nil || v.Properties == nil || v.Properties.HardwareProfile == nil || v.Properties.HardwareProfile.VMSize == nil {
				continue
			}
			rg, size := resourceGroup(*v.ID), string(*v.Properties.HardwareProfile.VMSize)
			switch state := power[strings.ToLower(*v.ID)]; {
			case state != "running":
				if state == "" {
					state = "unknown"
				}
				skip(*v.Name, rg, size, "not running: compute is not billed", "power_state", state)
			case v.Properties.VirtualMachineScaleSet != nil:
				skip(*v.Name, rg, size, "scale set member")
			case azureIsAKSNode(v.Tags):
				skip(*v.Name, rg, size, "AKS node: covered by the k8s audit")
			case azureTagTrue(v.Tags, "torqbit-ignore"):
				skip(*v.Name, rg, size, "tagged torqbit-ignore=true")
			case v.Properties.TimeCreated != nil && v.Properties.TimeCreated.After(cutoff):
				skip(*v.Name, rg, size, fmt.Sprintf("created less than %d days ago", s.lookback))
			default:
				vms = append(vms, vm{*v.ID, *v.Name, rg, deref(v.Location), size})
			}
		}
	}

	err = s.forEach(ctx, len(vms), func(i int) error {
		v := vms[i]
		if _, ok := AzureVMHourlyPrice(v.size); !ok {
			skip(v.name, v.rg, v.size, skipUnknownSize) // no point fetching metrics
			return nil
		}
		st, err := s.metrics(ctx, mc, v.id, "Percentage CPU", "Average,Maximum")
		if err != nil {
			return fmt.Errorf("%s metrics: %w", v.name, err)
		}
		cpu := st["Percentage CPU"]
		if need := s.lookback * 24 / 2; cpu.points < need {
			skip(v.name, v.rg, v.size, "not enough CPU history", "hourly_points", cpu.points, "needed", need)
			return nil
		}
		usage := VMCPU{Avg: cpu.avg, P95Hourly: cpu.p95Avg, MaxHourly: cpu.maxAvg, Max1m: cpu.max, Hours: cpu.points}
		cpuAttrs := []any{"cpu_avg_pct", round1(usage.Avg), "cpu_p95_hour_pct", round1(usage.P95Hourly),
			"cpu_busiest_hour_pct", round1(usage.MaxHourly), "cpu_busiest_minute_pct", round1(usage.Max1m)}
		if cpu.avg >= s.vmIdlePct {
			skip(v.name, v.rg, v.size, "average CPU at or above vm_idle_cpu_percent", append(cpuAttrs, "threshold_pct", s.vmIdlePct)...)
			return nil
		}
		f, why := azureVMFinding(sub, v.region, v.rg, v.name, v.size, usage, s.lookback)
		if why != "" {
			skip(v.name, v.rg, v.size, why, cpuAttrs...)
			return nil
		}
		mu.Lock()
		out = append(out, f)
		mu.Unlock()
		return nil
	})

	if total := len(out) + sum(skipped); total > 0 {
		attrs := []any{"subscription", sub, "vms", total, "flagged", len(out)}
		for _, r := range sortedKeys(skipped) {
			attrs = append(attrs, "skipped: "+r, skipped[r])
		}
		s.log.Info("azure vms evaluated (--log-level debug lists each skipped VM)", attrs...)
	}
	return out, err
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func sum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func (s *AzureScanner) scanDisks(ctx context.Context, sub string, _ *armmonitor.MetricsClient) ([]WasteFinding, error) {
	c, err := armcompute.NewDisksClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var out []WasteFinding
	p := c.NewListPager(nil)
	for p.More() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, d := range page.Value {
			if d.ID == nil || d.Name == nil || d.Properties == nil || d.Properties.DiskState == nil {
				continue
			}
			if string(*d.Properties.DiskState) != "Unattached" || d.ManagedBy != nil || azureTagTrue(d.Tags, "torqbit-ignore") {
				continue
			}
			sku := ""
			if d.SKU != nil && d.SKU.Name != nil {
				sku = string(*d.SKU.Name)
			}
			var size int64
			if d.Properties.DiskSizeGB != nil {
				size = int64(*d.Properties.DiskSizeGB)
			}
			age := 0
			if t := firstTime(d.Properties.LastOwnershipUpdateTime, d.Properties.TimeCreated); t != nil {
				age = int(s.now().Sub(*t).Hours() / 24)
			}
			out = append(out, AzureDiskFinding(sub, deref(d.Location), resourceGroup(*d.ID), *d.Name, *d.ID, sku, size, age))
		}
	}
	return out, nil
}

func (s *AzureScanner) scanPostgres(ctx context.Context, sub string, mc *armmonitor.MetricsClient) ([]WasteFinding, error) {
	c, err := armpostgresqlflexibleservers.NewServersClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var dbs []AzureDB
	var ids []string
	p := c.NewListBySubscriptionPager(nil)
	for p.More() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, sv := range page.Value {
			if sv.ID == nil || sv.Name == nil || sv.SKU == nil || sv.SKU.Name == nil || sv.SKU.Tier == nil || sv.Properties == nil ||
				sv.Properties.State == nil || string(*sv.Properties.State) != "Ready" || azureTagTrue(sv.Tags, "torqbit-ignore") {
				continue
			}
			ha := sv.Properties.HighAvailability != nil && sv.Properties.HighAvailability.Mode != nil && string(*sv.Properties.HighAvailability.Mode) != "Disabled"
			engine := "PostgreSQL"
			if sv.Properties.Version != nil {
				engine += " " + string(*sv.Properties.Version)
			}
			dbs = append(dbs, AzureDB{Kind: AzurePostgresFlex, Subscription: sub, Region: deref(sv.Location), Group: resourceGroup(*sv.ID),
				Server: *sv.Name, Engine: engine, SKU: *sv.SKU.Name, Tier: string(*sv.SKU.Tier), HA: ha})
			ids = append(ids, *sv.ID)
		}
	}
	return s.evaluateDBs(ctx, mc, dbs, ids, "cpu_percent,active_connections", "cpu_percent", "active_connections", false)
}

func (s *AzureScanner) scanMySQL(ctx context.Context, sub string, mc *armmonitor.MetricsClient) ([]WasteFinding, error) {
	c, err := armmysqlflexibleservers.NewServersClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var dbs []AzureDB
	var ids []string
	p := c.NewListPager(nil)
	for p.More() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, sv := range page.Value {
			if sv.ID == nil || sv.Name == nil || sv.SKU == nil || sv.SKU.Name == nil || sv.SKU.Tier == nil || sv.Properties == nil ||
				sv.Properties.State == nil || string(*sv.Properties.State) != "Ready" || azureTagTrue(sv.Tags, "torqbit-ignore") {
				continue
			}
			ha := sv.Properties.HighAvailability != nil && sv.Properties.HighAvailability.Mode != nil && string(*sv.Properties.HighAvailability.Mode) != "Disabled"
			dbs = append(dbs, AzureDB{Kind: AzureMySQLFlex, Subscription: sub, Region: deref(sv.Location), Group: resourceGroup(*sv.ID),
				Server: *sv.Name, Engine: "MySQL", SKU: *sv.SKU.Name, Tier: string(*sv.SKU.Tier), HA: ha})
			ids = append(ids, *sv.ID)
		}
	}
	return s.evaluateDBs(ctx, mc, dbs, ids, "cpu_percent,active_connections", "cpu_percent", "active_connections", false)
}

func (s *AzureScanner) scanSQL(ctx context.Context, sub string, mc *armmonitor.MetricsClient) ([]WasteFinding, error) {
	sc, err := armsql.NewServersClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	dc, err := armsql.NewDatabasesClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	var dbs []AzureDB
	var ids []string
	sp := sc.NewListPager(nil)
	for sp.More() {
		page, err := sp.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, sv := range page.Value {
			if sv.ID == nil || sv.Name == nil {
				continue
			}
			rg := resourceGroup(*sv.ID)
			dp := dc.NewListByServerPager(rg, *sv.Name, nil)
			for dp.More() {
				dpage, err := dp.NextPage(ctx)
				if err != nil {
					return nil, err
				}
				for _, d := range dpage.Value {
					if d.ID == nil || d.Name == nil || *d.Name == "master" || d.SKU == nil || d.SKU.Tier == nil || d.SKU.Capacity == nil ||
						d.Properties == nil || d.Properties.Status == nil || string(*d.Properties.Status) != "Online" || azureTagTrue(d.Tags, "torqbit-ignore") {
						continue
					}
					// Serverless (GP_S_*) already scales to zero; DTU tiers and elastic pools are not vCore-priced.
					if strings.Contains(deref(d.SKU.Name), "_S_") || deref(d.Kind) != "" && strings.Contains(deref(d.Kind), "serverless") {
						continue
					}
					if d.Properties.CreationDate != nil && d.Properties.CreationDate.After(cutoff) {
						continue
					}
					replicas := 0
					if d.Properties.HighAvailabilityReplicaCount != nil {
						replicas = int(*d.Properties.HighAvailabilityReplicaCount)
					}
					dbs = append(dbs, AzureDB{Kind: AzureSQLDatabase, Subscription: sub, Region: deref(d.Location), Group: rg,
						Server: *sv.Name, Name: *d.Name, Engine: "Azure SQL", SKU: deref(d.SKU.Name), Tier: *d.SKU.Tier,
						VCores: int(*d.SKU.Capacity), Replicas: replicas})
					ids = append(ids, *d.ID)
				}
			}
		}
	}
	return s.evaluateDBs(ctx, mc, dbs, ids, "cpu_percent,connection_successful", "cpu_percent", "connection_successful", true)
}

// evaluateDBs fetches CPU and connection metrics for each database and
// applies AzureDBFinding. With connTotal, the connection metric is a count
// of new connections (summed); otherwise it is a gauge (maximum).
func (s *AzureScanner) evaluateDBs(ctx context.Context, mc *armmonitor.MetricsClient, dbs []AzureDB, ids []string, names, cpuMetric, connMetric string, connTotal bool) ([]WasteFinding, error) {
	var (
		mu  sync.Mutex
		out []WasteFinding
	)
	err := s.forEach(ctx, len(dbs), func(i int) error {
		aggs := "Average,Maximum"
		if connTotal {
			aggs += ",Total"
		}
		st, err := s.metrics(ctx, mc, ids[i], names, aggs)
		if err != nil {
			return fmt.Errorf("%s metrics: %w", dbs[i].Server, err)
		}
		cpu, ok := st[cpuMetric]
		if !ok || cpu.points < s.lookback*24/2 {
			return nil
		}
		d := dbs[i]
		d.AvgCPU, d.MaxCPU = cpu.avg, cpu.maxAvg // busiest hour, not busiest minute
		if c, ok := st[connMetric]; ok && c.points > 0 {
			d.HaveConns = true
			d.MaxConns = c.max
			if connTotal {
				d.MaxConns = c.total
			}
		}
		if f, ok := AzureDBFinding(d, s.dbIdlePct, s.lookback); ok {
			mu.Lock()
			out = append(out, f)
			mu.Unlock()
		}
		return nil
	})
	return out, err
}

type azureStat struct {
	avg, max, total float64
	points          int
	p95Avg, maxAvg  float64 // over the hourly averages
}

// metrics reads hourly Average / Maximum / Total over the lookback window.
func (s *AzureScanner) metrics(ctx context.Context, mc *armmonitor.MetricsClient, resourceID, names, aggs string) (map[string]azureStat, error) {
	end := s.now().UTC().Truncate(time.Hour)
	start := end.AddDate(0, 0, -s.lookback)
	resp, err := mc.List(ctx, resourceID, &armmonitor.MetricsClientListOptions{
		Timespan:    to(start.Format(time.RFC3339) + "/" + end.Format(time.RFC3339)),
		Interval:    to("PT1H"),
		Metricnames: to(names),
		Aggregation: to(aggs),
	})
	if err != nil {
		return nil, err
	}
	out := map[string]azureStat{}
	for _, m := range resp.Value {
		if m == nil || m.Name == nil || m.Name.Value == nil {
			continue
		}
		var st azureStat
		var sum float64
		var avgs []float64
		for _, ts := range m.Timeseries {
			for _, v := range ts.Data {
				if v.Average != nil {
					sum += *v.Average
					avgs = append(avgs, *v.Average)
					st.points++
				}
				if v.Maximum != nil {
					st.max = math.Max(st.max, *v.Maximum)
				}
				if v.Total != nil {
					st.total += *v.Total
				}
			}
		}
		if st.points > 0 {
			st.avg = sum / float64(st.points)
			sort.Float64s(avgs)
			st.maxAvg = avgs[len(avgs)-1]
			st.p95Avg = percentile(avgs, 0.95)
		} else if st.total > 0 {
			st.points = 1
		}
		out[*m.Name.Value] = st
	}
	return out, nil
}

// forEach runs fn for 0..n-1 with bounded concurrency (Azure Monitor
// throttles around 12,000 calls/hour per principal), collecting errors.
func (s *AzureScanner) forEach(ctx context.Context, n int, fn func(int) error) error {
	sem := make(chan struct{}, 8)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(i); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if len(errs) > 5 {
		errs = append(errs[:5], fmt.Errorf("...and %d more", len(errs)-5))
	}
	return errors.Join(errs...)
}

func resourceGroup(id string) string {
	if r, err := arm.ParseResourceID(id); err == nil {
		return r.ResourceGroupName
	}
	return ""
}

func to[T any](v T) *T { return &v }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func firstTime(ts ...*time.Time) *time.Time {
	for _, t := range ts {
		if t != nil {
			return t
		}
	}
	return nil
}
