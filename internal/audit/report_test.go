package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func demoSummary(t *testing.T) *AuditSummary {
	t.Helper()
	s := Run(context.Background(), DemoScanners(K8sPricing{VCPUHourUSD: 0.031611, GiBHourUSD: 0.004237}), RunOptions{MinMonthlySavingsUSD: 1})
	s.Demo = true
	if len(s.Findings) == 0 {
		t.Fatal("demo produced no findings")
	}
	return s
}

func TestSummaryTotalsAndOrdering(t *testing.T) {
	s := demoSummary(t)
	var total float64
	for i, f := range s.Findings {
		total += f.MonthlySavingsUSD
		if i > 0 && f.MonthlySavingsUSD > s.Findings[i-1].MonthlySavingsUSD {
			t.Fatal("findings not sorted by savings")
		}
		if f.MonthlySavingsUSD > f.MonthlyCostUSD+0.01 {
			t.Fatalf("%s saves more than it costs", f.ID)
		}
	}
	if d := total - s.TotalMonthlySavingsUSD; d > 0.05 || d < -0.05 {
		t.Fatalf("total %.2f != sum %.2f", s.TotalMonthlySavingsUSD, total)
	}
	for _, p := range []Provider{ProviderK8s, ProviderAWS, ProviderGCP, ProviderAzure, ProviderDO, ProviderAI} {
		if s.SavingsByProvider[p] <= 0 {
			t.Fatalf("demo has no %s savings", p)
		}
	}
}

func TestRenderTable(t *testing.T) {
	var b bytes.Buffer
	if err := Render(&b, demoSummary(t), FormatTable, false); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Torqbit Cost Audit (demo data)", "PROVIDER", "SAVINGS/MO", "checkout-api", "TOTAL:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("table missing %q:\n%s", want, out)
		}
	}
}

func TestRenderMarkdownWithPatches(t *testing.T) {
	var b bytes.Buffer
	if err := Render(&b, demoSummary(t), FormatMarkdown, true); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"# Torqbit Cost Audit", "| # | Severity |", "## Remediation", "```diff", "```bash"} {
		if !strings.Contains(out, want) {
			t.Fatalf("markdown missing %q", want)
		}
	}
}

func TestRenderJSONRoundTrips(t *testing.T) {
	s := demoSummary(t)
	var b bytes.Buffer
	if err := Render(&b, s, FormatJSON, false); err != nil {
		t.Fatal(err)
	}
	var back AuditSummary
	if err := json.Unmarshal(b.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Findings) != len(s.Findings) || back.TotalMonthlySavingsUSD != s.TotalMonthlySavingsUSD {
		t.Fatal("JSON round trip lost data")
	}
}

func TestRenderUnknownFormat(t *testing.T) {
	if err := Render(&bytes.Buffer{}, demoSummary(t), "xml", false); err == nil {
		t.Fatal("expected error")
	}
}

func TestUnifiedDiff(t *testing.T) {
	a := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	b := []string{"a", "b", "c", "D", "e", "f", "g", "h", "i", "J"}
	got := UnifiedDiff(a, b, "a/x", "b/x", 1)
	want := "--- a/x\n+++ b/x\n@@ -3,3 +3,3 @@\n c\n-d\n+D\n e\n@@ -9,2 +9,2 @@\n i\n-j\n+J\n"
	if got != want {
		t.Fatalf("diff:\n%s\nwant:\n%s", got, want)
	}
	if UnifiedDiff(a, a, "a", "b", 3) != "" {
		t.Fatal("identical inputs should produce no diff")
	}
	// Close changes merge into one hunk.
	merged := UnifiedDiff(a, []string{"a", "B", "c", "D", "e", "f", "g", "h", "i", "j"}, "a", "b", 1)
	if strings.Count(merged, "@@") != 2 {
		t.Fatalf("expected a single hunk:\n%s", merged)
	}
}

func TestGeneratePatchesGroupsContainersPerWorkload(t *testing.T) {
	files := GeneratePatches(demoSummary(t))
	var emb, script *PatchFile
	for i := range files {
		switch files[i].Path {
		case "k8s/ml/deployment-embedding-svc.diff":
			emb = &files[i]
		case "remediation.sh":
			script = &files[i]
		}
	}
	if emb == nil || script == nil {
		t.Fatalf("missing patch files: %v", files)
	}
	if strings.Count(emb.Content, "- name: ") != 2 || !strings.Contains(emb.Content, `"name":"envoy"`) || !strings.Contains(emb.Content, `"name":"server"`) {
		t.Fatalf("both containers should be in one patch:\n%s", emb.Content)
	}
	if !strings.Contains(emb.Content, "--type strategic") || !strings.Contains(emb.Content, "+            cpu:") {
		t.Fatalf("patch content:\n%s", emb.Content)
	}
	if !strings.HasPrefix(script.Content, "#!/usr/bin/env bash") || !strings.Contains(script.Content, "[DESTRUCTIVE]") || !strings.Contains(script.Content, "aws ec2 modify-instance-attribute") {
		t.Fatalf("script content:\n%s", script.Content)
	}
}

func TestWritePatches(t *testing.T) {
	dir := t.TempDir()
	files, err := WritePatches(dir, demoSummary(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 2 {
		t.Fatalf("wrote %d files", len(files))
	}
	st, err := os.Stat(filepath.Join(dir, "remediation.sh"))
	if err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("script missing or not executable: %v", err)
	}
}

type failingScanner struct{ err error }

func (f failingScanner) Name() Provider                               { return "fail" }
func (f failingScanner) Detect() (bool, string)                       { return true, "" }
func (f failingScanner) Scan(context.Context) ([]WasteFinding, error) { return nil, f.err }

type undetected struct{}

func (undetected) Name() Provider                               { return "none" }
func (undetected) Detect() (bool, string)                       { return false, "no creds" }
func (undetected) Scan(context.Context) ([]WasteFinding, error) { panic("must not scan") }

func TestRunIsolatesProviderFailures(t *testing.T) {
	s := Run(context.Background(), []Scanner{
		failingScanner{errors.New("boom")},
		failingScanner{ErrNotConfigured},
		undetected{},
		demoScannerFor(ProviderAWS, demoAWS),
	}, RunOptions{})
	got := map[string]string{}
	for _, p := range s.Providers {
		got[string(p.Provider)+"/"+p.Message] = p.Status
	}
	if got["fail/boom"] != StatusError || got["fail/"+ErrNotConfigured.Error()] != StatusSkipped || got["none/no creds"] != StatusSkipped {
		t.Fatalf("statuses: %v", got)
	}
	if s.SavingsByProvider[ProviderAWS] == 0 {
		t.Fatal("healthy provider results lost")
	}
}

func TestRunMinSavingsFilter(t *testing.T) {
	s := Run(context.Background(), []Scanner{demoScannerFor(ProviderAWS, demoAWS)}, RunOptions{MinMonthlySavingsUSD: 200})
	for _, f := range s.Findings {
		if f.MonthlySavingsUSD < 200 {
			t.Fatalf("%s below threshold", f.ID)
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"simple-name": "simple-name", "has space": "'has space'", "it's": `'it'\''s'`, "": "''"} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestUSDFormatting(t *testing.T) {
	for in, want := range map[float64]string{0: "$0.00", 1234.5: "$1,234.50", 1234567.891: "$1,234,567.89", 999.999: "$1,000.00"} {
		if got := usd(in); got != want {
			t.Errorf("usd(%v) = %s, want %s", in, got, want)
		}
	}
}
