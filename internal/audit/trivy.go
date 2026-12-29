package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/torqbit/torqbit/internal/config"
)

// TrivyCollector reads JSON reports that Trivy has written. It does not run
// Trivy.
type TrivyCollector struct {
	path string
	now  func() time.Time
}

// NewTrivyCollector builds a Trivy report reader.
func NewTrivyCollector(a config.AuditConfig) *TrivyCollector {
	return &TrivyCollector{a.Trivy.Reports, time.Now}
}

// Name implements Collector.
func (s *TrivyCollector) Name() Provider { return ProviderTrivy }

// Detect implements Collector.
func (s *TrivyCollector) Detect() (bool, string) {
	if s.path == "" {
		return false, "audit.trivy.reports not set"
	}
	return true, "audit.trivy"
}

// trivyReport has only the fields that are counted. In particular it leaves
// out the text around a detected secret.
type trivyReport struct {
	SchemaVersion int
	CreatedAt     time.Time
	ArtifactName  string
	ArtifactType  string
	Results       []struct {
		Vulnerabilities []struct {
			VulnerabilityID, PkgName, InstalledVersion, FixedVersion, Severity string
		}
		Misconfigurations []struct{ Severity, Status string }
		Secrets           []struct{ Severity string }
	}
}

// Discover implements Collector.
func (s *TrivyCollector) Discover(ctx context.Context) (*Inventory, error) {
	if s.path == "" {
		return nil, ErrNotConfigured
	}
	latest := map[string]trivyReport{}
	var errs []error
	err := filepath.WalkDir(s.path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p != s.path && strings.HasPrefix(d.Name(), ".") { // also ConfigMap volume internals
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".json") {
			return nil
		}
		rep, err := readTrivy(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(p), err))
			return nil
		}
		if old, seen := latest[rep.ArtifactName]; !seen || rep.CreatedAt.After(old.CreatedAt) {
			latest[rep.ArtifactName] = rep
		}
		return nil
	})
	inv := &Inventory{}
	for _, name := range sortedKeys(latest) {
		inv.Resources = append(inv.Resources, trivyScan(latest[name], s.now()))
	}
	if err = errors.Join(append(errs, err)...); err == nil {
		inv.Scopes = []Scope{{Kind: KindSecurityScan}}
	}
	return inv, err
}

// Metrics implements Collector; reports already carry their numbers.
func (s *TrivyCollector) Metrics(context.Context, []*Resource) error { return nil }

func readTrivy(path string) (rep trivyReport, err error) {
	f, err := os.Open(path)
	if err != nil {
		return rep, err
	}
	defer f.Close()
	if err := json.NewDecoder(io.LimitReader(f, 4*maxResponse)).Decode(&rep); err != nil {
		return rep, fmt.Errorf("not a Trivy report: %w", err)
	}
	if rep.SchemaVersion != 2 || rep.ArtifactName == "" {
		return rep, errors.New("not a Trivy report (expected the output of trivy --format json)")
	}
	return rep, nil
}

func trivyScan(rep trivyReport, now time.Time) *Resource {
	m := map[string]float64{"critical": 0, "high": 0, "medium": 0, "low": 0, "fixable": 0, "misconfigurations": 0, "secrets": 0}
	type vuln struct{ id, pkg, version string }
	seen := map[vuln]bool{} // the same package can be in several layers or binaries
	for _, res := range rep.Results {
		for _, v := range res.Vulnerabilities {
			k := vuln{v.VulnerabilityID, v.PkgName, v.InstalledVersion}
			sev := strings.ToLower(v.Severity)
			if seen[k] {
				continue
			}
			seen[k] = true
			if _, counted := m[sev]; !counted {
				continue // UNKNOWN
			}
			m[sev]++
			if v.FixedVersion != "" && (sev == "critical" || sev == "high") {
				m["fixable"]++
			}
		}
		for _, c := range res.Misconfigurations {
			if c.Status == "FAIL" {
				m["misconfigurations"]++
			}
		}
		m["secrets"] += float64(len(res.Secrets))
	}
	if !rep.CreatedAt.IsZero() {
		m["report_age_days"] = float64(int(max(now.Sub(rep.CreatedAt), 0).Hours() / 24))
	}
	return &Resource{Kind: KindSecurityScan, Provider: ProviderTrivy, Type: firstNonEmpty(rep.ArtifactType, "artifact"), ID: rep.ArtifactName, Name: rep.ArtifactName,
		findingID: "trivy/" + rep.ArtifactName, Metrics: m}
}
