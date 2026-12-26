package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/torqbit/torqbit/internal/config"
)

// Narrow, read-only client interfaces (mockable in tests).
type (
	ec2API interface {
		ec2.DescribeInstancesAPIClient
		ec2.DescribeVolumesAPIClient
		DescribeRegions(context.Context, *ec2.DescribeRegionsInput, ...func(*ec2.Options)) (*ec2.DescribeRegionsOutput, error)
	}
	rdsAPI interface {
		rds.DescribeDBInstancesAPIClient
	}
	cloudwatchAPI interface {
		cloudwatch.GetMetricDataAPIClient
	}
)

// AWSScanner finds idle EC2 instances, idle RDS instances and unattached EBS
// volumes. Required IAM: ec2:Describe*, rds:DescribeDBInstances,
// cloudwatch:GetMetricData, sts:GetCallerIdentity.
type AWSScanner struct {
	cfg        config.AWSAuditConfig
	lookback   int
	vmIdlePct  float64
	dbIdlePct  float64
	log        *slog.Logger
	now        func() time.Time
	newClients func(region string) (ec2API, rdsAPI, cloudwatchAPI)
}

// NewAWSScanner builds an AWS scanner from audit config.
func NewAWSScanner(a config.AuditConfig, log *slog.Logger) *AWSScanner {
	if log == nil {
		log = slog.Default()
	}
	return &AWSScanner{cfg: a.AWS, lookback: max(a.LookbackDays, 1), vmIdlePct: a.VMIdleCPUPercent, dbIdlePct: a.DBIdleCPUPercent, log: log, now: time.Now}
}

// Name implements Scanner.
func (s *AWSScanner) Name() Provider { return ProviderAWS }

// Detect implements Scanner. It looks for credential sources without making
// network calls (an IMDS probe would stall for seconds off EC2). Instance
// profiles without env configuration need `--providers aws`.
func (s *AWSScanner) Detect() (bool, string) {
	if s.cfg.Profile != "" {
		return true, "profile " + s.cfg.Profile
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_PROFILE", "AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"} {
		if os.Getenv(k) != "" {
			return true, k
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, f := range []string{"credentials", "config"} {
			if _, err := os.Stat(filepath.Join(home, ".aws", f)); err == nil {
				return true, "~/.aws/" + f
			}
		}
	}
	return false, "no AWS credentials found in environment or ~/.aws"
}

// Scan implements Scanner.
func (s *AWSScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithAppID("torqbit-auditor")}
	if s.cfg.Profile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(s.cfg.Profile))
	}
	base, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotConfigured, err)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := base.Credentials.Retrieve(cctx); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotConfigured, err)
	}
	if base.Region == "" {
		base.Region = "us-east-1"
	}
	account := ""
	if id, err := sts.NewFromConfig(base).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}); err == nil {
		account = aws.ToString(id.Account)
	}
	if s.newClients == nil {
		s.newClients = func(region string) (ec2API, rdsAPI, cloudwatchAPI) {
			c := base.Copy()
			c.Region = region
			return ec2.NewFromConfig(c), rds.NewFromConfig(c), cloudwatch.NewFromConfig(c)
		}
	}
	regions, err := s.regions(ctx, base.Region)
	if err != nil {
		return nil, err
	}

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		findings []WasteFinding
		errs     []error
		sem      = make(chan struct{}, 4)
	)
	for _, r := range regions {
		wg.Add(1)
		go func(region string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			f, err := s.scanRegion(ctx, account, region)
			mu.Lock()
			defer mu.Unlock()
			findings = append(findings, f...)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", region, err))
			}
		}(r)
	}
	wg.Wait()
	return findings, errors.Join(errs...)
}

func (s *AWSScanner) regions(ctx context.Context, def string) ([]string, error) {
	if len(s.cfg.Regions) == 0 {
		return []string{def}, nil
	}
	if len(s.cfg.Regions) == 1 && s.cfg.Regions[0] == "all" {
		e, _, _ := s.newClients(def)
		out, err := e.DescribeRegions(ctx, &ec2.DescribeRegionsInput{})
		if err != nil {
			return nil, fmt.Errorf("describe regions: %w", err)
		}
		var rs []string
		for _, r := range out.Regions {
			rs = append(rs, aws.ToString(r.RegionName))
		}
		return rs, nil
	}
	return s.cfg.Regions, nil
}

func (s *AWSScanner) scanRegion(ctx context.Context, account, region string) ([]WasteFinding, error) {
	e, r, cw := s.newClients(region)
	var out []WasteFinding
	var errs []error
	if f, err := s.scanEC2(ctx, e, cw, account, region); err != nil {
		errs = append(errs, fmt.Errorf("ec2: %w", err))
	} else {
		out = append(out, f...)
	}
	if f, err := s.scanRDS(ctx, r, cw, account, region); err != nil {
		errs = append(errs, fmt.Errorf("rds: %w", err))
	} else {
		out = append(out, f...)
	}
	if f, err := s.scanEBS(ctx, e, account, region); err != nil {
		errs = append(errs, fmt.Errorf("ebs: %w", err))
	} else {
		out = append(out, f...)
	}
	return out, errors.Join(errs...)
}

func (s *AWSScanner) scanEC2(ctx context.Context, e ec2API, cw cloudwatchAPI, account, region string) ([]WasteFinding, error) {
	type inst struct{ id, name, typ string }
	var insts []inst
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	p := ec2.NewDescribeInstancesPaginator(e, &ec2.DescribeInstancesInput{
		Filters: []ec2types.Filter{{Name: aws.String("instance-state-name"), Values: []string{"running"}}},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, res := range page.Reservations {
			for _, i := range res.Instances {
				if i.LaunchTime != nil && i.LaunchTime.After(cutoff) {
					continue // not enough history
				}
				if tagValue(i.Tags, "torqbit.io/ignore") == "true" {
					continue
				}
				insts = append(insts, inst{aws.ToString(i.InstanceId), tagValue(i.Tags, "Name"), string(i.InstanceType)})
			}
		}
	}
	if len(insts) == 0 {
		return nil, nil
	}
	ids := make([]string, len(insts))
	for i, in := range insts {
		ids[i] = in.id
	}
	stats, err := s.metricStats(ctx, cw, "AWS/EC2", "InstanceId", ids, "CPUUtilization")
	if err != nil {
		return nil, err
	}
	var out []WasteFinding
	for _, in := range insts {
		st, ok := stats[in.id]
		if !ok || st.points < s.lookback*24/2 {
			s.log.Debug("ec2 instance skipped", "instance", in.id, "type", in.typ, "reason", "not enough CPU history")
			continue
		}
		cpu := st.cpu()
		if cpu.Avg >= s.vmIdlePct {
			s.log.Debug("ec2 instance skipped", "instance", in.id, "type", in.typ, "reason", "average CPU at or above vm_idle_cpu_percent",
				"cpu_avg_pct", round1(cpu.Avg), "cpu_p95_hour_pct", round1(cpu.P95Hourly), "cpu_busiest_hour_pct", round1(cpu.MaxHourly))
			continue
		}
		steps := vmSteps(cpu)
		if steps == 0 {
			s.log.Debug("ec2 instance skipped", "instance", in.id, "type", in.typ, "reason", skipPeakCPU,
				"cpu_avg_pct", round1(cpu.Avg), "cpu_p95_hour_pct", round1(cpu.P95Hourly), "cpu_busiest_hour_pct", round1(cpu.MaxHourly))
			continue
		}
		rec, ok := DownsizeInstanceType(in.typ, steps, "nano")
		if !ok {
			continue
		}
		cur, ok1 := AWSHourlyPrice(in.typ)
		nxt, ok2 := AWSHourlyPrice(rec)
		if !ok1 || !ok2 {
			s.log.Debug("no price for instance type", "type", in.typ)
			continue
		}
		cmd := awsResizeCmd(region, in.id, rec)
		out = append(out, vmFinding(ProviderAWS, in.id, in.name, account, region, in.typ, rec, cur, nxt, cpu, s.lookback, cmd))
	}
	return out, nil
}

func (s *AWSScanner) scanRDS(ctx context.Context, r rdsAPI, cw cloudwatchAPI, account, region string) ([]WasteFinding, error) {
	type db struct {
		id, class, engine string
		multiAZ           bool
	}
	var dbs []db
	cutoff := s.now().AddDate(0, 0, -s.lookback)
	p := rds.NewDescribeDBInstancesPaginator(r, &rds.DescribeDBInstancesInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, d := range page.DBInstances {
			if aws.ToString(d.DBInstanceStatus) != "available" {
				continue
			}
			if d.InstanceCreateTime != nil && d.InstanceCreateTime.After(cutoff) {
				continue
			}
			dbs = append(dbs, db{aws.ToString(d.DBInstanceIdentifier), aws.ToString(d.DBInstanceClass), aws.ToString(d.Engine), aws.ToBool(d.MultiAZ)})
		}
	}
	if len(dbs) == 0 {
		return nil, nil
	}
	ids := make([]string, len(dbs))
	for i, d := range dbs {
		ids[i] = d.id
	}
	cpu, err := s.metricStats(ctx, cw, "AWS/RDS", "DBInstanceIdentifier", ids, "CPUUtilization")
	if err != nil {
		return nil, err
	}
	conns, err := s.metricStats(ctx, cw, "AWS/RDS", "DBInstanceIdentifier", ids, "DatabaseConnections")
	if err != nil {
		return nil, err
	}
	var out []WasteFinding
	for _, d := range dbs {
		c, okc := cpu[d.id]
		n, okn := conns[d.id]
		if !okc || !okn {
			continue
		}
		hourly, ok := AWSHourlyPrice(d.class)
		if !ok {
			s.log.Debug("no price for db class", "class", d.class)
			continue
		}
		if d.multiAZ {
			hourly *= 2
		}
		f, ok := rdsFinding(account, region, d.id, d.class, d.engine, d.multiAZ, hourly, c.avg, c.cpu().MaxHourly, n.max, s.dbIdlePct, s.lookback)
		if ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// rdsFinding applies the idle-database rules to one RDS instance.
func rdsFinding(account, region, id, class, engine string, multiAZ bool, hourly, avgCPU, maxCPU, maxConns, idlePct float64, lookback int) (WasteFinding, bool) {
	f := WasteFinding{
		ID:           "aws/rds/" + id,
		Provider:     ProviderAWS,
		Category:     CategoryDatabaseIdle,
		Account:      account,
		Region:       region,
		ResourceType: "RDSInstance",
		ResourceID:   id,
		ResourceName: fmt.Sprintf("%s (%s)", id, engine),
		Current:      class + map[bool]string{true: " multi-az"}[multiAZ],
		Utilization:  fmt.Sprintf("cpu avg %.1f%%, max conns %.0f (%dd)", avgCPU, maxConns, lookback),
		Metrics:      map[string]float64{"cpu_avg_pct": avgCPU, "cpu_max_pct": maxCPU, "connections_max": maxConns},
	}
	cost := hourly * HoursPerMonth
	f.MonthlyCostUSD = cost
	switch {
	case maxConns < 1:
		f.Recommended = "snapshot and delete"
		f.Reason = fmt.Sprintf("No client connections in %d days.", lookback)
		f.MonthlySavingsUSD = cost
		f.Actions = []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Delete with a final snapshot (restorable at any time)",
			Command: fmt.Sprintf("aws rds delete-db-instance --region %s --db-instance-identifier %s --final-db-snapshot-identifier %s-torqbit-final-%s",
				region, shellQuote(id), id, time.Now().UTC().Format("20060102")),
			Destructive: true,
		}}
	case avgCPU < idlePct && maxCPU < 40:
		rec, ok := DownsizeInstanceType(class, 1, "micro")
		if !ok {
			return f, false
		}
		nxt, ok := AWSHourlyPrice(rec)
		if !ok {
			return f, false
		}
		if multiAZ {
			nxt *= 2
		}
		f.Recommended = rec
		f.Reason = fmt.Sprintf("Average CPU %.1f%% is below %.0f%% over %d days.", avgCPU, idlePct, lookback)
		f.MonthlySavingsUSD = cost - nxt*HoursPerMonth
		f.Actions = []DownsizeAction{{
			Kind:        ActionCLI,
			Description: fmt.Sprintf("Change instance class to %s in the next maintenance window", rec),
			Command:     fmt.Sprintf("aws rds modify-db-instance --region %s --db-instance-identifier %s --db-instance-class %s --no-apply-immediately", region, shellQuote(id), rec),
		}}
	default:
		return f, false
	}
	return f, true
}

func (s *AWSScanner) scanEBS(ctx context.Context, e ec2API, account, region string) ([]WasteFinding, error) {
	var out []WasteFinding
	p := ec2.NewDescribeVolumesPaginator(e, &ec2.DescribeVolumesInput{
		Filters: []ec2types.Filter{{Name: aws.String("status"), Values: []string{"available"}}},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Volumes {
			if tagValue(v.Tags, "torqbit.io/ignore") == "true" {
				continue
			}
			size := int64(aws.ToInt32(v.Size))
			cost := ebsMonthlyCost(string(v.VolumeType), size, int64(aws.ToInt32(v.Iops)), int64(aws.ToInt32(v.Throughput)))
			age := 0
			if v.CreateTime != nil {
				age = int(s.now().Sub(*v.CreateTime).Hours() / 24)
			}
			out = append(out, ebsFinding(account, region, aws.ToString(v.VolumeId), tagValue(v.Tags, "Name"), string(v.VolumeType), size, age, cost))
		}
	}
	return out, nil
}

func ebsMonthlyCost(volType string, sizeGiB, iops, throughput int64) float64 {
	c := float64(sizeGiB) * ebsGBMonth[volType]
	switch volType {
	case "io1", "io2":
		c += float64(iops) * 0.065
	case "gp3":
		c += float64(max(iops-3000, 0))*0.005 + float64(max(throughput-125, 0))*0.04
	}
	return c
}

func ebsFinding(account, region, id, name, volType string, sizeGiB int64, ageDays int, cost float64) WasteFinding {
	return WasteFinding{
		ID:                "aws/ebs/" + id,
		Provider:          ProviderAWS,
		Category:          CategoryOrphanedVolume,
		Account:           account,
		Region:            region,
		ResourceType:      "EBSVolume",
		ResourceID:        id,
		ResourceName:      firstNonEmpty(name, id),
		Current:           fmt.Sprintf("%s %dGiB, unattached", volType, sizeGiB),
		Recommended:       "snapshot and delete",
		Utilization:       fmt.Sprintf("unattached, %dd old", ageDays),
		Reason:            "Volume is not attached to any instance; a snapshot costs ~$0.05/GB-month and keeps the data.",
		MonthlyCostUSD:    cost,
		MonthlySavingsUSD: cost,
		Actions: []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Snapshot the volume, wait for it to complete, then delete the volume",
			Command: fmt.Sprintf(`SNAP=$(aws ec2 create-snapshot --region %[1]s --volume-id %[2]s --description "torqbit backup of %[2]s" --query SnapshotId --output text) && aws ec2 wait snapshot-completed --region %[1]s --snapshot-ids "$SNAP" && aws ec2 delete-volume --region %[1]s --volume-id %[2]s`,
				region, id),
			Destructive: true,
		}},
	}
}

type metricStat struct {
	avg, max float64 // mean of hourly Averages; largest hourly Maximum
	points   int
	hourly   []float64 // hourly Averages
}

// cpu summarises a CPUUtilization stat for sizing.
func (m metricStat) cpu() VMCPU { return hourlyCPU(m.hourly, m.max) }

// metricStats fetches hourly Average and Maximum for one metric across many
// resources with batched GetMetricData calls (<=500 queries per call).
func (s *AWSScanner) metricStats(ctx context.Context, cw cloudwatchAPI, namespace, dim string, ids []string, metric string) (map[string]metricStat, error) {
	end := s.now().UTC().Truncate(time.Hour)
	start := end.AddDate(0, 0, -s.lookback)
	out := map[string]metricStat{}
	const perCall = 250 // two queries per id
	for off := 0; off < len(ids); off += perCall {
		chunk := ids[off:min(off+perCall, len(ids))]
		var queries []cwtypes.MetricDataQuery
		for i, id := range chunk {
			for _, stat := range []string{"Average", "Maximum"} {
				queries = append(queries, cwtypes.MetricDataQuery{
					Id: aws.String(fmt.Sprintf("%c%d", stat[0]+32, i)), // a0 / m0
					MetricStat: &cwtypes.MetricStat{
						Metric: &cwtypes.Metric{
							Namespace:  aws.String(namespace),
							MetricName: aws.String(metric),
							Dimensions: []cwtypes.Dimension{{Name: aws.String(dim), Value: aws.String(id)}},
						},
						Period: aws.Int32(3600),
						Stat:   aws.String(stat),
					},
				})
			}
		}
		hourly := map[string][]float64{}
		maxes := map[string]float64{}
		p := cloudwatch.NewGetMetricDataPaginator(cw, &cloudwatch.GetMetricDataInput{
			StartTime: aws.Time(start), EndTime: aws.Time(end), MetricDataQueries: queries,
		})
		for p.HasMorePages() {
			page, err := p.NextPage(ctx)
			if err != nil {
				return nil, fmt.Errorf("cloudwatch %s: %w", metric, err)
			}
			for _, r := range page.MetricDataResults {
				qid := aws.ToString(r.Id)
				for _, v := range r.Values {
					if qid[0] == 'a' {
						hourly[qid[1:]] = append(hourly[qid[1:]], v)
					} else {
						maxes[qid[1:]] = math.Max(maxes[qid[1:]], v)
					}
				}
			}
		}
		for i, id := range chunk {
			k := fmt.Sprint(i)
			h := hourly[k]
			if len(h) == 0 {
				continue
			}
			var sum float64
			for _, v := range h {
				sum += v
			}
			out[id] = metricStat{avg: sum / float64(len(h)), max: maxes[k], points: len(h), hourly: h}
		}
	}
	return out, nil
}

func tagValue(tags []ec2types.Tag, key string) string {
	for _, t := range tags {
		if aws.ToString(t.Key) == key {
			return aws.ToString(t.Value)
		}
	}
	return ""
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
