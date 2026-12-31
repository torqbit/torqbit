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

// AWSScanner collects EC2 instances, RDS instances and unattached EBS
// volumes. Required IAM: ec2:Describe*, rds:DescribeDBInstances,
// cloudwatch:GetMetricData, sts:GetCallerIdentity.
type AWSScanner struct {
	cfg        config.AWSAuditConfig
	lookback   int
	log        *slog.Logger
	now        func() time.Time
	newClients func(region string) (ec2API, rdsAPI, cloudwatchAPI)
}

// NewAWSScanner builds an AWS scanner from audit config.
func NewAWSScanner(a config.AuditConfig, log *slog.Logger) *AWSScanner {
	if log == nil {
		log = slog.Default()
	}
	return &AWSScanner{cfg: a.AWS, lookback: max(a.LookbackDays, 1), log: log, now: time.Now}
}

// Name implements Collector.
func (s *AWSScanner) Name() Provider { return ProviderAWS }

// Detect implements Collector. It looks for credential sources without making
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

// Discover implements Collector.
func (s *AWSScanner) Discover(ctx context.Context) (*Inventory, error) {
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

	inv := &Inventory{}
	var mu sync.Mutex
	err = eachRegion(regions, func(region string) error {
		e, r, _ := s.newClients(region)
		var errs []error
		for _, part := range []struct {
			name string
			kind Kind
			list func() ([]*Resource, error)
		}{
			{"ec2", KindVM, func() ([]*Resource, error) { return s.listEC2(ctx, e, account, region) }},
			{"rds", KindDatabase, func() ([]*Resource, error) { return s.listRDS(ctx, r, account, region) }},
			{"ebs", KindVolume, func() ([]*Resource, error) { return s.listEBS(ctx, e, account, region) }},
		} {
			rs, err := part.list()
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", part.name, err))
				continue
			}
			mu.Lock()
			inv.Resources = append(inv.Resources, rs...)
			if account != "" {
				inv.Scopes = append(inv.Scopes, Scope{Account: account, Region: region, Kind: part.kind})
			}
			mu.Unlock()
		}
		return errors.Join(errs...)
	})
	return inv, err
}

// eachRegion runs fn for up to four regions at a time.
func eachRegion(regions []string, fn func(string) error) error {
	var (
		wg   sync.WaitGroup
		sem  = make(chan struct{}, 4)
		errs = make([]error, len(regions))
	)
	for i, r := range regions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := fn(r); err != nil {
				errs[i] = fmt.Errorf("%s: %w", r, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Metrics implements Collector.
func (s *AWSScanner) Metrics(ctx context.Context, rs []*Resource) error {
	vms, dbs := map[string][]*Resource{}, map[string][]*Resource{}
	regions := map[string]bool{}
	for _, r := range rs {
		switch r.Kind {
		case KindVM:
			vms[r.Region] = append(vms[r.Region], r)
		case KindDatabase:
			dbs[r.Region] = append(dbs[r.Region], r)
		default:
			continue
		}
		regions[r.Region] = true
	}
	return eachRegion(sortedKeys(regions), func(region string) error {
		_, _, cw := s.newClients(region)
		var errs []error
		if err := s.measureEC2(ctx, cw, vms[region]); err != nil {
			errs = append(errs, fmt.Errorf("ec2: %w", err))
		}
		if err := s.measureRDS(ctx, cw, dbs[region]); err != nil {
			errs = append(errs, fmt.Errorf("rds: %w", err))
		}
		return errors.Join(errs...)
	})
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

func (s *AWSScanner) listEC2(ctx context.Context, e ec2API, account, region string) ([]*Resource, error) {
	var out []*Resource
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
				r := awsVM(account, region, aws.ToString(i.InstanceId), tagValue(i.Tags, "Name"), string(i.InstanceType)).setTags(ec2Tags(i.Tags))
				r.NoData = true
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func awsVM(account, region, id, name, typ string) *Resource {
	return &Resource{Kind: KindVM, Provider: ProviderAWS, Account: account, Region: region, Type: "VirtualMachine", ID: id, Name: name,
		findingID: "aws/vm/" + id, VM: &VMSpec{Size: typ}}
}

func (s *AWSScanner) measureEC2(ctx context.Context, cw cloudwatchAPI, rs []*Resource) error {
	stats, err := s.metricStats(ctx, cw, "AWS/EC2", "InstanceId", resourceIDs(rs), "CPUUtilization")
	if err != nil {
		return err
	}
	for _, r := range rs {
		st, ok := stats[r.ID]
		if !ok || st.points < s.lookback*24/2 {
			r.Skip = skipHistory
			continue
		}
		r.setCPU(st.cpu())
		r.NoData = false
	}
	return nil
}

func resourceIDs(rs []*Resource) []string {
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.ID
	}
	return ids
}

func (s *AWSScanner) listRDS(ctx context.Context, r rdsAPI, account, region string) ([]*Resource, error) {
	var out []*Resource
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
			tags := map[string]string{}
			for _, t := range d.TagList {
				tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
			}
			db := awsDatabase(account, region, aws.ToString(d.DBInstanceIdentifier), aws.ToString(d.DBInstanceClass), aws.ToString(d.Engine), aws.ToBool(d.MultiAZ)).setTags(tags)
			db.NoData = true
			out = append(out, db)
		}
	}
	return out, nil
}

func awsDatabase(account, region, id, class, engine string, multiAZ bool) *Resource {
	return &Resource{Kind: KindDatabase, Provider: ProviderAWS, Account: account, Region: region, Type: "RDSInstance", ID: id, Name: id,
		findingID: "aws/rds/" + id, displayName: fmt.Sprintf("%s (%s)", id, engine), DB: &DBSpec{Class: class, HA: multiAZ, Nodes: 1}}
}

func (s *AWSScanner) measureRDS(ctx context.Context, cw cloudwatchAPI, rs []*Resource) error {
	ids := resourceIDs(rs)
	cpu, err := s.metricStats(ctx, cw, "AWS/RDS", "DBInstanceIdentifier", ids, "CPUUtilization")
	if err != nil {
		return err
	}
	conns, err := s.metricStats(ctx, cw, "AWS/RDS", "DBInstanceIdentifier", ids, "DatabaseConnections")
	if err != nil {
		return err
	}
	for _, r := range rs {
		c, okc := cpu[r.ID]
		n, okn := conns[r.ID]
		if okc && okn {
			r.setUsage(c.avg, c.cpu().MaxHourly, n.max, true)
		}
	}
	return nil
}

func (s *AWSScanner) listEBS(ctx context.Context, e ec2API, account, region string) ([]*Resource, error) {
	var out []*Resource
	// Every volume is listed; only an available one is unattached.
	p := ec2.NewDescribeVolumesPaginator(e, &ec2.DescribeVolumesInput{
		Filters: []ec2types.Filter{{Name: aws.String("status"), Values: []string{"available", "in-use"}}},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Volumes {
			size := int64(aws.ToInt32(v.Size))
			cost := ebsMonthlyCost(string(v.VolumeType), size, int64(aws.ToInt32(v.Iops)), int64(aws.ToInt32(v.Throughput)))
			age := 0
			if v.CreateTime != nil {
				age = int(s.now().Sub(*v.CreateTime).Hours() / 24)
			}
			r := awsVolume(account, region, aws.ToString(v.VolumeId), tagValue(v.Tags, "Name"), string(v.VolumeType), size, age, cost)
			if v.State == ec2types.VolumeStateInUse || len(v.Attachments) > 0 {
				instance := "an instance"
				if len(v.Attachments) > 0 && v.Attachments[0].InstanceId != nil {
					instance = *v.Attachments[0].InstanceId
				}
				r.attachedTo(instance)
			}
			if tagValue(v.Tags, "torqbit.io/ignore") == "true" {
				r.Skip = "tagged torqbit.io/ignore=true"
			}
			out = append(out, r.setTags(ec2Tags(v.Tags)))
		}
	}
	return out, nil
}

func awsVolume(account, region, id, name, volType string, sizeGiB int64, ageDays int, cost float64) *Resource {
	return &Resource{Kind: KindVolume, Provider: ProviderAWS, Account: account, Region: region, Type: "EBSVolume", ID: id, Name: firstNonEmpty(name, id),
		MonthlyCostUSD: cost, findingID: "aws/ebs/" + id, Metrics: map[string]float64{"size_gib": float64(sizeGiB), "attached": 0},
		Volume: &VolumeSpec{Size: fmt.Sprintf("%s %dGiB", volType, sizeGiB), Idle: fmt.Sprintf("unattached, %dd old", ageDays)}}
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

func ec2Tags(tags []ec2types.Tag) map[string]string {
	out := make(map[string]string, len(tags))
	for _, t := range tags {
		out[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return out
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
