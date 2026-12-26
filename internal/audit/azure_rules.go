package audit

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Azure sizing, pricing and finding rules. They are kept free of SDK types
// so the live scanner, the demo dataset and the tests share them.

// azureSizeRE matches Standard_<family><vCPUs><features>[_v<n>], e.g.
// Standard_D8s_v5, Standard_E16ads_v5, Standard_B2ms, Standard_D4ds_v4.
// Constrained-vCPU sizes (Standard_E8-4s_v5) and GPU sizes are not matched.
var azureSizeRE = regexp.MustCompile(`^Standard_([A-Z]+)(\d+)([a-z]*)(_v\d+)?$`)

// AzureSize is a parsed VM / flexible server SKU name.
type AzureSize struct {
	Family   string // D, E, F, B ...
	VCPUs    int
	Features string // s, ds, as, ads, ms, ps ...
	Version  string // _v5
}

func (s AzureSize) String() string {
	return fmt.Sprintf("Standard_%s%d%s%s", s.Family, s.VCPUs, s.Features, s.Version)
}

// ParseAzureSize parses a size name.
func ParseAzureSize(name string) (AzureSize, bool) {
	m := azureSizeRE.FindStringSubmatch(name)
	if m == nil {
		return AzureSize{}, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n <= 0 {
		return AzureSize{}, false
	}
	return AzureSize{Family: m[1], VCPUs: n, Features: m[3], Version: m[4]}, true
}

// Skip reasons for VMs and SKUs that get no downsizing recommendation. They
// are logged so an audit can explain every resource it did not flag.
const (
	skipUnknownSize = "size name not recognised or not priced"
	skipSmallest    = "already the smallest size Torqbit recommends in its series"
	skipNotHalvable = "vCPU count is not a power of two, so there is no size with half the vCPUs"
	skipPeakCPU     = "busy hours: 95th-percentile hour is 30% CPU or more, or the busiest hour is 50% or more"
)

// azureLegacySize describes a Dv2 / DSv2 size. Their names number the size
// within the series ("DS12" = 4 vCPU, 28 GiB), not the vCPU count, so they
// cannot be parsed like newer sizes.
type azureLegacySize struct {
	vcpus  int
	hourly float64 // East US Linux pay-as-you-go, approximate
	next   string  // next smaller size in the same chain, "" at the floor
}

var azureLegacySizes = func() map[string]azureLegacySize {
	out := map[string]azureLegacySize{}
	// General purpose (3.5 GiB per vCPU) and memory optimised (7 GiB per vCPU)
	// chains; D1_v2 (1 vCPU) exists but is below the 2-vCPU floor.
	chains := [][]struct {
		n, vcpus int
		hourly   float64
	}{
		{{2, 2, 0.114}, {3, 4, 0.229}, {4, 8, 0.458}, {5, 16, 0.916}},
		{{11, 2, 0.148}, {12, 4, 0.296}, {13, 8, 0.593}, {14, 16, 1.186}, {15, 20, 1.482}},
	}
	for _, prefix := range []string{"D", "DS"} {
		for _, chain := range chains {
			for i, sz := range chain {
				next := ""
				if i > 0 {
					next = fmt.Sprintf("Standard_%s%d_v2", prefix, chain[i-1].n)
				}
				out[fmt.Sprintf("Standard_%s%d_v2", prefix, sz.n)] = azureLegacySize{sz.vcpus, sz.hourly, next}
			}
		}
	}
	return out
}()

// azureVMFloor is the smallest vCPU count Torqbit recommends for a size.
// Only the original B-series has 1-vCPU sizes (B1ls, B1s, B1ms); B-series v2
// (Bsv2, Basv2, Bpsv2) starts at 2 vCPUs.
func azureVMFloor(s AzureSize) int {
	if s.Family == "B" && s.Version == "" {
		return 1
	}
	return 2
}

// azureDownsize steps a size down `steps` times within its series. Newer
// sizes halve their vCPU count each step. It returns the recommendation, or
// "" and the reason there is none.
func azureDownsize(name string, steps int) (string, string) {
	if l, ok := azureLegacySizes[name]; ok {
		rec := ""
		for i := 0; i < steps && l.next != ""; i++ {
			rec = l.next
			l = azureLegacySizes[rec]
		}
		if rec == "" {
			return "", skipSmallest
		}
		return rec, ""
	}
	s, ok := ParseAzureSize(name)
	if !ok {
		return "", skipUnknownSize
	}
	floor := azureVMFloor(s)
	if s.VCPUs <= floor {
		return "", skipSmallest
	}
	if s.VCPUs&(s.VCPUs-1) != 0 {
		return "", skipNotHalvable
	}
	n := s.VCPUs
	for i := 0; i < steps && n/2 >= floor; i++ {
		n /= 2
	}
	s.VCPUs = n
	return s.String(), ""
}

// DownsizeAzureSize is azureDownsize without the reason.
func DownsizeAzureSize(name string, steps int) (string, bool) {
	rec, _ := azureDownsize(name, steps)
	return rec, rec != ""
}

// azureVMVCPUHour is the approximate East US Linux pay-as-you-go price per
// vCPU-hour by series letter (Intel). AMD ("a") and Arm ("p") variants are
// cheaper; Windows licensing is not included, so Windows savings are
// understated.
var azureVMVCPUHour = map[string]float64{
	"B": 0.0416, "D": 0.048, "E": 0.063, "F": 0.0423, "L": 0.078, "M": 0.236,
}

func azureFeatureDiscount(features string) float64 {
	switch {
	case strings.Contains(features, "p"):
		return 0.80 // Arm (Ampere)
	case strings.Contains(features, "a"):
		return 0.90 // AMD
	default:
		return 1
	}
}

// AzureVMHourlyPrice estimates a VM size's hourly price.
func AzureVMHourlyPrice(name string) (float64, bool) {
	if l, ok := azureLegacySizes[name]; ok {
		return l.hourly, true
	}
	s, ok := ParseAzureSize(name)
	if !ok {
		return 0, false
	}
	r, ok := azureVMVCPUHour[s.Family]
	if !ok {
		return 0, false
	}
	return r * float64(s.VCPUs) * azureFeatureDiscount(s.Features), true
}

// Azure Database for PostgreSQL / MySQL flexible server compute, per
// vCore-hour (East US, approximate). Storage is billed separately and is not
// counted.
var azureFlexVCoreHour = map[string]float64{
	"Burstable":       0.0414,
	"GeneralPurpose":  0.089,
	"MemoryOptimized": 0.1265,
}

// AzureFlexHourlyPrice estimates a flexible server's compute price.
func AzureFlexHourlyPrice(sku, tier string, ha bool) (float64, bool) {
	s, ok := ParseAzureSize(sku)
	r, okTier := azureFlexVCoreHour[tier]
	if !ok || !okTier {
		return 0, false
	}
	p := r * float64(s.VCPUs)
	if ha {
		p *= 2 // standby replica is billed like the primary
	}
	return p, true
}

// Azure SQL Database vCore model, per vCore-hour with license included
// (East US, approximate; Azure Hybrid Benefit is not detected).
var azureSQLVCoreHour = map[string]float64{
	"GeneralPurpose":   0.2522,
	"BusinessCritical": 0.6776,
	"Hyperscale":       0.1826,
}

// azureSQLVCores are valid provisioned vCore counts for Gen5 / standard-series.
var azureSQLVCores = []int{2, 4, 6, 8, 10, 12, 14, 16, 18, 20, 24, 32, 40, 80, 128}

// AzureSQLHourlyPrice estimates a vCore database's compute price.
// replicas counts Hyperscale high-availability secondaries.
func AzureSQLHourlyPrice(tier string, vcores, replicas int) (float64, bool) {
	r, ok := azureSQLVCoreHour[tier]
	if !ok || vcores <= 0 {
		return 0, false
	}
	p := r * float64(vcores)
	if tier == "Hyperscale" && replicas > 0 {
		p *= float64(1 + replicas)
	}
	return p, true
}

// DownsizeAzureSQLVCores picks the largest valid vCore count at most half
// the current one.
func DownsizeAzureSQLVCores(vcores int) (int, bool) {
	best := 0
	for _, v := range azureSQLVCores {
		if v <= vcores/2 && v > best {
			best = v
		}
	}
	return best, best > 0
}

// azureDiskTiers are the provisioned sizes (GiB) managed disks bill at; a
// disk is billed at the smallest tier that fits it.
var azureDiskTiers = []int64{4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32767}

// azureDiskGBMonth is the approximate per-GiB-month price by SKU.
var azureDiskGBMonth = map[string]float64{
	"Premium_LRS": 0.132, "Premium_ZRS": 0.198,
	"StandardSSD_LRS": 0.075, "StandardSSD_ZRS": 0.09,
	"Standard_LRS":  0.04,
	"PremiumV2_LRS": 0.0812, "UltraSSD_LRS": 0.12,
}

// AzureDiskMonthlyCost estimates a managed disk's monthly price.
func AzureDiskMonthlyCost(sku string, sizeGiB int64) float64 {
	rate := azureDiskGBMonth[sku]
	billed := sizeGiB
	// Premium SSD v2 and Ultra bill the exact size; others round up to a tier.
	if sku != "PremiumV2_LRS" && sku != "UltraSSD_LRS" {
		for _, t := range azureDiskTiers {
			if sizeGiB <= t {
				billed = t
				break
			}
		}
	}
	return float64(billed) * rate
}

// --- commands --------------------------------------------------------------

func azureVMResizeCmd(sub, rg, name, size string) string {
	return fmt.Sprintf("az vm resize --subscription %s -g %s -n %s --size %s", sub, shellQuote(rg), shellQuote(name), size)
}

// --- findings --------------------------------------------------------------

// azureVMFinding applies the downsizing rules to a VM whose average CPU is
// already below the idle threshold. With no recommendation it returns the
// reason instead.
func azureVMFinding(sub, region, rg, name, size string, cpu VMCPU, lookback int) (WasteFinding, string) {
	if _, ok := AzureVMHourlyPrice(size); !ok {
		return WasteFinding{}, skipUnknownSize
	}
	steps := vmSteps(cpu)
	if steps == 0 {
		return WasteFinding{}, skipPeakCPU
	}
	rec, why := azureDownsize(size, steps)
	if rec == "" {
		return WasteFinding{}, why
	}
	cur, _ := AzureVMHourlyPrice(size)
	nxt, ok := AzureVMHourlyPrice(rec)
	if !ok {
		return WasteFinding{}, skipUnknownSize
	}
	f := vmFinding(ProviderAzure, name, name, sub, region, size, rec, cur, nxt, cpu, lookback, azureVMResizeCmd(sub, rg, name, rec))
	f.ID = fmt.Sprintf("azure/vm/%s/%s", rg, name)
	f.ResourceName = rg + "/" + name
	f.Actions[0].Description = fmt.Sprintf("Resize %s from %s to %s (the VM restarts; deallocate first if the size is unavailable on its host)", name, size, rec)
	return f, ""
}

// AzureDBKind identifies the database service.
type AzureDBKind string

// Azure database kinds.
const (
	AzurePostgresFlex AzureDBKind = "postgres-flexible"
	AzureMySQLFlex    AzureDBKind = "mysql-flexible"
	AzureSQLDatabase  AzureDBKind = "sql-database"
)

// AzureDB is the input to the idle-database rules.
type AzureDB struct {
	Kind         AzureDBKind
	Subscription string
	Region       string
	Group        string
	Server       string
	Name         string // database name (SQL Database only)
	Engine       string // e.g. "PostgreSQL 16"
	SKU          string // flexible: Standard_D4ds_v5; SQL: GP_Gen5
	Tier         string // GeneralPurpose, MemoryOptimized, BusinessCritical ...
	VCores       int    // SQL Database only
	Replicas     int    // Hyperscale HA replicas
	HA           bool   // flexible server high availability
	AvgCPU       float64
	MaxCPU       float64
	MaxConns     float64
	HaveConns    bool
}

var azureDBResourceType = map[AzureDBKind]string{
	AzurePostgresFlex: "PostgreSQLFlexibleServer",
	AzureMySQLFlex:    "MySQLFlexibleServer",
	AzureSQLDatabase:  "SQLDatabase",
}

func (d AzureDB) id() string {
	if d.Kind == AzureSQLDatabase {
		return fmt.Sprintf("azure/sql/%s/%s/%s", d.Group, d.Server, d.Name)
	}
	return fmt.Sprintf("azure/%s/%s/%s", d.Kind, d.Group, d.Server)
}

func (d AzureDB) current() string {
	var s string
	if d.Kind == AzureSQLDatabase {
		s = fmt.Sprintf("%s %d vCores", d.Tier, d.VCores)
	} else {
		s = d.SKU
	}
	if d.HA {
		s += " HA"
	}
	return s
}

func (d AzureDB) hourly() (float64, bool) {
	if d.Kind == AzureSQLDatabase {
		return AzureSQLHourlyPrice(d.Tier, d.VCores, d.Replicas)
	}
	return AzureFlexHourlyPrice(d.SKU, d.Tier, d.HA)
}

func (d AzureDB) cli() string {
	switch d.Kind {
	case AzurePostgresFlex:
		return "postgres flexible-server"
	case AzureMySQLFlex:
		return "mysql flexible-server"
	default:
		return "sql db"
	}
}

// AzureDBFinding applies the idle-database rules.
func AzureDBFinding(d AzureDB, idlePct float64, lookback int) (WasteFinding, bool) {
	hourly, ok := d.hourly()
	if !ok {
		return WasteFinding{}, false
	}
	cost := hourly * HoursPerMonth
	res := d.Server
	if d.Kind == AzureSQLDatabase {
		res = d.Server + "/" + d.Name
	}
	f := WasteFinding{
		ID:             d.id(),
		Provider:       ProviderAzure,
		Category:       CategoryDatabaseIdle,
		Account:        d.Subscription,
		Region:         d.Region,
		ResourceType:   azureDBResourceType[d.Kind],
		ResourceID:     res,
		ResourceName:   fmt.Sprintf("%s/%s (%s)", d.Group, res, d.Engine),
		Current:        d.current(),
		Utilization:    fmt.Sprintf("cpu avg %.1f%%, %s %.0f (%dd)", d.AvgCPU, map[bool]string{true: "new conns", false: "max conns"}[d.Kind == AzureSQLDatabase], d.MaxConns, lookback),
		MonthlyCostUSD: cost,
		Metrics:        map[string]float64{"cpu_avg_pct": d.AvgCPU, "cpu_max_pct": d.MaxCPU, "connections_max": d.MaxConns},
	}
	base := fmt.Sprintf("az %s update --subscription %s -g %s", d.cli(), d.Subscription, shellQuote(d.Group))
	if d.Kind == AzureSQLDatabase {
		base += fmt.Sprintf(" -s %s -n %s", shellQuote(d.Server), shellQuote(d.Name))
	} else {
		base += " -n " + shellQuote(d.Server)
	}

	switch {
	case d.HaveConns && d.MaxConns < 1 && d.Kind != AzureSQLDatabase:
		days := map[AzureDBKind]int{AzurePostgresFlex: 7, AzureMySQLFlex: 30}[d.Kind]
		f.Recommended = "stop server"
		f.Reason = fmt.Sprintf("No client connections in %d days. A stopped server bills only storage, but Azure restarts it automatically after %d days: delete it (after a backup) if it is no longer needed.", lookback, days)
		f.MonthlySavingsUSD = cost
		f.Actions = []DownsizeAction{{
			Kind:        ActionCLI,
			Description: fmt.Sprintf("Stop the server (it restarts automatically after %d days)", days),
			Command:     fmt.Sprintf("az %s stop --subscription %s -g %s -n %s", d.cli(), d.Subscription, shellQuote(d.Group), shellQuote(d.Server)),
		}}
	case d.HaveConns && d.MaxConns < 1 && d.Tier == "GeneralPurpose":
		f.Recommended = "serverless, auto-pause 1h"
		f.Reason = fmt.Sprintf("No successful connections in %d days. Serverless pauses after an hour idle and then bills only storage; it resumes on the next connection.", lookback)
		f.MonthlySavingsUSD = cost
		f.Actions = []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Switch to the serverless compute model with auto-pause",
			Command:     base + fmt.Sprintf(" --edition GeneralPurpose --compute-model Serverless --family Gen5 --capacity %d --auto-pause-delay 60", d.VCores),
		}}
	case d.AvgCPU < idlePct && d.MaxCPU < 40:
		next := d
		var cmd string
		if d.Kind == AzureSQLDatabase {
			v, ok := DownsizeAzureSQLVCores(d.VCores)
			if !ok {
				return f, false
			}
			next.VCores = v
			f.Recommended = fmt.Sprintf("%s %d vCores", d.Tier, v)
			cmd = base + fmt.Sprintf(" --capacity %d", v)
		} else {
			if d.Tier == "Burstable" {
				return f, false // already the smallest class
			}
			sku, ok := DownsizeAzureSize(d.SKU, 1)
			if !ok {
				return f, false
			}
			next.SKU = sku
			f.Recommended = sku
			cmd = base + fmt.Sprintf(" --sku-name %s --tier %s", sku, d.Tier)
		}
		if d.HA {
			f.Recommended += " HA"
		}
		nh, ok := next.hourly()
		if !ok {
			return f, false
		}
		f.Reason = fmt.Sprintf("Average CPU %.1f%% is below %.0f%% over %d days. Scaling compute causes a brief reconnect.", d.AvgCPU, idlePct, lookback)
		f.MonthlySavingsUSD = cost - nh*HoursPerMonth
		f.Actions = []DownsizeAction{{Kind: ActionCLI, Description: "Scale compute down one step", Command: cmd}}
	default:
		return f, false
	}
	return f, true
}

// AzureDiskFinding builds an orphaned-disk finding.
func AzureDiskFinding(sub, region, rg, name, diskID, sku string, sizeGiB int64, ageDays int) WasteFinding {
	cost := AzureDiskMonthlyCost(sku, sizeGiB)
	util := "unattached"
	if ageDays > 0 {
		util = fmt.Sprintf("unattached, %dd since last change", ageDays)
	}
	return WasteFinding{
		ID:                fmt.Sprintf("azure/disk/%s/%s", rg, name),
		Provider:          ProviderAzure,
		Category:          CategoryOrphanedVolume,
		Account:           sub,
		Region:            region,
		ResourceType:      "ManagedDisk",
		ResourceID:        diskID,
		ResourceName:      rg + "/" + name,
		Current:           fmt.Sprintf("%s %dGiB, unattached", sku, sizeGiB),
		Recommended:       "snapshot and delete",
		Utilization:       util,
		Reason:            "Disk is not attached to any VM. An incremental snapshot costs ~$0.05/GiB-month of used data and keeps it restorable.",
		MonthlyCostUSD:    cost,
		MonthlySavingsUSD: cost,
		Actions: []DownsizeAction{{
			Kind:        ActionCLI,
			Description: "Create an incremental snapshot, then delete the disk",
			Command: fmt.Sprintf("az snapshot create --subscription %[1]s -g %[2]s -n %[3]s --source %[4]s --incremental true && az disk delete --subscription %[1]s -g %[2]s -n %[5]s --yes",
				sub, shellQuote(rg), shellQuote(name+"-torqbit-backup"), shellQuote(diskID), shellQuote(name)),
			Destructive: true,
		}},
	}
}

func azureTagTrue(tags map[string]*string, key string) bool {
	v, ok := tags[key]
	return ok && v != nil && strings.EqualFold(*v, "true")
}

// azureIsAKSNode reports whether tags mark an AKS-managed resource, which the
// Kubernetes scanner covers.
func azureIsAKSNode(tags map[string]*string) bool {
	for k := range tags {
		if strings.HasPrefix(k, "aks-managed-") {
			return true
		}
	}
	return false
}
