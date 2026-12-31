package audit

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/torqbit/torqbit/internal/rules"
)

// Azure sizing, pricing and the database rule. They are kept free of SDK types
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
	skipPeakCPU     = "busy hours: the 95th-percentile or busiest hour is above the rule's limit"
	skipAvgCPU      = "average CPU at or above vm_idle_cpu_percent"
	skipHistory     = "not enough CPU history"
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

// --- databases -------------------------------------------------------------

// AzureDBKind identifies the database service.
type AzureDBKind string

// Azure database kinds.
const (
	AzurePostgresFlex AzureDBKind = "postgres-flexible"
	AzureMySQLFlex    AzureDBKind = "mysql-flexible"
	AzureSQLDatabase  AzureDBKind = "sql-database"
)

// AzureDB describes an Azure database.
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

// evalAzureDB applies the idle-database rule to one Azure database.
func (e *Engine) evalAzureDB(rule *rules.Rule, r *Resource) (WasteFinding, bool) {
	db, d := r.DB, *r.DB.Azure
	hourly, ok := d.hourly()
	if !ok {
		return WasteFinding{}, false
	}
	isSQL := d.Kind == AzureSQLDatabase
	cost, idlePct := hourly*HoursPerMonth, rule.Param("avg_cpu_below_pct")
	f := newFinding(r, CategoryDatabaseIdle)
	f.Current = d.current()
	f.Utilization = fmt.Sprintf("cpu avg %.1f%%, %s %.0f (%dd)", db.AvgCPU, map[bool]string{true: "new conns", false: "max conns"}[isSQL], db.MaxConns, e.lookback)
	f.MonthlyCostUSD = cost
	vars := map[string]string{"id": r.ID, "account": d.Subscription, "region": d.Region, "group": d.Group, "server": d.Server, "database": d.Name,
		"service": d.cli(), "tier": d.Tier}

	switch {
	case db.HaveConns && db.MaxConns < 1 && !isSQL:
		days := map[AzureDBKind]int{AzurePostgresFlex: 7, AzureMySQLFlex: 30}[d.Kind]
		f.Recommended = "stop server"
		f.Reason = fmt.Sprintf("No client connections in %d days. A stopped server bills only storage, but Azure restarts it automatically after %d days: delete it (after a backup) if it is no longer needed.", e.lookback, days)
		f.MonthlySavingsUSD = cost
		vars["restart_days"] = strconv.Itoa(days)
		f.Actions = e.fix(rule, "azure-flexible-unused", vars)
	case db.HaveConns && db.MaxConns < 1 && d.Tier == "GeneralPurpose":
		f.Recommended = "serverless, auto-pause 1h"
		f.Reason = fmt.Sprintf("No successful connections in %d days. Serverless pauses after an hour idle and then bills only storage; it resumes on the next connection.", e.lookback)
		f.MonthlySavingsUSD = cost
		vars["current"] = strconv.Itoa(d.VCores)
		f.Actions = e.fix(rule, "azure-sql-unused", vars)
	case lowCPU(rule, db):
		next, fix := d, "azure-flexible-downsize"
		if isSQL {
			v, ok := DownsizeAzureSQLVCores(d.VCores)
			if !ok {
				return f, false
			}
			next.VCores, fix = v, "azure-sql-downsize"
			f.Recommended = fmt.Sprintf("%s %d vCores", d.Tier, v)
			vars["recommended"] = strconv.Itoa(v)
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
			vars["recommended"] = sku
		}
		if d.HA {
			f.Recommended += " HA"
		}
		nh, ok := next.hourly()
		if !ok {
			return f, false
		}
		f.Reason = fmt.Sprintf("Average CPU %.1f%% is below %.0f%% over %d days. Scaling compute causes a brief reconnect.", db.AvgCPU, idlePct, e.lookback)
		f.MonthlySavingsUSD = cost - nh*HoursPerMonth
		f.Actions = e.fix(rule, fix, vars)
	default:
		return f, false
	}
	return f, true
}

// --- resources ---------------------------------------------------------------

func azureVM(sub, region, rg, name, armID, size string) *Resource {
	return &Resource{Kind: KindVM, Provider: ProviderAzure, Account: sub, Region: region, Type: "VirtualMachine", ID: armID, Name: name,
		findingID: fmt.Sprintf("azure/vm/%s/%s", rg, name), shortID: name, displayName: rg + "/" + name,
		VM: &VMSpec{Size: size, Group: rg}, logAttrs: []any{"resource_group", rg}}
}

func azureDisk(sub, region, rg, name, armID, sku string, sizeGiB int64, ageDays int) *Resource {
	idle := "unattached"
	if ageDays > 0 {
		idle = fmt.Sprintf("unattached, %dd since last change", ageDays)
	}
	return &Resource{Kind: KindVolume, Provider: ProviderAzure, Account: sub, Region: region, Type: "ManagedDisk", ID: armID, Name: name,
		MonthlyCostUSD: AzureDiskMonthlyCost(sku, sizeGiB),
		Metrics:        map[string]float64{"size_gib": float64(sizeGiB), "attached": 0},
		findingID:      fmt.Sprintf("azure/disk/%s/%s", rg, name), displayName: rg + "/" + name,
		Volume: &VolumeSpec{Group: rg, Size: fmt.Sprintf("%s %dGiB", sku, sizeGiB), Idle: idle}}
}

// azureAttachedDisk is a disk that a VM uses.
func azureAttachedDisk(sub, region, rg, name, armID, sku string, sizeGiB int64, vm string) *Resource {
	return azureDisk(sub, region, rg, name, armID, sku, sizeGiB, 0).attachedTo(vm)
}

func azureDatabase(d AzureDB) *Resource {
	res := d.Server
	if d.Kind == AzureSQLDatabase {
		res = d.Server + "/" + d.Name
	}
	return &Resource{Kind: KindDatabase, Provider: ProviderAzure, Account: d.Subscription, Region: d.Region, Type: azureDBResourceType[d.Kind],
		ID: d.Group + "/" + res, Name: res, findingID: d.id(), shortID: res, displayName: fmt.Sprintf("%s/%s (%s)", d.Group, res, d.Engine),
		DB: &DBSpec{HA: d.HA, Nodes: 1, Azure: &d}}
}

// setUsage records measurements. For DigitalOcean, avg is not available.
func (r *Resource) setUsage(avgCPU, maxCPU, maxConns float64, haveConns bool) *Resource {
	r.DB.AvgCPU, r.DB.MaxCPU, r.DB.MaxConns, r.DB.HaveConns = avgCPU, maxCPU, maxConns, haveConns
	r.Metrics = map[string]float64{"cpu_avg_pct": avgCPU, "cpu_max_pct": maxCPU, "connections_max": maxConns}
	r.NoData = false
	return r
}

func azureTagTrue(tags map[string]*string, key string) bool {
	v, ok := tags[key]
	return ok && v != nil && strings.EqualFold(*v, "true")
}

// azureIsAKSNode reports whether tags mark an AKS-managed resource. Its node
// pool sizes it, so Torqbit leaves it alone.
func azureIsAKSNode(tags map[string]*string) bool {
	for k := range tags {
		if strings.HasPrefix(k, "aks-managed-") {
			return true
		}
	}
	return false
}
