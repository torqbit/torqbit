package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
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

// AzureScanner collects VMs, PostgreSQL / MySQL flexible servers and
// Azure SQL databases, managed disks and blob containers. The built-in Reader
// role (plus Monitoring Reader, which Reader already implies for metrics) is
// sufficient.
type AzureScanner struct {
	cfg      config.AzureAuditConfig
	lookback int
	log      *slog.Logger
	now      func() time.Time
	cred     azcore.TokenCredential
	opts     *arm.ClientOptions
}

// NewAzureScanner builds an Azure scanner.
func NewAzureScanner(a config.AuditConfig, log *slog.Logger) *AzureScanner {
	if log == nil {
		log = slog.Default()
	}
	return &AzureScanner{
		cfg: a.Azure, lookback: max(a.LookbackDays, 1),
		log: log, now: time.Now,
		opts: &arm.ClientOptions{ClientOptions: policy.ClientOptions{Telemetry: policy.TelemetryOptions{ApplicationID: "torqbit-auditor"}}},
	}
}

// Name implements Collector.
func (s *AzureScanner) Name() Provider { return ProviderAzure }

// Detect implements Collector. Managed identity on a VM is not probed (IMDS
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

// Discover implements Collector.
func (s *AzureScanner) Discover(ctx context.Context) (*Inventory, error) {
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
	inv := &Inventory{}
	var errs []error
	for _, sub := range subs {
		if err := s.discoverSubscription(ctx, sub, inv); err != nil {
			errs = append(errs, fmt.Errorf("subscription %s: %w", sub, err))
		}
	}
	return inv, errors.Join(errs...)
}

// Metrics implements Collector.
func (s *AzureScanner) Metrics(ctx context.Context, rs []*Resource) error {
	bySub, blobs := map[string][]*Resource{}, map[string][]*Resource{}
	for _, r := range rs {
		switch {
		case r.Kind == KindBlobContainer:
			blobs[r.Account] = append(blobs[r.Account], r)
			if bySub[r.Account] == nil {
				bySub[r.Account] = []*Resource{}
			}
		case r.Skip == "" && (r.Kind == KindVM || r.Kind == KindDatabase):
			bySub[r.Account] = append(bySub[r.Account], r)
		}
	}
	var errs []error
	for _, sub := range sortedKeys(bySub) {
		mc, err := armmonitor.NewMetricsClient(sub, s.cred, s.opts)
		if err == nil && len(blobs[sub]) > 0 {
			// Sizes are only shown, so a failure here does not stop the VM and database metrics.
			if e := s.measureBlobAccounts(ctx, mc, blobs[sub]); e != nil {
				errs = append(errs, fmt.Errorf("subscription %s: %w", sub, e))
			}
		}
		if err == nil {
			err = s.forEach(ctx, len(bySub[sub]), func(i int) error {
				r := bySub[sub][i]
				measure := s.measureVM
				if r.Kind == KindDatabase {
					measure = s.measureDB
				}
				if err := measure(ctx, mc, r); err != nil {
					return fmt.Errorf("%s metrics: %w", r.Name, err)
				}
				return nil
			})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("subscription %s: %w", sub, err))
		}
	}
	return errors.Join(errs...)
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

func (s *AzureScanner) discoverSubscription(ctx context.Context, sub string, inv *Inventory) error {
	parts := []struct {
		name  string
		scope Scope
		list  func(context.Context, string) ([]*Resource, error)
	}{
		{"vms", Scope{Account: sub, Kind: KindVM}, s.listVMs},
		{"disks", Scope{Account: sub, Kind: KindVolume}, s.listDisks},
		{"databases", Scope{Account: sub, Kind: KindDatabase}, s.listDatabases},
		{"blob containers", Scope{Account: sub, Kind: KindBlobContainer}, s.listBlobContainers},
	}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs = make([]error, len(parts))
	)
	for i, part := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rs, err := part.list(ctx, sub)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				// Keep what was found, but do not claim the list is complete.
				inv.Resources = append(inv.Resources, rs...)
				errs[i] = fmt.Errorf("%s: %w", part.name, err)
				return
			}
			inv.add(part.scope, rs)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// listDatabases returns what the three services list, even if one fails.
func (s *AzureScanner) listDatabases(ctx context.Context, sub string) ([]*Resource, error) {
	parts := []struct {
		name string
		list func(context.Context, string) ([]*Resource, error)
	}{{"postgres", s.listPostgres}, {"mysql", s.listMySQL}, {"sql", s.listSQL}}
	var wg sync.WaitGroup
	found, errs := make([][]*Resource, len(parts)), make([]error, len(parts))
	for i, part := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if found[i], err = part.list(ctx, sub); err != nil {
				errs[i] = fmt.Errorf("%s: %w", part.name, err)
			}
		}()
	}
	wg.Wait()
	return slices.Concat(found...), errors.Join(errs...)
}

func (s *AzureScanner) listVMs(ctx context.Context, sub string) ([]*Resource, error) {
	c, err := armcompute.NewVirtualMachinesClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().AddDate(0, 0, -s.lookback)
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

	var out []*Resource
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
			size := string(*v.Properties.HardwareProfile.VMSize)
			r := azureVM(sub, deref(v.Location), resourceGroup(*v.ID), *v.Name, *v.ID, size).setTags(azureTags(v.Tags))
			switch state := power[strings.ToLower(*v.ID)]; {
			case state != "running":
				if state == "" {
					state = "unknown"
				}
				r.Skip = "not running: compute is not billed"
				r.logAttrs = append(r.logAttrs, "power_state", state)
				// Without a known state, do not conclude the VM was stopped.
				r.NoData = state == "unknown"
			case v.Properties.VirtualMachineScaleSet != nil:
				r.Skip = "scale set member"
			case azureIsAKSNode(v.Tags):
				r.Skip = "AKS node: sized by its node pool"
			case azureTagTrue(v.Tags, "torqbit-ignore"):
				r.Skip = "tagged torqbit-ignore=true"
			case v.Properties.TimeCreated != nil && v.Properties.TimeCreated.After(cutoff):
				r.Skip = fmt.Sprintf("created less than %d days ago", s.lookback)
			default:
				r.NoData = true
				if _, ok := AzureVMHourlyPrice(size); !ok {
					r.Skip = skipUnknownSize // no point fetching metrics
				}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *AzureScanner) measureVM(ctx context.Context, mc *armmonitor.MetricsClient, r *Resource) error {
	st, err := s.metrics(ctx, mc, r.ID, "Percentage CPU", "Average,Maximum")
	if err != nil {
		return err
	}
	cpu := st["Percentage CPU"]
	if need := s.lookback * 24 / 2; cpu.points < need {
		r.Skip = skipHistory
		r.logAttrs = append(r.logAttrs, "hourly_points", cpu.points, "needed", need)
		return nil
	}
	r.setCPU(VMCPU{Avg: cpu.avg, P95Hourly: cpu.p95Avg, MaxHourly: cpu.maxAvg, Max1m: cpu.max, Hours: cpu.points})
	r.NoData = false
	return nil
}

func azureTags(tags map[string]*string) map[string]string {
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		out[k] = deref(v)
	}
	return out
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func (s *AzureScanner) listDisks(ctx context.Context, sub string) ([]*Resource, error) {
	c, err := armcompute.NewDisksClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var out []*Resource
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
			sku := ""
			if d.SKU != nil && d.SKU.Name != nil {
				sku = string(*d.SKU.Name)
			}
			var size int64
			if d.Properties.DiskSizeGB != nil {
				size = int64(*d.Properties.DiskSizeGB)
			}
			rg := resourceGroup(*d.ID)
			var r *Resource
			// Every disk is listed; only an unattached one can be orphaned.
			// Reserved and ActiveSAS disks are in use too, by a VM or an export.
			if string(*d.Properties.DiskState) != "Unattached" || d.ManagedBy != nil {
				r = azureAttachedDisk(sub, deref(d.Location), rg, *d.Name, *d.ID, sku, size, lastSegment(deref(d.ManagedBy)))
			} else {
				age := 0
				if t := firstTime(d.Properties.LastOwnershipUpdateTime, d.Properties.TimeCreated); t != nil {
					age = int(s.now().Sub(*t).Hours() / 24)
				}
				r = azureDisk(sub, deref(d.Location), rg, *d.Name, *d.ID, sku, size, age)
			}
			if azureTagTrue(d.Tags, "torqbit-ignore") {
				r.Skip = "tagged torqbit-ignore=true"
			}
			out = append(out, r.setTags(azureTags(d.Tags)))
		}
	}
	return out, nil
}

func (s *AzureScanner) listPostgres(ctx context.Context, sub string) ([]*Resource, error) {
	c, err := armpostgresqlflexibleservers.NewServersClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var out []*Resource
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
			out = append(out, azureServer(AzureDB{Kind: AzurePostgresFlex, Subscription: sub, Region: deref(sv.Location), Group: resourceGroup(*sv.ID),
				Server: *sv.Name, Engine: engine, SKU: *sv.SKU.Name, Tier: string(*sv.SKU.Tier), HA: ha}, *sv.ID, sv.Tags))
		}
	}
	return out, nil
}

func (s *AzureScanner) listMySQL(ctx context.Context, sub string) ([]*Resource, error) {
	c, err := armmysqlflexibleservers.NewServersClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var out []*Resource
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
			out = append(out, azureServer(AzureDB{Kind: AzureMySQLFlex, Subscription: sub, Region: deref(sv.Location), Group: resourceGroup(*sv.ID),
				Server: *sv.Name, Engine: "MySQL", SKU: *sv.SKU.Name, Tier: string(*sv.SKU.Tier), HA: ha}, *sv.ID, sv.Tags))
		}
	}
	return out, nil
}

func (s *AzureScanner) listSQL(ctx context.Context, sub string) ([]*Resource, error) {
	sc, err := armsql.NewServersClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	dc, err := armsql.NewDatabasesClient(sub, s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	var out []*Resource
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
					out = append(out, azureServer(AzureDB{Kind: AzureSQLDatabase, Subscription: sub, Region: deref(d.Location), Group: rg,
						Server: *sv.Name, Name: *d.Name, Engine: "Azure SQL", SKU: deref(d.SKU.Name), Tier: *d.SKU.Tier,
						VCores: int(*d.SKU.Capacity), Replicas: replicas}, *d.ID, d.Tags))
				}
			}
		}
	}
	return out, nil
}

func azureServer(d AzureDB, armID string, tags map[string]*string) *Resource {
	r := azureDatabase(d).setTags(azureTags(tags))
	r.ID, r.NoData = armID, true
	return r
}

// measureDB reads CPU and connections. For Azure SQL the connection metric
// counts new connections (summed); for flexible servers it is a gauge.
func (s *AzureScanner) measureDB(ctx context.Context, mc *armmonitor.MetricsClient, r *Resource) error {
	connMetric, aggs := "active_connections", "Average,Maximum"
	isSQL := r.DB.Azure.Kind == AzureSQLDatabase
	if isSQL {
		connMetric, aggs = "connection_successful", aggs+",Total"
	}
	st, err := s.metrics(ctx, mc, r.ID, "cpu_percent,"+connMetric, aggs)
	if err != nil {
		return err
	}
	cpu, ok := st["cpu_percent"]
	if !ok || cpu.points < s.lookback*24/2 {
		return nil
	}
	conns, haveConns := st[connMetric]
	n := conns.max
	if isSQL {
		n = conns.total
	}
	r.setUsage(cpu.avg, cpu.maxAvg, n, haveConns && conns.points > 0) // busiest hour, not busiest minute
	return nil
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

// lastSegment is the name at the end of an ARM id, or "a VM" when the
// id is empty, as for a disk reserved by a stopped VM.
func lastSegment(id string) string {
	if i := strings.LastIndexByte(id, '/'); i >= 0 && i < len(id)-1 {
		return id[i+1:]
	}
	if id != "" {
		return id
	}
	return "a VM"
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
