package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/torqbit/torqbit/internal/store"
)

func TestAuditStoresFindingsOnlyWithDataDir(t *testing.T) {
	t.Setenv("TORQBIT_DATA_DIR", "")
	dir := filepath.Join(t.TempDir(), "data")
	_, plain, _ := runCLI(t, "audit", "--demo")
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("data directory created without being configured")
	}
	for range 2 { // the second run must not duplicate
		code, out, stderr := runCLI(t, "audit", "--demo", "--data-dir", dir)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		if string(normalize(out)) != string(normalize(plain)) {
			t.Error("storing findings changed the report")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, store.FileName)); err == nil {
		t.Error("demo findings written to the real database")
	}
	db, err := store.Open(t.Context(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fs, err := db.Findings(t.Context(), store.StatusOpen)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 33 {
		t.Errorf("%d open findings, want the 33 in the report", len(fs))
	}
	var total float64
	for _, f := range fs {
		total += f.EstSavingMonth
		if f.Title == "" || f.Why == "" || f.Fix == "" {
			t.Errorf("incomplete finding %+v", f)
		}
	}
	if total < 11836.35 || total > 11836.37 {
		t.Errorf("stored savings %.2f, report says 11,836.36", total)
	}
}

func TestAuditReportsBadDirectories(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI(t, "audit", "--demo", "--data-dir", file); code != 1 || !strings.Contains(stderr, "data directory") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	cfg := filepath.Join(t.TempDir(), "q.yaml")
	if err := os.WriteFile(cfg, []byte("server: {rules_dir: /does/not/exist}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI(t, "audit", "--demo", "--config", cfg); code != 1 || !strings.Contains(stderr, "user rules") {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:8081": true, "[::1]:8081": true, "localhost:8081": true,
		":8081": false, "0.0.0.0:8081": false, "[::]:8081": false, "10.0.0.1:8081": false, "bad": false} {
		if isLoopback(addr) != want {
			t.Errorf("isLoopback(%q) = %v", addr, !want)
		}
	}
}
