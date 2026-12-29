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

func TestNamespaceFilterDoesNotResolveOthers(t *testing.T) {
	sc := audit.Scope{Account: "c", Kind: audit.KindContainer, Namespaces: []string{"shop"}, ExcludeNamespaces: []string{"kube-system"}}
	for ns, covered := range map[string]bool{"shop": true, "payments": false, "kube-system": false} {
		if got := sc.Covers(audit.KindContainer, "c", "", ns); got != covered {
			t.Errorf("Covers(%s) = %v", ns, got)
		}
	}
	if sc.Covers(audit.KindContainer, "other-cluster", "", "shop") {
		t.Error("another cluster is covered")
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
