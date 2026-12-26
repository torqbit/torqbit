package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"cloud.google.com/go/compute/metadata"
	"golang.org/x/oauth2/google"
	compute "google.golang.org/api/compute/v1"
	monitoring "google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"
	sqladmin "google.golang.org/api/sqladmin/v1"

	"github.com/torqbit/torqbit/internal/config"
)

// Read-only OAuth scopes.
var gcpScopes = []string{
	compute.ComputeReadonlyScope,
	monitoring.MonitoringReadScope,
	sqladmin.SqlserviceAdminScope, // Cloud SQL has no read-only scope; grant roles/cloudsql.viewer
}

// GCPScanner finds idle Compute Engine VMs, idle Cloud SQL instances and
// unattached persistent disks. Grant roles/compute.viewer,
// roles/cloudsql.viewer and roles/monitoring.viewer.
type GCPScanner struct {
	cfg       config.GCPAuditConfig
	lookback  int
	vmIdlePct float64
	dbIdlePct float64
	log       *slog.Logger
	now       func() time.Time
}

// NewGCPScanner builds a GCP scanner.
func NewGCPScanner(a config.AuditConfig, log *slog.Logger) *GCPScanner {
	if log == nil {
		log = slog.Default()
	}
	return &GCPScanner{cfg: a.GCP, lookback: max(a.LookbackDays, 1), vmIdlePct: a.VMIdleCPUPercent, dbIdlePct: a.DBIdleCPUPercent, log: log, now: time.Now}
}

// Name implements Scanner.
func (s *GCPScanner) Name() Provider { return ProviderGCP }

// Detect implements Scanner.
func (s *GCPScanner) Detect() (bool, string) {
	if v := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); v != "" {
		return true, "GOOGLE_APPLICATION_CREDENTIALS"
	}
	if dir, err := os.UserConfigDir(); err == nil {
		for _, p := range []string{
			filepath.Join(dir, "gcloud", "application_default_credentials.json"),
			filepath.Join(os.Getenv("HOME"), ".config", "gcloud", "application_default_credentials.json"),
		} {
			if _, err := os.Stat(p); err == nil {
				return true, "application default credentials"
			}
		}
	}
	// On GKE with Workload Identity the metadata server provides tokens.
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" && metadata.OnGCE() {
		return true, "GCE metadata server"
	}
	return false, "no Google application default credentials found"
}

// Scan implements Scanner.
func (s *GCPScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	creds, err := google.FindDefaultCredentials(ctx, gcpScopes...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotConfigured, err)
	}
	projects := s.cfg.Projects
	if len(projects) == 0 {
		p := firstNonEmpty(creds.ProjectID, os.Getenv("GOOGLE_CLOUD_PROJECT"), os.Getenv("CLOUDSDK_CORE_PROJECT"))
		if p == "" {
			return nil, errors.New("no GCP project: set audit.gcp.projects or GOOGLE_CLOUD_PROJECT")
		}
		projects = []string{p}
	}
	opts := []option.ClientOption{option.WithCredentials(creds), option.WithUserAgent("torqbit-auditor")}
	cs, err := compute.NewService(ctx, opts...)
	if err != nil {
		return nil, err
	}
	ms, err := monitoring.NewService(ctx, opts...)
	if err != nil {
		return nil, err
	}
	ss, err := sqladmin.NewService(ctx, opts...)
	if err != nil {
		return nil, err
	}

	var out []WasteFinding
	var errs []error
	for _, p := range projects {
		if f, err := s.scanCompute(ctx, cs, ms, p); err != nil {
			errs = append(errs, fmt.Errorf("%s compute: %w", p, err))
		} else {
			out = append(out, f...)
		}
		if f, err := s.scanCloudSQL(ctx, ss, ms, p); err != nil {
			errs = append(errs, fmt.Errorf("%s cloudsql: %w", p, err))
		} else {
			out = append(out, f...)
		}
		if f, err := s.scanDisks(ctx, cs, p); err != nil {
			errs = append(errs, fmt.Errorf("%s disks: %w", p, err))
		} else {
			out = append(out, f...)
		}
	}
	return out, errors.Join(errs...)
}

func (s *GCPScanner) scanCompute(ctx context.Context, cs *compute.Service, ms *monitoring.Service, project string) ([]WasteFinding, error) {
	type vm struct{ id, name, zone, mt string }
	var vms []vm
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	err := cs.Instances.AggregatedList(project).Filter(`status = "RUNNING"`).Pages(ctx, func(l *compute.InstanceAggregatedList) error {
		for _, scoped := range l.Items {
			for _, i := range scoped.Instances {
				if t, err := time.Parse(time.RFC3339, i.CreationTimestamp); err == nil && t.After(cutoff) {
					continue
				}
				if i.Labels["torqbit-ignore"] == "true" {
					continue
				}
				// GKE nodes are handled by the Kubernetes scanner.
				if _, gke := i.Labels["goog-gke-node"]; gke {
					continue
				}
				vms = append(vms, vm{strconv.FormatUint(i.Id, 10), i.Name, path.Base(i.Zone), path.Base(i.MachineType)})
			}
		}
		return nil
	})
	if err != nil || len(vms) == 0 {
		return nil, err
	}
	filter := `metric.type="compute.googleapis.com/instance/cpu/utilization" AND resource.type="gce_instance"`
	avg, err := s.series(ctx, ms, project, filter, "ALIGN_MEAN", "instance_id")
	if err != nil {
		return nil, err
	}
	mx, err := s.series(ctx, ms, project, filter, "ALIGN_MAX", "instance_id")
	if err != nil {
		return nil, err
	}
	var out []WasteFinding
	for _, v := range vms {
		a, ok := avg[v.id]
		if !ok || len(a.hourly) < s.lookback*24/2 {
			s.log.Debug("gce instance skipped", "instance", v.name, "machine_type", v.mt, "reason", "not enough CPU history")
			continue
		}
		cpu := a.percentCPU(mx[v.id].max)
		if cpu.Avg >= s.vmIdlePct || vmSteps(cpu) == 0 {
			reason := skipPeakCPU
			if cpu.Avg >= s.vmIdlePct {
				reason = "average CPU at or above vm_idle_cpu_percent"
			}
			s.log.Debug("gce instance skipped", "instance", v.name, "machine_type", v.mt, "reason", reason,
				"cpu_avg_pct", round1(cpu.Avg), "cpu_p95_hour_pct", round1(cpu.P95Hourly), "cpu_busiest_hour_pct", round1(cpu.MaxHourly))
			continue
		}
		rec, ok := DownsizeGCPMachineType(v.mt)
		if !ok {
			continue
		}
		cur, ok1 := GCPHourlyPrice(v.mt)
		nxt, ok2 := GCPHourlyPrice(rec)
		if !ok1 || !ok2 {
			continue
		}
		cmd := gcpResizeCmd(project, v.zone, v.name, rec)
		out = append(out, vmFinding(ProviderGCP, v.name, v.name, project, v.zone, v.mt, rec, cur, nxt, cpu, s.lookback, cmd))
	}
	return out, nil
}

func (s *GCPScanner) scanCloudSQL(ctx context.Context, ss *sqladmin.Service, ms *monitoring.Service, project string) ([]WasteFinding, error) {
	var dbs []*sqladmin.DatabaseInstance
	err := ss.Instances.List(project).Pages(ctx, func(l *sqladmin.InstancesListResponse) error {
		for _, d := range l.Items {
			if d.State == "RUNNABLE" && d.InstanceType == "CLOUD_SQL_INSTANCE" && d.Settings != nil && d.Settings.ActivationPolicy != "NEVER" {
				dbs = append(dbs, d)
			}
		}
		return nil
	})
	if err != nil || len(dbs) == 0 {
		return nil, err
	}
	cpuF := `metric.type="cloudsql.googleapis.com/database/cpu/utilization" AND resource.type="cloudsql_database"`
	cpuAvg, err := s.series(ctx, ms, project, cpuF, "ALIGN_MEAN", "database_id")
	if err != nil {
		return nil, err
	}
	// MySQL/SQL Server expose network/connections; PostgreSQL num_backends.
	conns := map[string]seriesStat{}
	for _, m := range []string{"cloudsql.googleapis.com/database/network/connections", "cloudsql.googleapis.com/database/postgresql/num_backends"} {
		c, err := s.series(ctx, ms, project, fmt.Sprintf(`metric.type="%s" AND resource.type="cloudsql_database"`, m), "ALIGN_MAX", "database_id")
		if err != nil {
			s.log.Debug("cloud sql connection metric unavailable", "metric", m, "err", err)
			continue
		}
		for k, v := range c {
			conns[k] = v
		}
	}
	var out []WasteFinding
	for _, d := range dbs {
		key := project + ":" + d.Name
		a, ok := cpuAvg[key]
		if !ok {
			continue
		}
		ha := d.Settings.AvailabilityType == "REGIONAL"
		hourly, ok := CloudSQLHourlyPrice(d.Settings.Tier, ha)
		if !ok {
			continue
		}
		c, haveConns := conns[key]
		f, ok := cloudSQLFinding(project, d.Region, d.Name, d.DatabaseVersion, d.Settings.Tier, ha, hourly,
			a.avg*100, a.percentCPU(0).MaxHourly, c.max, haveConns, s.dbIdlePct, s.lookback)
		if ok {
			out = append(out, f)
		}
	}
	return out, nil
}

func cloudSQLFinding(project, region, name, version, tier string, ha bool, hourly, avgCPU, maxCPU, maxConns float64, haveConns bool, idlePct float64, lookback int) (WasteFinding, bool) {
	cost := hourly * HoursPerMonth
	f := WasteFinding{
		ID:             "gcp/cloudsql/" + name,
		Provider:       ProviderGCP,
		Category:       CategoryDatabaseIdle,
		Account:        project,
		Region:         region,
		ResourceType:   "CloudSQLInstance",
		ResourceID:     name,
		ResourceName:   fmt.Sprintf("%s (%s)", name, version),
		Current:        tier + map[bool]string{true: " HA"}[ha],
		Utilization:    fmt.Sprintf("cpu avg %.1f%%, max conns %.0f (%dd)", avgCPU, maxConns, lookback),
		MonthlyCostUSD: cost,
		Metrics:        map[string]float64{"cpu_avg_pct": avgCPU, "cpu_max_pct": maxCPU, "connections_max": maxConns},
	}
	switch {
	case haveConns && maxConns < 1:
		f.Recommended = "stop (activation-policy NEVER)"
		f.Reason = fmt.Sprintf("No client connections in %d days. Stopped instances bill only for storage.", lookback)
		f.MonthlySavingsUSD = cost
		f.Actions = []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Stop the instance; restart any time with --activation-policy=ALWAYS",
			Command:     fmt.Sprintf("gcloud sql instances patch %s --project %s --activation-policy=NEVER", shellQuote(name), project),
		}}
	case avgCPU < idlePct && maxCPU < 40:
		rec, ok := DownsizeCloudSQLTier(tier)
		if !ok {
			return f, false
		}
		nxt, _ := CloudSQLHourlyPrice(rec, ha)
		f.Recommended = rec
		f.Reason = fmt.Sprintf("Average CPU %.1f%% is below %.0f%% over %d days. Tier changes restart the instance.", avgCPU, idlePct, lookback)
		f.MonthlySavingsUSD = cost - nxt*HoursPerMonth
		f.Actions = []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Change the machine tier (causes a short restart)",
			Command:     fmt.Sprintf("gcloud sql instances patch %s --project %s --tier=%s", shellQuote(name), project, rec),
		}}
	default:
		return f, false
	}
	return f, true
}

func (s *GCPScanner) scanDisks(ctx context.Context, cs *compute.Service, project string) ([]WasteFinding, error) {
	var out []WasteFinding
	err := cs.Disks.AggregatedList(project).Pages(ctx, func(l *compute.DiskAggregatedList) error {
		for _, scoped := range l.Items {
			for _, d := range scoped.Disks {
				if len(d.Users) > 0 || d.Labels["torqbit-ignore"] == "true" {
					continue
				}
				typ := path.Base(d.Type)
				cost := float64(d.SizeGb) * gcpDiskGBMonth[typ]
				zone := path.Base(d.Zone)
				if zone == "." || zone == "" {
					zone = path.Base(d.Region)
				}
				out = append(out, gcpDiskFinding(project, zone, d.Name, typ, d.SizeGb, d.LastDetachTimestamp, cost))
			}
		}
		return nil
	})
	return out, err
}

func gcpDiskFinding(project, zone, name, typ string, sizeGB int64, lastDetach string, cost float64) WasteFinding {
	util := "never attached"
	if lastDetach != "" {
		util = "detached since " + lastDetach[:min(10, len(lastDetach))]
	}
	return WasteFinding{
		ID:                "gcp/disk/" + name,
		Provider:          ProviderGCP,
		Category:          CategoryOrphanedVolume,
		Account:           project,
		Region:            zone,
		ResourceType:      "PersistentDisk",
		ResourceID:        name,
		ResourceName:      name,
		Current:           fmt.Sprintf("%s %dGB, unattached", typ, sizeGB),
		Recommended:       "snapshot and delete",
		Utilization:       util,
		Reason:            "Disk has no attached VM; a snapshot is far cheaper and keeps the data.",
		MonthlyCostUSD:    cost,
		MonthlySavingsUSD: cost,
		Actions: []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Snapshot the disk, then delete it",
			Command: fmt.Sprintf("gcloud compute snapshots create %[1]s-torqbit-backup --project %[2]s --source-disk %[1]s --source-disk-zone %[3]s && gcloud compute disks delete %[1]s --project %[2]s --zone %[3]s --quiet",
				shellQuote(name), project, zone),
			Destructive: true,
		}},
	}
}

type seriesStat struct {
	avg, max float64
	hourly   []float64 // aligned hourly values
}

// percentCPU summarises a 0-1 utilization series as percentages.
// maxSample is the ALIGN_MAX maximum (0-1), shown but not used for sizing.
func (st seriesStat) percentCPU(maxSample float64) VMCPU {
	pct := make([]float64, len(st.hourly))
	for i, v := range st.hourly {
		pct[i] = v * 100
	}
	return hourlyCPU(pct, maxSample*100)
}

// series lists hourly-aligned time series and reduces each to average and
// maximum across points, keyed by a resource or metric label.
func (s *GCPScanner) series(ctx context.Context, ms *monitoring.Service, project, filter, aligner, label string) (map[string]seriesStat, error) {
	end := s.now().UTC()
	start := end.AddDate(0, 0, -s.lookback)
	out := map[string]seriesStat{}
	err := ms.Projects.TimeSeries.List("projects/"+project).
		Filter(filter).
		IntervalStartTime(start.Format(time.RFC3339)).
		IntervalEndTime(end.Format(time.RFC3339)).
		AggregationAlignmentPeriod("3600s").
		AggregationPerSeriesAligner(aligner).
		Pages(ctx, func(r *monitoring.ListTimeSeriesResponse) error {
			for _, ts := range r.TimeSeries {
				key := ""
				if ts.Resource != nil {
					key = ts.Resource.Labels[label]
				}
				if key == "" {
					continue
				}
				var sum, mx float64
				var vals []float64
				n := 0
				for _, p := range ts.Points {
					if p.Value == nil {
						continue
					}
					var v float64
					switch {
					case p.Value.DoubleValue != nil:
						v = *p.Value.DoubleValue
					case p.Value.Int64Value != nil:
						v = float64(*p.Value.Int64Value)
					default:
						continue
					}
					sum += v
					mx = math.Max(mx, v)
					vals = append(vals, v)
					n++
				}
				if n == 0 {
					continue
				}
				// Several series per key (rare): keep the busiest one's hourly values.
				prev, seen := out[key]
				cur := seriesStat{avg: sum / float64(n), max: mx, hourly: vals}
				if seen && prev.avg >= cur.avg {
					cur.avg, cur.hourly = prev.avg, prev.hourly
				}
				cur.max = math.Max(prev.max, mx)
				out[key] = cur
			}
			return nil
		})
	return out, err
}
