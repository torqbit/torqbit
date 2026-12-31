package audit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/digitalocean/godo"

	"github.com/torqbit/torqbit/internal/config"
)

// doDBMonthly is the per-node monthly price of DigitalOcean managed
// database sizes (PostgreSQL / MySQL / Valkey basic plans).
var doDBMonthly = map[string]float64{
	"db-s-1vcpu-1gb": 15, "db-s-1vcpu-2gb": 30, "db-s-2vcpu-4gb": 60, "db-s-4vcpu-8gb": 120,
	"db-s-6vcpu-16gb": 240, "db-s-8vcpu-32gb": 480, "db-s-16vcpu-64gb": 960,
}

// DownsizeDODatabase returns the next cheaper basic database size.
func DownsizeDODatabase(size string) (string, bool) {
	cur, ok := doDBMonthly[size]
	if !ok {
		return "", false
	}
	best, bestPrice := "", 0.0
	for s, p := range doDBMonthly {
		if p < cur && p > bestPrice {
			best, bestPrice = s, p
		}
	}
	return best, best != ""
}

// DOScanner collects Droplets, managed databases and unattached
// volumes. A read-only API token is sufficient.
type DOScanner struct {
	token    string
	lookback int
	log      *slog.Logger
	http     *http.Client
	client   *godo.Client

	mu      sync.Mutex
	dbPeaks map[string]dbPeak // rolling peaks across scans (serve mode)
}

type dbPeak struct {
	cpuMax, connMax float64
	first, last     time.Time
	samples         int
}

// NewDOScanner builds a DigitalOcean scanner.
func NewDOScanner(a config.AuditConfig, log *slog.Logger) *DOScanner {
	if log == nil {
		log = slog.Default()
	}
	c := godo.NewFromToken(a.DigitalOcean.Token)
	c.UserAgent = "torqbit-auditor " + c.UserAgent
	return &DOScanner{
		token: a.DigitalOcean.Token, lookback: max(a.LookbackDays, 1), log: log, client: c,
		http:    &http.Client{Timeout: 10 * time.Second},
		dbPeaks: map[string]dbPeak{},
	}
}

// Name implements Collector.
func (s *DOScanner) Name() Provider { return ProviderDO }

// Detect implements Collector.
func (s *DOScanner) Detect() (bool, string) {
	if s.token == "" {
		return false, "DIGITALOCEAN_TOKEN not set"
	}
	return true, "DIGITALOCEAN_TOKEN"
}

// Discover implements Collector.
func (s *DOScanner) Discover(ctx context.Context) (*Inventory, error) {
	if s.token == "" {
		return nil, ErrNotConfigured
	}
	c := s.client
	account, known := "digitalocean", false
	if a, _, err := c.Account.Get(ctx); err == nil && a.Team != nil && a.Team.Name != "" {
		account, known = a.Team.Name, true
	} else if err != nil {
		var er *godo.ErrorResponse
		if errors.As(err, &er) && er.Response != nil && er.Response.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: token rejected", ErrNotConfigured)
		}
	}
	inv := &Inventory{}
	var errs []error
	for _, part := range []struct {
		name string
		kind Kind
		list func(context.Context, *godo.Client, string) ([]*Resource, error)
	}{{"droplets", KindVM, s.listDroplets}, {"databases", KindDatabase, s.listDatabases}, {"volumes", KindVolume, s.listVolumes}} {
		rs, err := part.list(ctx, c, account)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", part.name, err))
			continue
		}
		inv.Resources = append(inv.Resources, rs...)
		if known {
			inv.Scopes = append(inv.Scopes, Scope{Account: account, Kind: part.kind})
		}
	}
	return inv, errors.Join(errs...)
}

// Metrics implements Collector. Unreadable metrics are logged, not fatal:
// they need the metrics agent (Droplets) or network access (databases).
func (s *DOScanner) Metrics(ctx context.Context, rs []*Resource) error {
	var dbs []*Resource
	for _, r := range rs {
		switch r.Kind {
		case KindVM:
			s.measureDroplet(ctx, r)
		case KindDatabase:
			dbs = append(dbs, r)
		}
	}
	if len(dbs) == 0 {
		return nil
	}
	creds, _, err := s.client.Databases.GetMetricsCredentials(ctx)
	if err != nil {
		s.log.Debug("database metrics credentials unavailable; skipping database utilization", "err", err)
		return nil
	}
	for _, r := range dbs {
		ep, _ := r.probe.(*godo.ServiceAddress)
		cpu, conns, err := s.scrapeDBMetrics(ctx, ep, creds)
		if err != nil {
			s.log.Debug("database metrics scrape failed", "db", r.Name, "err", err)
			continue
		}
		p := s.recordDBPeak(r.ID, cpu, conns)
		r.DB.Window = "point-in-time sample"
		if p.samples > 1 {
			r.DB.Window = fmt.Sprintf("peak over %d samples / %s", p.samples, p.last.Sub(p.first).Round(time.Minute))
		}
		r.setUsage(0, p.cpuMax, p.connMax, true)
		delete(r.Metrics, "cpu_avg_pct") // only samples are available
	}
	return nil
}

func (s *DOScanner) listDroplets(ctx context.Context, c *godo.Client, account string) ([]*Resource, error) {
	var droplets []godo.Droplet
	opt := &godo.ListOptions{PerPage: 200}
	for {
		page, resp, err := c.Droplets.List(ctx, opt)
		if err != nil {
			return nil, err
		}
		droplets = append(droplets, page...)
		if resp.Links == nil || resp.Links.IsLastPage() {
			break
		}
		p, err := resp.Links.CurrentPage()
		if err != nil {
			break
		}
		opt.Page = p + 1
	}
	if len(droplets) == 0 {
		return nil, nil
	}
	sizes, err := s.listSizes(ctx, c)
	if err != nil {
		return nil, err
	}
	start := time.Now().AddDate(0, 0, -s.lookback)
	var out []*Resource
	for _, d := range droplets {
		if d.Status != "active" || d.Size == nil || hasTag(d.Tags, "torqbit-ignore") || hasTag(d.Tags, "k8s") {
			continue // DOKS nodes are sized by their node pool
		}
		if t, err := time.Parse(time.RFC3339, d.Created); err == nil && t.After(start) {
			continue
		}
		region := ""
		if d.Region != nil {
			region = d.Region.Slug
		}
		r := doVM(account, region, d.ID, d.Name, *d.Size, d.Disk, sizes).setTags(doTags(d.Tags))
		r.NoData = true
		out = append(out, r)
	}
	return out, nil
}

func doVM(account, region string, id int, name string, size godo.Size, diskGB int, sizes []godo.Size) *Resource {
	return &Resource{Kind: KindVM, Provider: ProviderDO, Account: account, Region: region, Type: "VirtualMachine", ID: strconv.Itoa(id), Name: name,
		findingID: fmt.Sprintf("do/vm/%d", id), VM: &VMSpec{Size: size.Slug, DOSize: size, DODiskGB: diskGB, DOSizes: sizes}}
}

// doTags turns DigitalOcean's flat tags into a map; "team:web" is a pair.
func doTags(tags []string) map[string]string {
	out := map[string]string{}
	for _, t := range tags {
		k, v, _ := strings.Cut(t, ":")
		out[k] = v
	}
	return out
}

func (s *DOScanner) measureDroplet(ctx context.Context, r *Resource) {
	end := time.Now()
	m, _, err := s.client.Monitoring.GetDropletCPU(ctx, &godo.DropletMetricsRequest{HostID: r.ID, Start: end.AddDate(0, 0, -s.lookback), End: end})
	if err != nil {
		r.Skip = "cpu metrics unavailable (is the metrics agent installed?)"
		r.logAttrs = append(r.logAttrs, "err", err)
		return
	}
	cpu, ok := dropletCPU(m)
	if !ok || cpu.Hours < s.lookback*24/2 {
		r.Skip = skipHistory
		r.logAttrs = append(r.logAttrs, "hourly_points", cpu.Hours)
		return
	}
	r.setCPU(cpu)
	r.NoData = false
}

func (s *DOScanner) listSizes(ctx context.Context, c *godo.Client) ([]godo.Size, error) {
	var sizes []godo.Size
	opt := &godo.ListOptions{PerPage: 200}
	for {
		page, resp, err := c.Sizes.List(ctx, opt)
		if err != nil {
			return nil, err
		}
		sizes = append(sizes, page...)
		if resp.Links == nil || resp.Links.IsLastPage() {
			return sizes, nil
		}
		p, err := resp.Links.CurrentPage()
		if err != nil {
			return sizes, nil
		}
		opt.Page = p + 1
	}
}

// dropletFamily strips the vCPU/memory tokens: "s-2vcpu-4gb-amd" -> "s--amd".
func dropletFamily(slug string) string {
	parts := strings.Split(slug, "-")
	var keep []string
	for _, p := range parts {
		if strings.HasSuffix(p, "vcpu") || strings.HasSuffix(p, "gb") {
			keep = append(keep, "")
			continue
		}
		keep = append(keep, p)
	}
	return strings.Join(keep, "-")
}

// downsizeDroplet picks the next cheaper available size in the same family.
// inPlace reports whether a CPU/RAM-only resize is possible (disk fits).
func downsizeDroplet(cur godo.Size, diskGB int, sizes []godo.Size) (rec godo.Size, inPlace, ok bool) {
	fam := dropletFamily(cur.Slug)
	var cands []godo.Size
	for _, sz := range sizes {
		if sz.Available && dropletFamily(sz.Slug) == fam && sz.PriceMonthly < cur.PriceMonthly && sz.Memory >= cur.Memory/2 {
			cands = append(cands, sz)
		}
	}
	if len(cands) == 0 {
		return godo.Size{}, false, false
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].PriceMonthly > cands[j].PriceMonthly })
	for _, c := range cands {
		if c.Disk >= diskGB {
			return c, true, true
		}
	}
	return cands[0], false, true
}

const hourMS = int64(time.Hour / time.Millisecond)

// dropletCPU converts cumulative per-mode CPU seconds into hourly average
// utilization, weighting each interval between samples by how much of it
// falls in each hour. The busiest single interval is kept for display.
// Counter resets (reboots) are skipped.
func dropletCPU(m *godo.MetricsResponse) (VMCPU, bool) {
	if m == nil {
		return VMCPU{}, false
	}
	type point struct{ total, idle float64 }
	byTS := map[int64]*point{}
	for _, series := range m.Data.Result {
		mode := string(series.Metric["mode"])
		for _, v := range series.Values {
			ts := int64(v.Timestamp)
			p := byTS[ts]
			if p == nil {
				p = &point{}
				byTS[ts] = p
			}
			p.total += float64(v.Value)
			if mode == "idle" {
				p.idle += float64(v.Value)
			}
		}
	}
	if len(byTS) < 2 {
		return VMCPU{}, false
	}
	keys := make([]int64, 0, len(byTS))
	for k := range byTS {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	type bucket struct{ weighted, ms float64 }
	hours := map[int64]*bucket{}
	var maxSample float64
	for i := 1; i < len(keys); i++ {
		a, b := byTS[keys[i-1]], byTS[keys[i]]
		dt := b.total - a.total
		if dt <= 0 {
			continue
		}
		util := (1 - (b.idle-a.idle)/dt) * 100
		maxSample = max(maxSample, util)
		// Spread the interval over every hour it covers (timestamps are Unix ms),
		// so hourly coverage is right whatever sample spacing the API picks.
		for t := keys[i-1]; t < keys[i]; {
			h := t / hourMS
			end := min((h+1)*hourMS, keys[i])
			bk := hours[h]
			if bk == nil {
				bk = &bucket{}
				hours[h] = bk
			}
			dur := float64(end - t)
			bk.weighted += util * dur
			bk.ms += dur
			t = end
		}
	}
	hourly := make([]float64, 0, len(hours))
	for _, bk := range hours {
		if bk.ms > 0 {
			hourly = append(hourly, bk.weighted/bk.ms)
		}
	}
	if len(hourly) == 0 {
		return VMCPU{}, false
	}
	return hourlyCPU(hourly, maxSample), true
}

func (s *DOScanner) listDatabases(ctx context.Context, c *godo.Client, account string) ([]*Resource, error) {
	var dbs []godo.Database
	opt := &godo.ListOptions{PerPage: 200}
	for {
		page, resp, err := c.Databases.List(ctx, opt)
		if err != nil {
			return nil, err
		}
		dbs = append(dbs, page...)
		if resp.Links == nil || resp.Links.IsLastPage() {
			break
		}
		p, err := resp.Links.CurrentPage()
		if err != nil {
			break
		}
		opt.Page = p + 1
	}
	var out []*Resource
	for _, d := range dbs {
		if d.Status != "online" || len(d.MetricsEndpoints) == 0 {
			continue
		}
		r := doDatabase(account, d.RegionSlug, d.ID, d.Name, d.EngineSlug, d.SizeSlug, max(d.NumNodes, 1)).setTags(doTags(d.Tags))
		r.probe, r.NoData = d.MetricsEndpoints[0], true
		out = append(out, r)
	}
	return out, nil
}

func doDatabase(account, region, id, name, engine, size string, nodes int) *Resource {
	return &Resource{Kind: KindDatabase, Provider: ProviderDO, Account: account, Region: region, Type: "ManagedDatabase", ID: id, Name: name,
		findingID: "do/db/" + id, displayName: fmt.Sprintf("%s (%s)", name, engine), DB: &DBSpec{Class: size, Nodes: nodes}}
}

func (s *DOScanner) recordDBPeak(id string, cpu, conns float64) dbPeak {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	p := s.dbPeaks[id]
	if p.samples == 0 || now.Sub(p.first) > time.Duration(s.lookback)*24*time.Hour {
		p = dbPeak{first: now}
	}
	p.cpuMax = max(p.cpuMax, cpu)
	p.connMax = max(p.connMax, conns)
	p.last = now
	p.samples++
	s.dbPeaks[id] = p
	return p
}

// scrapeDBMetrics reads the cluster's Prometheus endpoint and returns CPU
// utilization (100 - cpu_usage_idle) and the client connection count.
func (s *DOScanner) scrapeDBMetrics(ctx context.Context, ep *godo.ServiceAddress, creds *godo.DatabaseMetricsCredentials) (cpu, conns float64, err error) {
	if ep == nil || creds == nil {
		return 0, 0, errors.New("no endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://%s:%d/metrics", ep.Host, ep.Port), nil)
	if err != nil {
		return 0, 0, err
	}
	req.SetBasicAuth(creds.BasicAuthUsername, creds.BasicAuthPassword)
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("metrics endpoint returned %s", resp.Status)
	}
	return ParseDBMetrics(bufio.NewScanner(resp.Body))
}

// ParseDBMetrics extracts CPU and connection gauges from Prometheus text.
func ParseDBMetrics(sc *bufio.Scanner) (cpu, conns float64, err error) {
	idle, haveIdle := 0.0, false
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		name, rest, _ := strings.Cut(line, "{")
		labels := ""
		if strings.Contains(line, "{") {
			labels, rest, _ = strings.Cut(rest, "}")
		} else {
			name, rest, _ = strings.Cut(line, " ")
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, perr := strconv.ParseFloat(fields[0], 64)
		if perr != nil {
			continue
		}
		switch {
		case name == "cpu_usage_idle" && strings.Contains(labels, `cpu="cpu-total"`):
			idle, haveIdle = v, true
		case strings.HasSuffix(name, "numbackends"), strings.HasSuffix(name, "threads_connected"), strings.HasSuffix(name, "connected_clients"):
			conns += v
		}
	}
	if err := sc.Err(); err != nil {
		return 0, 0, err
	}
	if !haveIdle {
		return 0, 0, errors.New("cpu_usage_idle not found")
	}
	return 100 - idle, conns, nil
}

func (s *DOScanner) listVolumes(ctx context.Context, c *godo.Client, account string) ([]*Resource, error) {
	var out []*Resource
	params := &godo.ListVolumeParams{ListOptions: &godo.ListOptions{PerPage: 200}}
	for {
		vols, resp, err := c.Storage.ListVolumes(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, v := range vols {
			region := ""
			if v.Region != nil {
				region = v.Region.Slug
			}
			r := doVolume(account, region, v.ID, v.Name, v.SizeGigaBytes, int(time.Since(v.CreatedAt).Hours()/24))
			if len(v.DropletIDs) > 0 { // every volume is listed; only one without a Droplet is orphaned
				r.attachedTo(fmt.Sprintf("Droplet %d", v.DropletIDs[0]))
			}
			if hasTag(v.Tags, "torqbit-ignore") {
				r.Skip = "tagged torqbit-ignore"
			}
			out = append(out, r.setTags(doTags(v.Tags)))
		}
		if resp.Links == nil || resp.Links.IsLastPage() {
			return out, nil
		}
		p, err := resp.Links.CurrentPage()
		if err != nil {
			return out, nil
		}
		params.ListOptions.Page = p + 1
	}
}

func doVolume(account, region, id, name string, sizeGB int64, ageDays int) *Resource {
	return &Resource{Kind: KindVolume, Provider: ProviderDO, Account: account, Region: region, Type: "Volume", ID: id, Name: name,
		MonthlyCostUSD: float64(sizeGB) * doVolumeGBMonth, findingID: "do/volume/" + id, Metrics: map[string]float64{"size_gib": float64(sizeGB), "attached": 0},
		Volume: &VolumeSpec{Size: fmt.Sprintf("%dGB", sizeGB), Idle: fmt.Sprintf("unattached, %dd old", ageDays)}}
}

func hasTag(tags []string, t string) bool {
	for _, x := range tags {
		if x == t {
			return true
		}
	}
	return false
}
