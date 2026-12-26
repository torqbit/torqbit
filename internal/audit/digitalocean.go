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

// DOScanner finds idle Droplets, idle managed databases and unattached
// volumes. A read-only API token is sufficient.
type DOScanner struct {
	token     string
	lookback  int
	vmIdlePct float64
	dbIdlePct float64
	log       *slog.Logger
	http      *http.Client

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
	return &DOScanner{
		token: a.DigitalOcean.Token, lookback: max(a.LookbackDays, 1),
		vmIdlePct: a.VMIdleCPUPercent, dbIdlePct: a.DBIdleCPUPercent, log: log,
		http:    &http.Client{Timeout: 10 * time.Second},
		dbPeaks: map[string]dbPeak{},
	}
}

// Name implements Scanner.
func (s *DOScanner) Name() Provider { return ProviderDO }

// Detect implements Scanner.
func (s *DOScanner) Detect() (bool, string) {
	if s.token == "" {
		return false, "DIGITALOCEAN_TOKEN not set"
	}
	return true, "DIGITALOCEAN_TOKEN"
}

// Scan implements Scanner.
func (s *DOScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	if s.token == "" {
		return nil, ErrNotConfigured
	}
	c := godo.NewFromToken(s.token)
	c.UserAgent = "torqbit-auditor " + c.UserAgent
	account := "digitalocean"
	if a, _, err := c.Account.Get(ctx); err == nil && a.Team != nil && a.Team.Name != "" {
		account = a.Team.Name
	} else if err != nil {
		var er *godo.ErrorResponse
		if errors.As(err, &er) && er.Response != nil && er.Response.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: token rejected", ErrNotConfigured)
		}
	}
	var out []WasteFinding
	var errs []error
	if f, err := s.scanDroplets(ctx, c, account); err != nil {
		errs = append(errs, fmt.Errorf("droplets: %w", err))
	} else {
		out = append(out, f...)
	}
	if f, err := s.scanDatabases(ctx, c, account); err != nil {
		errs = append(errs, fmt.Errorf("databases: %w", err))
	} else {
		out = append(out, f...)
	}
	if f, err := s.scanVolumes(ctx, c, account); err != nil {
		errs = append(errs, fmt.Errorf("volumes: %w", err))
	} else {
		out = append(out, f...)
	}
	return out, errors.Join(errs...)
}

func (s *DOScanner) scanDroplets(ctx context.Context, c *godo.Client, account string) ([]WasteFinding, error) {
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
	end := time.Now()
	start := end.AddDate(0, 0, -s.lookback)
	var out []WasteFinding
	for _, d := range droplets {
		if d.Status != "active" || d.Size == nil || hasTag(d.Tags, "torqbit-ignore") || hasTag(d.Tags, "k8s") {
			continue // DOKS nodes are covered by the Kubernetes scanner
		}
		if t, err := time.Parse(time.RFC3339, d.Created); err == nil && t.After(start) {
			continue
		}
		m, _, err := c.Monitoring.GetDropletCPU(ctx, &godo.DropletMetricsRequest{HostID: strconv.Itoa(d.ID), Start: start, End: end})
		if err != nil {
			s.log.Debug("droplet cpu metrics unavailable (is the metrics agent installed?)", "droplet", d.Name, "err", err)
			continue
		}
		cpu, ok := dropletCPU(m)
		switch {
		case !ok || cpu.Hours < s.lookback*24/2:
			s.log.Debug("droplet skipped", "droplet", d.Name, "size", d.Size.Slug, "reason", "not enough CPU history", "hourly_points", cpu.Hours)
			continue
		case cpu.Avg >= s.vmIdlePct || vmSteps(cpu) == 0:
			reason := skipPeakCPU
			if cpu.Avg >= s.vmIdlePct {
				reason = "average CPU at or above vm_idle_cpu_percent"
			}
			s.log.Debug("droplet skipped", "droplet", d.Name, "size", d.Size.Slug, "reason", reason,
				"cpu_avg_pct", round1(cpu.Avg), "cpu_p95_hour_pct", round1(cpu.P95Hourly), "cpu_busiest_hour_pct", round1(cpu.MaxHourly))
			continue
		}
		rec, inPlace, ok := downsizeDroplet(*d.Size, d.Disk, sizes)
		if !ok {
			continue
		}
		cmd := doResizeCmd(d.ID, rec.Slug)
		f := vmFinding(ProviderDO, strconv.Itoa(d.ID), d.Name, account, d.Region.Slug, d.Size.Slug, rec.Slug,
			d.Size.PriceMonthly/HoursPerMonth, rec.PriceMonthly/HoursPerMonth, cpu, s.lookback, cmd)
		if !inPlace {
			f.Reason += " The disk cannot shrink in place: snapshot and recreate on the smaller plan."
			f.Actions = []DownsizeAction{{Kind: ActionConfig, Description: fmt.Sprintf("Snapshot droplet %d and create a new %s droplet from the snapshot", d.ID, rec.Slug)}}
		}
		out = append(out, f)
	}
	return out, nil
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

func (s *DOScanner) scanDatabases(ctx context.Context, c *godo.Client, account string) ([]WasteFinding, error) {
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
	if len(dbs) == 0 {
		return nil, nil
	}
	creds, _, err := c.Databases.GetMetricsCredentials(ctx)
	if err != nil {
		s.log.Debug("database metrics credentials unavailable; skipping database utilization", "err", err)
		return nil, nil
	}
	var out []WasteFinding
	for _, d := range dbs {
		if d.Status != "online" || len(d.MetricsEndpoints) == 0 {
			continue
		}
		cpu, conns, err := s.scrapeDBMetrics(ctx, d.MetricsEndpoints[0], creds)
		if err != nil {
			s.log.Debug("database metrics scrape failed", "db", d.Name, "err", err)
			continue
		}
		p := s.recordDBPeak(d.ID, cpu, conns)
		monthly, ok := doDBMonthly[d.SizeSlug]
		if !ok {
			continue
		}
		cost := monthly * float64(max(d.NumNodes, 1))
		if p.cpuMax >= s.dbIdlePct {
			continue
		}
		rec, ok := DownsizeDODatabase(d.SizeSlug)
		if !ok {
			continue
		}
		window := "point-in-time sample"
		if p.samples > 1 {
			window = fmt.Sprintf("peak over %d samples / %s", p.samples, p.last.Sub(p.first).Round(time.Minute))
		}
		out = append(out, WasteFinding{
			ID:                "do/db/" + d.ID,
			Provider:          ProviderDO,
			Category:          CategoryDatabaseIdle,
			Account:           account,
			Region:            d.RegionSlug,
			ResourceType:      "ManagedDatabase",
			ResourceID:        d.ID,
			ResourceName:      fmt.Sprintf("%s (%s)", d.Name, d.EngineSlug),
			Current:           fmt.Sprintf("%s x%d", d.SizeSlug, max(d.NumNodes, 1)),
			Recommended:       fmt.Sprintf("%s x%d", rec, max(d.NumNodes, 1)),
			Utilization:       fmt.Sprintf("cpu max %.1f%%, conns max %.0f (%s)", p.cpuMax, p.connMax, window),
			Reason:            fmt.Sprintf("CPU stays below %.0f%%. Confirm with the Insights graph before resizing; resizes are online but cannot shrink disk.", s.dbIdlePct),
			MonthlyCostUSD:    cost,
			MonthlySavingsUSD: cost - doDBMonthly[rec]*float64(max(d.NumNodes, 1)),
			Metrics:           map[string]float64{"cpu_max_pct": p.cpuMax, "connections_max": p.connMax},
			Actions: []DownsizeAction{{
				Kind:        ActionCLI,
				Description: "Resize the cluster to the smaller plan",
				Command:     fmt.Sprintf("doctl databases resize %s --size %s --num-nodes %d --wait", d.ID, rec, max(d.NumNodes, 1)),
			}},
		})
	}
	return out, nil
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

func (s *DOScanner) scanVolumes(ctx context.Context, c *godo.Client, account string) ([]WasteFinding, error) {
	var out []WasteFinding
	params := &godo.ListVolumeParams{ListOptions: &godo.ListOptions{PerPage: 200}}
	for {
		vols, resp, err := c.Storage.ListVolumes(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, v := range vols {
			if len(v.DropletIDs) > 0 || hasTag(v.Tags, "torqbit-ignore") {
				continue
			}
			region := ""
			if v.Region != nil {
				region = v.Region.Slug
			}
			out = append(out, doVolumeFinding(account, region, v.ID, v.Name, v.SizeGigaBytes, int(time.Since(v.CreatedAt).Hours()/24)))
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

func doVolumeFinding(account, region, id, name string, sizeGB int64, ageDays int) WasteFinding {
	cost := float64(sizeGB) * doVolumeGBMonth
	return WasteFinding{
		ID:                "do/volume/" + id,
		Provider:          ProviderDO,
		Category:          CategoryOrphanedVolume,
		Account:           account,
		Region:            region,
		ResourceType:      "Volume",
		ResourceID:        id,
		ResourceName:      name,
		Current:           fmt.Sprintf("%dGB, unattached", sizeGB),
		Recommended:       "snapshot and delete",
		Utilization:       fmt.Sprintf("unattached, %dd old", ageDays),
		Reason:            "Volume is not attached to any Droplet.",
		MonthlyCostUSD:    cost,
		MonthlySavingsUSD: cost,
		Actions: []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Snapshot the volume, then delete it",
			Command:     fmt.Sprintf("doctl compute volume snapshot %s --snapshot-name %s-torqbit-backup && doctl compute volume delete %s --force", id, shellQuote(name), id),
			Destructive: true,
		}},
	}
}

func hasTag(tags []string, t string) bool {
	for _, x := range tags {
		if x == t {
			return true
		}
	}
	return false
}
