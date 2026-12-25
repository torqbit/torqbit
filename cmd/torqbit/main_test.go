package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("TORQBIT_CONFIG", "") // ignore any local config
	t.Chdir(t.TempDir())
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestAuditDemoJSON(t *testing.T) {
	code, out, stderr := runCLI(t, "audit", "--demo", "--output", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var s struct {
		Demo                   bool    `json:"demo"`
		TotalMonthlySavingsUSD float64 `json:"total_monthly_savings_usd"`
		Findings               []any   `json:"findings"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if !s.Demo || s.TotalMonthlySavingsUSD <= 0 || len(s.Findings) == 0 {
		t.Fatalf("unexpected summary: %+v", s)
	}
}

func TestAuditDemoPatchesToDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "patches")
	code, out, stderr := runCLI(t, "audit", "--demo", "--generate-patches", "--patch-dir", dir)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(out, "==> remediation.sh <==") || !strings.Contains(out, "+++ b/k8s/") {
		t.Fatal("patches not printed")
	}
	if _, err := os.Stat(filepath.Join(dir, "remediation.sh")); err != nil {
		t.Fatal(err)
	}
}

func TestAuditFailAbove(t *testing.T) {
	if code, _, _ := runCLI(t, "audit", "--demo", "--output", "json", "--fail-above", "1"); code != exitSavingsAboveThreshold {
		t.Fatalf("exit %d, want %d", code, exitSavingsAboveThreshold)
	}
}

func TestAuditRejectsUnknownProvider(t *testing.T) {
	if code, _, stderr := runCLI(t, "audit", "--providers", "azure-vm"); code != 2 || !strings.Contains(stderr, "unknown provider") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestVersionAndUnknownCommand(t *testing.T) {
	if code, out, _ := runCLI(t, "version"); code != 0 || !strings.HasPrefix(out, "torqbit ") {
		t.Fatalf("version: %d %q", code, out)
	}
	if code, _, _ := runCLI(t, "frobnicate"); code != 2 {
		t.Fatalf("unknown command exit %d", code)
	}
}

func TestAuditDemoWithRepoExampleConfig(t *testing.T) {
	// The example quotas.yaml references unset team-key env vars; audits must still run.
	cfg, _ := filepath.Abs("../../quotas.yaml")
	if code, _, stderr := runCLI(t, "audit", "--demo", "--config", cfg); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}
