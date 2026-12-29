package audit

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Cloud sizes and list prices, and CPU statistics.

// sizeLadder orders AWS-style size suffixes from smallest to largest, with a
// relative cost factor (large = 1).
var sizeLadder = []struct {
	name   string
	factor float64
}{
	{"nano", 0.0625}, {"micro", 0.125}, {"small", 0.25}, {"medium", 0.5}, {"large", 1},
	{"xlarge", 2}, {"2xlarge", 4}, {"4xlarge", 8}, {"8xlarge", 16}, {"12xlarge", 24},
	{"16xlarge", 32}, {"24xlarge", 48},
}

// awsLargeHourly is the us-east-1 Linux on-demand hourly price of the
// ".large" size per family. Other sizes scale linearly, which matches AWS
// list pricing within a family.
var awsLargeHourly = map[string]float64{
	"t3": 0.0832, "t3a": 0.0752, "t4g": 0.0672,
	"m5": 0.096, "m5a": 0.086, "m6i": 0.096, "m6a": 0.0864, "m6g": 0.077, "m7i": 0.1008, "m7g": 0.0816,
	"c5": 0.085, "c6i": 0.085, "c6a": 0.0765, "c6g": 0.068, "c7i": 0.08925, "c7g": 0.0725,
	"r5": 0.126, "r6i": 0.126, "r6a": 0.1134, "r6g": 0.1008, "r7i": 0.1323, "r7g": 0.1071,
}

// awsRDSLargeHourly is the single-AZ hourly price of db.<family>.large.
var awsRDSLargeHourly = map[string]float64{
	"t3": 0.136, "t4g": 0.129, "m5": 0.171, "m6i": 0.171, "m6g": 0.152, "m7g": 0.168,
	"r5": 0.25, "r6i": 0.25, "r6g": 0.225, "r7g": 0.239,
}

// splitInstanceType splits "m5.2xlarge" into ("m5", "2xlarge").
func splitInstanceType(t string) (family, size string, ok bool) {
	t = strings.TrimPrefix(t, "db.")
	family, size, ok = strings.Cut(t, ".")
	return family, size, ok
}

func sizeIndex(size string) int {
	for i, s := range sizeLadder {
		if s.name == size {
			return i
		}
	}
	return -1
}

// DownsizeInstanceType returns the instance type `steps` sizes smaller in the
// same family, never below `floor` (e.g. "small"). ok is false if no smaller
// size exists.
func DownsizeInstanceType(t string, steps int, floor string) (string, bool) {
	prefix := ""
	if strings.HasPrefix(t, "db.") {
		prefix = "db."
	}
	family, size, ok := splitInstanceType(t)
	if !ok {
		return "", false
	}
	i := sizeIndex(size)
	if i <= 0 {
		return "", false
	}
	minIdx := max(sizeIndex(floor), 0)
	j := max(i-steps, minIdx)
	// Burstable families have no "medium" gaps but non-burstable ones start at large.
	if !strings.HasPrefix(family, "t") {
		j = max(j, sizeIndex("large"))
	}
	if j >= i {
		return "", false
	}
	return prefix + family + "." + sizeLadder[j].name, true
}

// AWSHourlyPrice estimates the on-demand price of an EC2 or RDS type.
func AWSHourlyPrice(t string) (float64, bool) {
	table := awsLargeHourly
	if strings.HasPrefix(t, "db.") {
		table = awsRDSLargeHourly
	}
	family, size, ok := splitInstanceType(t)
	if !ok {
		return 0, false
	}
	base, ok := table[family]
	i := sizeIndex(size)
	if !ok || i < 0 {
		return 0, false
	}
	return base * sizeLadder[i].factor, true
}

// ebsGBMonth is the us-east-1 per-GiB-month price by EBS volume type.
var ebsGBMonth = map[string]float64{
	"gp2": 0.10, "gp3": 0.08, "io1": 0.125, "io2": 0.125, "st1": 0.045, "sc1": 0.015, "standard": 0.05,
}

// gcpVCPUHour and gcpGiBHour are approximate us-central1 on-demand rates.
var gcpMachineRates = map[string]struct{ vcpu, gib float64 }{
	"e2":  {0.021811, 0.002923},
	"n1":  {0.031611, 0.004237},
	"n2":  {0.031611, 0.004237},
	"n2d": {0.027502, 0.003686},
	"c2":  {0.03398, 0.00455},
	"t2d": {0.027502, 0.003686},
	"c3":  {0.03465, 0.00464},
	"n4":  {0.033, 0.0044},
}

// gcpMemPerVCPU is GiB per vCPU by machine class.
var gcpMemPerVCPU = map[string]float64{"standard": 4, "highmem": 8, "highcpu": 1}

// ParseGCPMachineType parses "n2-standard-8" into family, class and vCPUs.
func ParseGCPMachineType(mt string) (family, class string, vcpus int, ok bool) {
	parts := strings.Split(mt, "-")
	if len(parts) != 3 {
		return "", "", 0, false
	}
	if _, err := fmt.Sscanf(parts[2], "%d", &vcpus); err != nil || vcpus <= 0 {
		return "", "", 0, false
	}
	if _, known := gcpMemPerVCPU[parts[1]]; !known {
		return "", "", 0, false
	}
	return parts[0], parts[1], vcpus, true
}

// GCPHourlyPrice estimates the on-demand hourly price of a machine type.
func GCPHourlyPrice(mt string) (float64, bool) {
	family, class, vcpus, ok := ParseGCPMachineType(mt)
	if !ok {
		return 0, false
	}
	r, ok := gcpMachineRates[family]
	if !ok {
		return 0, false
	}
	return float64(vcpus)*r.vcpu + float64(vcpus)*gcpMemPerVCPU[class]*r.gib, true
}

// DownsizeGCPMachineType halves the vCPU count (minimum 2).
func DownsizeGCPMachineType(mt string) (string, bool) {
	family, class, vcpus, ok := ParseGCPMachineType(mt)
	if !ok || vcpus <= 2 {
		return "", false
	}
	return fmt.Sprintf("%s-%s-%d", family, class, vcpus/2), true
}

// gcpDiskGBMonth is the per-GB-month price by persistent disk type.
var gcpDiskGBMonth = map[string]float64{
	"pd-standard": 0.04, "pd-balanced": 0.10, "pd-ssd": 0.17, "pd-extreme": 0.125,
	"hyperdisk-balanced": 0.08, "hyperdisk-throughput": 0.05,
}

// Cloud SQL per-vCPU and per-GiB hourly rates (Enterprise edition).
const (
	cloudSQLVCPUHour = 0.0413
	cloudSQLGiBHour  = 0.007
)

// ParseCloudSQLTier returns vCPUs and memory for db-custom-N-M and
// db-n1-standard-N / db-n1-highmem-N tiers.
func ParseCloudSQLTier(tier string) (vcpus int, memMiB int, ok bool) {
	if _, err := fmt.Sscanf(tier, "db-custom-%d-%d", &vcpus, &memMiB); err == nil {
		return vcpus, memMiB, true
	}
	for class, gib := range map[string]float64{"standard": 3.75, "highmem": 6.5} {
		if _, err := fmt.Sscanf(tier, "db-n1-"+class+"-%d", &vcpus); err == nil {
			return vcpus, int(float64(vcpus) * gib * 1024), true
		}
	}
	return 0, 0, false
}

// CloudSQLHourlyPrice estimates a tier's hourly price.
func CloudSQLHourlyPrice(tier string, ha bool) (float64, bool) {
	v, m, ok := ParseCloudSQLTier(tier)
	if !ok {
		return 0, false
	}
	p := float64(v)*cloudSQLVCPUHour + float64(m)/1024*cloudSQLGiBHour
	if ha {
		p *= 2
	}
	return p, true
}

// DownsizeCloudSQLTier halves vCPUs and memory, as a custom tier.
func DownsizeCloudSQLTier(tier string) (string, bool) {
	v, m, ok := ParseCloudSQLTier(tier)
	if !ok || v < 2 {
		return "", false
	}
	nv := v / 2
	// Custom tiers need memory as a multiple of 256 MiB, 0.9–6.5 GiB per vCPU.
	nm := (m / 2 / 256) * 256
	nm = max(nm, int(float64(nv)*0.9*1024+255)/256*256)
	return fmt.Sprintf("db-custom-%d-%d", nv, nm), true
}

// doVolumeGBMonth is the DigitalOcean block storage price.
const doVolumeGBMonth = 0.10

// VMCPU summarises a VM's CPU utilization (percent) over the lookback window,
// computed from hourly averages.
type VMCPU struct {
	Avg       float64 // mean of the hourly averages
	P95Hourly float64 // 95th percentile of the hourly averages
	MaxHourly float64 // busiest hourly average
	Max1m     float64 // busiest raw sample (minute or so); shown, not used for sizing
	Hours     int     // hourly data points
}

// hourlyCPU builds a VMCPU from hourly average utilization values.
func hourlyCPU(hourly []float64, maxSample float64) VMCPU {
	if len(hourly) == 0 {
		return VMCPU{}
	}
	sorted := slices.Clone(hourly)
	slices.Sort(sorted)
	var sum float64
	for _, v := range sorted {
		sum += v
	}
	return VMCPU{
		Avg:       sum / float64(len(sorted)),
		P95Hourly: percentile(sorted, 0.95),
		MaxHourly: sorted[len(sorted)-1],
		Max1m:     max(maxSample, sorted[len(sorted)-1]),
		Hours:     len(sorted),
	}
}

// percentile returns the nearest-rank percentile of sorted values.
func percentile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}
