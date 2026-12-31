package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/digitalocean/godo"
)

// Kind groups resources by the rules that apply to them.
type Kind string

// Resource kinds.
const (
	KindVM            Kind = "vm"
	KindVolume        Kind = "volume"
	KindDatabase      Kind = "database"
	KindAIUsage       Kind = "ai-usage"       // one model used by one team or key
	KindAIModel       Kind = "ai-model"       // a model on a self-hosted server
	KindAIKey         Kind = "ai-key"         // a key of an AI gateway
	KindBlobContainer Kind = "blob-container" // a container of an Azure storage account
)

// Resource is one thing a collector found, with the measurements rules need.
// At most one of the spec fields at the end is set, matching Kind.
type Resource struct {
	Kind     Kind
	Provider Provider
	Account  string // AWS account, GCP project, Azure subscription or AI server
	Region   string // or zone
	Type     string // e.g. "EBSVolume"
	// ID is unique within account, region and type.
	ID             string
	Name           string
	Owner, Team    string
	Tags           map[string]string
	MonthlyCostUSD float64 // 0 when unknown
	Metrics        map[string]float64

	// NoData marks a resource that exists but could not be measured. Rules
	// skip it, and its earlier findings are neither confirmed nor resolved.
	NoData bool
	// Skip says why no rule flagged the resource; it is only logged.
	Skip string

	// How findings refer to the resource, when it differs from ID and Name.
	findingID, shortID, displayName string
	logAttrs                        []any
	// observedAt is when usage counters were read; zero means just now.
	observedAt time.Time
	// probe is what the collector needs to fetch metrics.
	probe any

	VM     *VMSpec
	Volume *VolumeSpec
	DB     *DBSpec
	AI     *AIUsageStat
	Key    *AIKeySpec
}

// VMSpec describes a virtual machine.
type VMSpec struct {
	Size  string
	Group string // Azure resource group
	CPU   VMCPU
	// DigitalOcean prices and sizes come from its API.
	DOSize   godo.Size
	DODiskGB int
	DOSizes  []godo.Size
}

// VolumeSpec describes a volume. Collectors list every volume, and Attached
// marks those a machine uses; only the others can be orphaned.
type VolumeSpec struct {
	Group    string // Azure resource group
	Size     string // e.g. "gp2 1000GiB"
	Idle     string // how long it has been unused, for people
	Attached bool
}

// DBSpec describes a managed database.
type DBSpec struct {
	Class     string // instance class, tier or size slug
	HA        bool
	Nodes     int
	AvgCPU    float64
	MaxCPU    float64 // busiest hour
	MaxConns  float64
	HaveConns bool
	Window    string   // DigitalOcean: what the samples cover
	Azure     *AzureDB // Azure only
}

// Fingerprint identifies the resource across scans.
func (r *Resource) Fingerprint() string {
	id, account := r.ID, r.Account
	switch r.Provider {
	case ProviderAzure:
		id = strings.ToLower(id) // ARM IDs come back in varying case
	case ProviderDO:
		account = "" // IDs are globally unique, and the account is a team name that can change
	}
	h := sha256.New()
	// The empty part was the Kubernetes namespace; it stays so that
	// fingerprints of stored findings do not change.
	for _, p := range []string{string(r.Provider), account, r.Region, "", r.Type, id} {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// attachedTo marks a volume that a machine uses. It is listed, never flagged.
func (r *Resource) attachedTo(machine string) *Resource {
	r.Volume.Attached, r.Volume.Idle, r.Metrics["attached"] = true, "attached to "+machine, 1
	return r
}

// setTags stores tags and derives owner and team from the usual keys.
func (r *Resource) setTags(tags map[string]string) *Resource {
	r.Tags = tags
	for k, v := range tags {
		switch strings.ToLower(k) {
		case "owner":
			r.Owner = v
		case "team":
			r.Team = v
		}
	}
	return r
}

func (r *Resource) setCPU(c VMCPU) {
	r.VM.CPU = c
	r.Metrics = map[string]float64{"cpu_avg_pct": c.Avg, "cpu_p95_hourly_pct": c.P95Hourly,
		"cpu_max_hourly_pct": c.MaxHourly, "cpu_max_pct": c.Max1m}
	r.logAttrs = append(r.logAttrs, "cpu_avg_pct", round1(c.Avg), "cpu_p95_hour_pct", round1(c.P95Hourly),
		"cpu_busiest_hour_pct", round1(c.MaxHourly), "cpu_busiest_minute_pct", round1(c.Max1m))
}

// Scope is a part of a provider that a scan listed completely. A resource
// inside it that the scan did not return no longer exists. Empty fields
// match everything.
type Scope struct {
	Account string
	Region  string
	Kind    Kind
}

// Covers reports whether a resource with these attributes is in the scope.
func (s Scope) Covers(kind Kind, account, region string) bool {
	return s.Kind == kind && (s.Account == "" || s.Account == account) && (s.Region == "" || s.Region == region)
}

// Inventory is the result of discovery.
type Inventory struct {
	Resources []*Resource
	Scopes    []Scope
}

func (inv *Inventory) add(s Scope, rs []*Resource) {
	inv.Resources = append(inv.Resources, rs...)
	inv.Scopes = append(inv.Scopes, s)
}

// Collector reads one provider. It only gathers data; the Engine decides
// what is waste. Collectors must be strictly read-only. Metrics is called
// after Discover, and neither is called concurrently on one collector.
type Collector interface {
	// Name identifies the provider.
	Name() Provider
	// Detect cheaply reports whether credentials appear to be configured.
	// It must not make slow network calls.
	Detect() (ok bool, reason string)
	// Discover lists resources. Partial results may accompany an error; only
	// what was listed completely may appear in Inventory.Scopes. Resources
	// that need measurements are returned with NoData set.
	Discover(ctx context.Context) (*Inventory, error)
	// Metrics measures the resources in place and clears NoData.
	Metrics(ctx context.Context, rs []*Resource) error
}

// NewScanner combines a collector with the rules engine.
func NewScanner(c Collector, e *Engine) Scanner { return &collectorScanner{c, e} }

type collectorScanner struct {
	Collector
	engine *Engine
}

// Scan implements Scanner.
func (s *collectorScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
	r, err := s.scanAll(ctx)
	return r.Findings, err
}

func (s *collectorScanner) scanAll(ctx context.Context) (ScanResult, error) {
	res := ScanResult{Provider: s.Name()}
	inv, err := s.Discover(ctx)
	if inv == nil {
		return res, err
	}
	err = errors.Join(err, s.Metrics(ctx, inv.Resources))
	res.Resources, res.Scopes = inv.Resources, inv.Scopes
	res.Findings = s.engine.Evaluate(inv.Resources)
	return res, err
}
