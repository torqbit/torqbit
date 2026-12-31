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

// GCPScanner collects Compute Engine VMs, Cloud SQL instances and
// unattached persistent disks. Grant roles/compute.viewer,
// roles/cloudsql.viewer and roles/monitoring.viewer.
type GCPScanner struct {
	cfg      config.GCPAuditConfig
	lookback int
	log      *slog.Logger
	now      func() time.Time
	connect  func(context.Context) (*gcpServices, error)
	services *gcpServices // set by Discover
}

type gcpServices struct {
	projects   []string
	compute    *compute.Service
	monitoring *monitoring.Service
	sql        *sqladmin.Service
}

// NewGCPScanner builds a GCP scanner.
func NewGCPScanner(a config.AuditConfig, log *slog.Logger) *GCPScanner {
	if log == nil {
		log = slog.Default()
	}
	s := &GCPScanner{cfg: a.GCP, lookback: max(a.LookbackDays, 1), log: log, now: time.Now}
	s.connect = s.defaultServices
	return s
}

// Name implements Collector.
func (s *GCPScanner) Name() Provider { return ProviderGCP }

// Detect implements Collector.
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

func (s *GCPScanner) defaultServices(ctx context.Context) (*gcpServices, error) {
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

	return &gcpServices{projects, cs, ms, ss}, nil
}

// Discover implements Collector.
func (s *GCPScanner) Discover(ctx context.Context) (*Inventory, error) {
	var err error
	if s.services, err = s.connect(ctx); err != nil {
		return nil, err
	}
	inv := &Inventory{}
	var errs []error
	for _, p := range s.services.projects {
		for _, part := range []struct {
			name string
			kind Kind
			list func(context.Context, string) ([]*Resource, error)
		}{{"compute", KindVM, s.listVMs}, {"cloudsql", KindDatabase, s.listCloudSQL}, {"disks", KindVolume, s.listDisks}} {
			rs, err := part.list(ctx, p)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s %s: %w", p, part.name, err))
				continue
			}
			inv.add(Scope{Account: p, Kind: part.kind}, rs)
		}
	}
	return inv, errors.Join(errs...)
}

// Metrics implements Collector.
func (s *GCPScanner) Metrics(ctx context.Context, rs []*Resource) error {
	vms, dbs := map[string][]*Resource{}, map[string][]*Resource{}
	for _, r := range rs {
		switch r.Kind {
		case KindVM:
			vms[r.Account] = append(vms[r.Account], r)
		case KindDatabase:
			dbs[r.Account] = append(dbs[r.Account], r)
		}
	}
	var errs []error
	for _, p := range sortedKeys(vms) {
		if err := s.measureVMs(ctx, p, vms[p]); err != nil {
			errs = append(errs, fmt.Errorf("%s compute: %w", p, err))
		}
	}
	for _, p := range sortedKeys(dbs) {
		if err := s.measureCloudSQL(ctx, p, dbs[p]); err != nil {
			errs = append(errs, fmt.Errorf("%s cloudsql: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

func (s *GCPScanner) listVMs(ctx context.Context, project string) ([]*Resource, error) {
	var out []*Resource
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	err := s.services.compute.Instances.AggregatedList(project).Filter(`status = "RUNNING"`).Pages(ctx, func(l *compute.InstanceAggregatedList) error {
		for _, scoped := range l.Items {
			for _, i := range scoped.Instances {
				if t, err := time.Parse(time.RFC3339, i.CreationTimestamp); err == nil && t.After(cutoff) {
					continue
				}
				if i.Labels["torqbit-ignore"] == "true" {
					continue
				}
				// GKE nodes are sized by their node pool.
				if _, gke := i.Labels["goog-gke-node"]; gke {
					continue
				}
				r := gcpVM(project, path.Base(i.Zone), i.Name, path.Base(i.MachineType)).setTags(i.Labels)
				r.probe, r.NoData = strconv.FormatUint(i.Id, 10), true
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

func gcpVM(project, zone, name, machineType string) *Resource {
	return &Resource{Kind: KindVM, Provider: ProviderGCP, Account: project, Region: zone, Type: "VirtualMachine", ID: name, Name: name,
		findingID: "gcp/vm/" + name, VM: &VMSpec{Size: machineType}}
}

func (s *GCPScanner) measureVMs(ctx context.Context, project string, rs []*Resource) error {
	filter := `metric.type="compute.googleapis.com/instance/cpu/utilization" AND resource.type="gce_instance"`
	avg, err := s.series(ctx, project, filter, "ALIGN_MEAN", "instance_id")
	if err != nil {
		return err
	}
	mx, err := s.series(ctx, project, filter, "ALIGN_MAX", "instance_id")
	if err != nil {
		return err
	}
	for _, r := range rs {
		id, _ := r.probe.(string)
		a, ok := avg[id]
		if !ok || len(a.hourly) < s.lookback*24/2 {
			r.Skip = skipHistory
			continue
		}
		r.setCPU(a.percentCPU(mx[id].max))
		r.NoData = false
	}
	return nil
}

func (s *GCPScanner) listCloudSQL(ctx context.Context, project string) ([]*Resource, error) {
	var out []*Resource
	err := s.services.sql.Instances.List(project).Pages(ctx, func(l *sqladmin.InstancesListResponse) error {
		for _, d := range l.Items {
			if d.State == "RUNNABLE" && d.InstanceType == "CLOUD_SQL_INSTANCE" && d.Settings != nil && d.Settings.ActivationPolicy != "NEVER" {
				r := gcpDatabase(project, d.Region, d.Name, d.DatabaseVersion, d.Settings.Tier, d.Settings.AvailabilityType == "REGIONAL").setTags(d.Settings.UserLabels)
				r.NoData = true
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

func gcpDatabase(project, region, name, version, tier string, ha bool) *Resource {
	return &Resource{Kind: KindDatabase, Provider: ProviderGCP, Account: project, Region: region, Type: "CloudSQLInstance", ID: name, Name: name,
		findingID: "gcp/cloudsql/" + name, displayName: fmt.Sprintf("%s (%s)", name, version), DB: &DBSpec{Class: tier, HA: ha, Nodes: 1}}
}

func (s *GCPScanner) measureCloudSQL(ctx context.Context, project string, rs []*Resource) error {
	cpuF := `metric.type="cloudsql.googleapis.com/database/cpu/utilization" AND resource.type="cloudsql_database"`
	cpuAvg, err := s.series(ctx, project, cpuF, "ALIGN_MEAN", "database_id")
	if err != nil {
		return err
	}
	// MySQL/SQL Server expose network/connections; PostgreSQL num_backends.
	conns := map[string]seriesStat{}
	for _, m := range []string{"cloudsql.googleapis.com/database/network/connections", "cloudsql.googleapis.com/database/postgresql/num_backends"} {
		c, err := s.series(ctx, project, fmt.Sprintf(`metric.type="%s" AND resource.type="cloudsql_database"`, m), "ALIGN_MAX", "database_id")
		if err != nil {
			s.log.Debug("cloud sql connection metric unavailable", "metric", m, "err", err)
			continue
		}
		for k, v := range c {
			conns[k] = v
		}
	}
	for _, r := range rs {
		key := project + ":" + r.ID
		if a, ok := cpuAvg[key]; ok {
			c, haveConns := conns[key]
			r.setUsage(a.avg*100, a.percentCPU(0).MaxHourly, c.max, haveConns)
		}
	}
	return nil
}

func (s *GCPScanner) listDisks(ctx context.Context, project string) ([]*Resource, error) {
	var out []*Resource
	err := s.services.compute.Disks.AggregatedList(project).Pages(ctx, func(l *compute.DiskAggregatedList) error {
		for _, scoped := range l.Items {
			for _, d := range scoped.Disks {
				zone := path.Base(d.Zone)
				if zone == "." || zone == "" {
					zone = path.Base(d.Region)
				}
				r := gcpDisk(project, zone, d.Name, path.Base(d.Type), d.SizeGb, d.LastDetachTimestamp)
				if len(d.Users) > 0 { // every disk is listed; only one without users is orphaned
					r.attachedTo(path.Base(d.Users[0]))
				}
				if d.Labels["torqbit-ignore"] == "true" {
					r.Skip = "labeled torqbit-ignore=true"
				}
				out = append(out, r.setTags(d.Labels))
			}
		}
		return nil
	})
	return out, err
}

func gcpDisk(project, zone, name, typ string, sizeGB int64, lastDetach string) *Resource {
	idle := "never attached"
	if lastDetach != "" {
		idle = "detached since " + lastDetach[:min(10, len(lastDetach))]
	}
	return &Resource{Kind: KindVolume, Provider: ProviderGCP, Account: project, Region: zone, Type: "PersistentDisk", ID: name, Name: name,
		MonthlyCostUSD: float64(sizeGB) * gcpDiskGBMonth[typ], findingID: "gcp/disk/" + name, Metrics: map[string]float64{"size_gib": float64(sizeGB), "attached": 0},
		Volume: &VolumeSpec{Size: fmt.Sprintf("%s %dGB", typ, sizeGB), Idle: idle}}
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
func (s *GCPScanner) series(ctx context.Context, project, filter, aligner, label string) (map[string]seriesStat, error) {
	end := s.now().UTC()
	start := end.AddDate(0, 0, -s.lookback)
	out := map[string]seriesStat{}
	err := s.services.monitoring.Projects.TimeSeries.List("projects/"+project).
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
