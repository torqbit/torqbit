package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/torqbit/torqbit/internal/audit"
)

const (
	acct   = "111122223333"
	region = "us-east-1"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.Context(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	set, err := audit.LoadBuiltinRules()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncRules(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	return s
}

func volume(id string) *audit.Resource {
	return &audit.Resource{Kind: audit.KindVolume, Provider: audit.ProviderAWS, Account: acct, Region: region, Type: "EBSVolume", ID: id, Name: id,
		MonthlyCostUSD: 100, Metrics: map[string]float64{"size": 10}, Volume: &audit.VolumeSpec{Size: "gp2 1000GiB", Idle: "unattached"}}
}

var volumeScope = audit.Scope{Account: acct, Region: region, Kind: audit.KindVolume}

// scan records one AWS result where flagged resources have a finding.
func scan(t *testing.T, s *Store, status string, scopes []audit.Scope, flagged, fine []*audit.Resource) {
	t.Helper()
	res := audit.ScanResult{Provider: audit.ProviderAWS, Status: status, Scopes: scopes, Resources: append(append([]*audit.Resource{}, flagged...), fine...)}
	for _, r := range flagged {
		res.Findings = append(res.Findings, audit.WasteFinding{RuleID: "CLOUD-02", RuleTitle: "Orphaned storage volume", Resource: r, Reason: "why",
			Current: "gp2", MonthlyCostUSD: 100, MonthlySavingsUSD: 100,
			Actions: []audit.DownsizeAction{{Description: "Delete it", Command: "aws ec2 delete-volume", Destructive: true}}})
	}
	if err := s.Record(t.Context(), &audit.AuditSummary{Results: []audit.ScanResult{res}}); err != nil {
		t.Fatal(err)
	}
}

func statuses(t *testing.T, s *Store) map[string]string {
	t.Helper()
	fs, err := s.Findings(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range fs {
		if _, dup := out[f.ResourceID]; dup {
			t.Fatalf("duplicate finding for %s", f.ResourceID)
		}
		out[f.ResourceID] = f.Status
	}
	return out
}

func want(t *testing.T, s *Store, id, status string) {
	t.Helper()
	if got := statuses(t, s)[id]; got != status {
		t.Fatalf("%s is %q, want %q", id, got, status)
	}
}

type rs = []*audit.Resource
type scopes = []audit.Scope

func TestRescanUpdatesInsteadOfDuplicating(t *testing.T) {
	s := open(t)
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return t0 }
	scan(t, s, audit.StatusOK, scopes{volumeScope}, rs{volume("a")}, nil)
	s.now = func() time.Time { return t0.Add(time.Hour) }
	scan(t, s, audit.StatusOK, scopes{volumeScope}, rs{volume("a")}, nil)
	want(t, s, "a", StatusOpen)
	fs, _ := s.Findings(t.Context(), StatusOpen)
	f, ev, err := s.Finding(t.Context(), fs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !f.FirstSeen.Equal(t0) || !f.LastSeen.Equal(t0.Add(time.Hour)) {
		t.Errorf("first seen %s, last seen %s", f.FirstSeen, f.LastSeen)
	}
	if f.Severity != "medium" || !f.FixDestructive || f.Fix != "# Delete it\naws ec2 delete-volume" || f.Title == "" {
		t.Errorf("finding %+v", f)
	}
	if len(ev) != 2 { // current, monthly_cost_usd
		t.Errorf("evidence %+v", ev)
	}
}

func TestResolve(t *testing.T) {
	unmeasured := volume("a")
	unmeasured.NoData = true
	otherRegion := volumeScope
	otherRegion.Region = "eu-west-1"
	otherKind := volumeScope
	otherKind.Kind = audit.KindVM
	for name, c := range map[string]struct {
		status  string
		scopes  scopes
		fine    rs
		resolve bool
	}{
		"resource no longer flagged":       {audit.StatusOK, scopes{volumeScope}, rs{volume("a")}, true},
		"resource deleted":                 {audit.StatusOK, scopes{volumeScope}, nil, true},
		"partial scan that listed volumes": {audit.StatusError, scopes{volumeScope}, nil, true},
		"partial scan that did not":        {audit.StatusError, nil, nil, false},
		"resource could not be measured":   {audit.StatusOK, scopes{volumeScope}, rs{unmeasured}, false},
		"another region scanned":           {audit.StatusOK, scopes{otherRegion}, nil, false},
		"another kind scanned":             {audit.StatusOK, scopes{otherKind}, nil, false},
		"provider skipped":                 {audit.StatusSkipped, scopes{volumeScope}, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			scan(t, s, audit.StatusOK, scopes{volumeScope}, rs{volume("a")}, nil)
			scan(t, s, c.status, c.scopes, nil, c.fine)
			want(t, s, "a", map[bool]string{true: StatusResolved, false: StatusOpen}[c.resolve])
		})
	}
}

func TestSnoozeMuteAndReopen(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	again := func() { scan(t, s, audit.StatusOK, scopes{volumeScope}, rs{volume("a"), volume("m")}, nil) }
	again()
	ids := map[string]int64{}
	fs, _ := s.Findings(t.Context(), "")
	for _, f := range fs {
		ids[f.ResourceID] = f.ID
	}
	if err := s.Snooze(t.Context(), ids["a"], now.AddDate(0, 0, 7), "admin"); err != nil {
		t.Fatal(err)
	}
	if err := s.Mute(t.Context(), ids["m"], "admin"); err != nil {
		t.Fatal(err)
	}
	again()
	want(t, s, "a", StatusSnoozed)
	want(t, s, "m", StatusMuted)

	// Fixed while snoozed, then back before the snooze ends: still snoozed.
	scan(t, s, audit.StatusOK, scopes{volumeScope}, nil, nil)
	want(t, s, "a", StatusResolved)
	want(t, s, "m", StatusMuted)
	again()
	want(t, s, "a", StatusSnoozed)

	// The snooze runs out: open at once, and after the next scan.
	now = now.AddDate(0, 0, 8)
	want(t, s, "a", StatusOpen)
	if open, _ := s.Findings(t.Context(), StatusOpen); len(open) != 1 {
		t.Errorf("open list has %d findings", len(open))
	}
	again()
	want(t, s, "a", StatusOpen)
	want(t, s, "m", StatusMuted)

	var actions int
	if err := s.db.QueryRow("SELECT count(*) FROM action_log WHERE actor = 'admin'").Scan(&actions); err != nil || actions != 2 {
		t.Errorf("%d admin actions logged, %v", actions, err)
	}
	if err := s.Mute(t.Context(), 999, "admin"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}

func TestRetention(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	count := func(table string) (n int) {
		if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	scan(t, s, audit.StatusOK, scopes{volumeScope}, rs{volume("flagged")}, rs{volume("fine")})
	scan(t, s, audit.StatusOK, scopes{volumeScope}, rs{volume("flagged")}, rs{volume("fine")})
	if n := count("metric_daily"); n != 2 {
		t.Fatalf("%d metric rows, want one per resource and day", n)
	}
	now = now.AddDate(0, 0, 40)
	scan(t, s, audit.StatusOK, scopes{volumeScope}, nil, nil)
	if n := count("metric_daily"); n != 0 {
		t.Errorf("%d metric rows left after 40 days", n)
	}
	if n := count("resource"); n != 1 {
		t.Errorf("%d resources left, want only the one with a finding", n)
	}
}

func TestReopenKeepsDataAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data ?#%20dir") // must survive the DSN
	if runtime.GOOS == "windows" {
		dir = filepath.Join(t.TempDir(), "data #%20dir")
	}
	for range 2 {
		s, err := Open(t.Context(), dir, false)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	st, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("database mode %v", st.Mode())
	}
	if st.Size() == 0 {
		t.Error("the database was created somewhere else")
	}
	demo, err := Open(t.Context(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := demo.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	demo.Close()
	if _, err := Open(t.Context(), dir, true); err == nil {
		t.Error("opened a database from a newer version")
	}
}

func TestOpenCounts(t *testing.T) {
	s := open(t)
	scan(t, s, audit.StatusOK, []audit.Scope{volumeScope}, []*audit.Resource{volume("a"), volume("b"), volume("c")}, nil)
	fs, err := s.Findings(t.Context(), StatusOpen)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.Mute(t.Context(), fs[0].ID, "admin"), s.Snooze(t.Context(), fs[1].ID, time.Now().Add(time.Hour), "admin")); err != nil {
		t.Fatal(err)
	}
	got, err := s.OpenCounts(t.Context())
	if err != nil || len(got) != 1 || got[0] != (OpenCount{Rule: "CLOUD-02", Severity: "medium", Count: 1, SavingMonth: 100}) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestMigrationRemovesGatewayFindings(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	// A database written before the gateway was removed: an AI-02 finding
	// from the "ai" source next to a finding that must stay.
	for _, q := range []string{
		"PRAGMA user_version = 2",
		"ALTER TABLE resource ADD COLUMN namespace TEXT NOT NULL DEFAULT ''",
		"INSERT INTO rule (id, area, severity, params, enabled) VALUES ('AI-02', 'ai', 'auto', '{}', 1), ('CLOUD-02', 'cloud', 'auto', '{}', 1)",
		"INSERT INTO source (id, kind, status) VALUES ('ai', 'ai', 'ok'), ('aws', 'aws', 'ok')",
		`INSERT INTO resource (id, source_id, kind, type, external_id, name, account, region, namespace, owner, team, tags, monthly_cost, last_seen)
			VALUES ('r-ai', 'ai', 'ai-usage', 'LLMModel', 't/gpt-4o', 'gpt-4o', '', '', '', '', 't', '{}', 1, 0),
			       ('r-vol', 'aws', 'volume', 'EBSVolume', 'v', 'v', '', '', '', '', '', '{}', 1, 0)`,
		"INSERT INTO metric_daily (resource_id, day, name, value) VALUES ('r-ai', '2026-01-01', 'requests', 1)",
		`INSERT INTO finding (id, rule_id, resource_id, fingerprint, status, severity, est_saving_month, title, why, fix_snippet, fix_destructive, first_seen, last_seen)
			VALUES (1, 'AI-02', 'r-ai', 'fp-ai', 'open', 'low', 1, '', '', '', 0, 0, 0), (2, 'CLOUD-02', 'r-vol', 'fp-vol', 'open', 'low', 1, '', '', '', 0, 0, 0)`,
		"INSERT INTO evidence (finding_id, key, value, observed_at) VALUES (1, 'k', 'v', 0)",
		"INSERT INTO action_log (finding_id, actor, action, at) VALUES (1, 'system', 'resolved', 0)",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Close()
	if s, err = Open(t.Context(), dir, false); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]int{
		"SELECT count(*) FROM finding":                         1,
		"SELECT count(*) FROM finding WHERE rule_id = 'AI-02'": 0,
		"SELECT count(*) FROM resource WHERE source_id = 'ai'": 0,
		"SELECT count(*) FROM source WHERE id = 'ai'":          0,
		"SELECT count(*) FROM rule WHERE id = 'AI-02'":         0,
		"SELECT count(*) FROM metric_daily":                    0,
		"SELECT count(*) FROM evidence":                        0,
		"SELECT count(*) FROM action_log":                      0,
	} {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil || n != want {
			t.Errorf("%s = %d, want %d (%v)", q, n, want, err)
		}
	}
}

func TestMigrationRemovesKubernetesCIAndSecurityFindings(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	// A database written before Kubernetes, GitHub Actions and Trivy were
	// removed, next to a cloud finding that must stay.
	for _, q := range []string{
		"PRAGMA user_version = 3",
		"ALTER TABLE resource ADD COLUMN namespace TEXT NOT NULL DEFAULT ''",
		"INSERT OR IGNORE INTO rule (id, area, severity, params, enabled) VALUES ('K8S-01', 'k8s', 'auto', '{}', 1), ('CI-01', 'ci', 'auto', '{}', 1), ('CLOUD-02', 'cloud', 'auto', '{}', 1)",
		"INSERT INTO source (id, kind, status) VALUES ('k8s', 'k8s', 'ok'), ('github', 'github', 'ok'), ('trivy', 'trivy', 'ok'), ('aws', 'aws', 'ok')",
		`INSERT INTO resource (id, source_id, kind, type, external_id, name, account, region, namespace, owner, team, tags, monthly_cost, last_seen)
			VALUES ('r-pod', 'k8s', 'container', 'Deployment', 'shop/api/api', 'api', 'c', '', 'shop', '', '', '{}', 1, 0),
			       ('r-job', 'github', 'ci-job', 'Job', 'ci.yml/e2e', 'e2e', 'acme/shop', '', '', '', '', '{}', 1, 0),
			       ('r-img', 'trivy', 'security-scan', 'container_image', 'img', 'img', '', '', '', '', '', '{}', 0, 0),
			       ('r-vol', 'aws', 'volume', 'EBSVolume', 'v', 'v', '1', 'us-east-1', '', '', '', '{}', 1, 0)`,
		"INSERT INTO metric_daily (resource_id, day, name, value) VALUES ('r-pod', '2026-01-01', 'cpu', 1), ('r-vol', '2026-01-01', 'size_gib', 8)",
		`INSERT INTO finding (id, rule_id, resource_id, fingerprint, status, severity, est_saving_month, title, why, fix_snippet, fix_destructive, first_seen, last_seen)
			VALUES (1, 'K8S-01', 'r-pod', 'fp-pod', 'open', 'low', 1, '', '', '', 0, 0, 0), (2, 'CI-01', 'r-job', 'fp-job', 'muted', 'low', 1, '', '', '', 0, 0, 0),
			       (3, 'CLOUD-02', 'r-vol', 'fp-vol', 'open', 'low', 1, '', '', '', 0, 0, 0)`,
		"INSERT INTO evidence (finding_id, key, value, observed_at) VALUES (1, 'k', 'v', 0), (3, 'k', 'v', 0)",
		"INSERT INTO action_log (finding_id, actor, action, at) VALUES (2, 'admin', 'muted', 0)",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Close()
	if s, err = Open(t.Context(), dir, false); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]int{
		"SELECT count(*) FROM finding WHERE id = 3":                                   1,
		"SELECT count(*) FROM finding":                                                1,
		"SELECT count(*) FROM resource":                                               1,
		"SELECT count(*) FROM source WHERE id <> 'aws'":                               0,
		"SELECT count(*) FROM rule WHERE id IN ('K8S-01', 'CI-01')":                   0,
		"SELECT count(*) FROM metric_daily":                                           1,
		"SELECT count(*) FROM evidence":                                               1,
		"SELECT count(*) FROM action_log":                                             0,
		"SELECT count(*) FROM pragma_table_info('resource') WHERE name = 'namespace'": 0,
	} {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil || n != want {
			t.Errorf("%s = %d, want %d (%v)", q, n, want, err)
		}
	}
}
