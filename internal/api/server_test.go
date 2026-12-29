package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/torqbit/torqbit/internal/audit"
	"github.com/torqbit/torqbit/internal/auth"
	"github.com/torqbit/torqbit/internal/ext"
	"github.com/torqbit/torqbit/internal/store"
)

const password = "correct horse battery"

type sink struct{ actions []string }

func (s *sink) Record(_ context.Context, e ext.AuditEvent) error {
	s.actions = append(s.actions, e.Actor+" "+e.Action+" "+e.Target)
	return nil
}

type denyAll struct{}

func (denyAll) Allowed(context.Context, ext.User, ext.Permission) bool { return false }

type fixture struct {
	t      *testing.T
	h      http.Handler
	db     *store.Store
	scan   func()
	audit  *sink
	cookie *http.Cookie
	csrf   string
}

// setup serves the demo dataset.
func setup(t *testing.T, access ext.Access) *fixture {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(t.Context(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine, err := audit.NewEngine(audit.EngineOptions{K8sPricing: audit.K8sPricing{VCPUHourUSD: 0.04, GiBHourUSD: 0.004}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SyncRules(t.Context(), engine.Rules()); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, db: db, audit: &sink{}}
	f.scan = func() {
		t.Helper()
		if err := db.ApplyRuleSwitches(t.Context(), engine.Rules()); err != nil {
			t.Fatal(err)
		}
		var scanners []audit.Scanner
		for _, c := range audit.DemoCollectors() {
			scanners = append(scanners, audit.NewScanner(c, engine))
		}
		if err := db.Record(t.Context(), audit.Run(t.Context(), scanners, audit.RunOptions{Logger: quiet})); err != nil {
			t.Fatal(err)
		}
	}
	f.scan()
	a, err := auth.New(t.Context(), db, auth.Options{Password: password, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	x := ext.Defaults()
	x.Audit = f.audit
	if access != nil {
		x.Access = access
	}
	f.h = NewHandler(Options{Store: db, Auth: a, Rules: engine.Rules(), LookbackDays: 7, Extensions: x, Version: "v1", Commit: "abc", Demo: true, Logger: quiet})
	return f
}

// do sends a request as the signed-in user, if any.
func (f *fixture) do(method, path, body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, basePath+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if f.cookie != nil {
		r.AddCookie(f.cookie)
		r.Header.Set(auth.CSRFHeader, f.csrf)
	}
	for _, e := range edit {
		e(r)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *fixture) want(w *httptest.ResponseRecorder, status int, into any) {
	f.t.Helper()
	if w.Code != status {
		f.t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
	}
	if into != nil {
		reflect.ValueOf(into).Elem().SetZero() // do not decode over earlier results
		d := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
		d.DisallowUnknownFields()
		if err := d.Decode(into); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) login() {
	f.t.Helper()
	w := f.do("POST", "/session", `{"password":"`+password+`"}`)
	var s Session
	f.want(w, 200, &s)
	f.cookie, f.csrf = w.Result().Cookies()[0], *s.CsrfToken
}

type operation struct{ method, path, pattern string }

// operations reads every operation from the specification.
func operations(t *testing.T) []operation {
	t.Helper()
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var out []operation
	for _, p := range slices.Sorted(maps.Keys(spec.Paths)) {
		for m := range spec.Paths[p] {
			if m != "parameters" {
				m = strings.ToUpper(m)
				out = append(out, operation{m, strings.ReplaceAll(p, "{id}", "1"), m + " " + basePath + p})
			}
		}
	}
	return out
}

func TestEveryOperationIsProtected(t *testing.T) {
	f, denied := setup(t, nil), setup(t, denyAll{})
	denied.login()
	seen := map[string]bool{}
	for _, op := range operations(t) {
		seen[op.pattern] = true
		a, ok := routes[op.pattern]
		if !ok {
			t.Errorf("%s has no access rule", op.pattern)
			continue
		}
		if a.public {
			continue
		}
		if w := f.do(op.method, op.path, ""); w.Code != 401 {
			t.Errorf("%s without sign-in: %d", op.pattern, w.Code)
		}
		if a.perm == permSelf {
			continue
		}
		if w := denied.do(op.method, op.path, ""); w.Code != 403 || !strings.Contains(w.Body.String(), "not allowed") {
			t.Errorf("%s without permission: %d %s", op.pattern, w.Code, w.Body)
		}
	}
	if len(seen) != len(routes) {
		t.Errorf("%d operations in the specification, %d access rules", len(seen), len(routes))
	}
	public := 0
	for _, a := range routes {
		if a.public {
			public++
		}
	}
	if public != 2 {
		t.Errorf("%d public routes, want only health and sign-in", public)
	}
	for _, p := range []string{"/nope", "/findings/", "/../../etc"} {
		if w := f.do("GET", p, ""); w.Code == 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestSignInAndOut(t *testing.T) {
	f := setup(t, nil)
	f.want(f.do("GET", "/health", ""), 200, &Health{})
	f.want(f.do("POST", "/session", `{"password":"nope"}`), 401, &Error{})
	f.want(f.do("POST", "/session", `{"password":"`+password+`"}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }), 415, nil)
	f.want(f.do("POST", "/session", `{"password":"`+password+`"}`, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }), 403, nil)

	f.login()
	if c := f.cookie; !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure || c.Path != "/" || c.MaxAge < 11*3600 {
		t.Errorf("cookie %+v", c)
	}
	w := f.do("POST", "/session", `{"password":"`+password+`"}`, func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") })
	if !w.Result().Cookies()[0].Secure {
		t.Error("cookie is not Secure behind TLS")
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers %v", w.Header())
	}
	var v Version
	f.want(f.do("GET", "/version", ""), 200, &v)
	if v != (Version{Version: "v1", Commit: "abc", Demo: true}) {
		t.Errorf("%+v", v)
	}
	// Changes need the CSRF header; reads do not.
	noCSRF := func(r *http.Request) { r.Header.Del(auth.CSRFHeader) }
	f.want(f.do("GET", "/session", "", noCSRF), 200, &Session{})
	f.want(f.do("DELETE", "/session", "", noCSRF), 403, nil)
	f.want(f.do("DELETE", "/session", ""), 204, nil)
	f.want(f.do("GET", "/session", ""), 401, nil)
	if got := strings.Join(f.audit.actions, "; "); got != "unknown session.failed ; admin session.create ; admin session.create " {
		t.Errorf("audited: %s", got)
	}
}

func TestLoginIsLimited(t *testing.T) {
	f := setup(t, nil)
	for range 10 {
		f.want(f.do("POST", "/session", `{"password":"nope"}`), 401, nil)
	}
	w := f.do("POST", "/session", `{"password":"`+password+`"}`)
	f.want(w, 429, nil)
	if w.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
}

func TestFindings(t *testing.T) {
	f := setup(t, nil)
	f.login()
	var l FindingList
	f.want(f.do("GET", "/findings", ""), 200, &l)
	if l.Total != 33 || len(l.Findings) != 33 || l.TotalSavingMonth <= 0 {
		t.Fatalf("%d of %d findings, saving %v", len(l.Findings), l.Total, l.TotalSavingMonth)
	}
	all := l
	f.want(f.do("GET", "/findings?limit=2&offset=1", ""), 200, &l)
	if l.Total != 33 || l.TotalSavingMonth != all.TotalSavingMonth || len(l.Findings) != 2 || l.Findings[0].Id != all.Findings[1].Id {
		t.Errorf("page: %+v", l)
	}
	sum := 0
	for _, area := range []string{"cloud", "k8s", "ai"} {
		f.want(f.do("GET", "/findings?area="+area, ""), 200, &l)
		for _, x := range l.Findings {
			if x.Area != area {
				t.Errorf("area %s returned %s", area, x.RuleId)
			}
		}
		sum += l.Total
	}
	if sum != 33 {
		t.Errorf("areas add up to %d", sum)
	}
	f.want(f.do("GET", "/findings?rule=CLOUD-02&severity=low&status=open", ""), 200, &l)
	for _, x := range l.Findings {
		if x.RuleId != "CLOUD-02" || x.Severity != Low || !x.FixDestructive {
			t.Errorf("%+v", x)
		}
	}
	for _, q := range []string{"status=x", "severity=x", "limit=0", "limit=501", "limit=x", "offset=-1"} {
		f.want(f.do("GET", "/findings?"+q, ""), 400, &Error{})
	}

	id := itoa(int(all.Findings[0].Id))
	var d FindingDetail
	f.want(f.do("GET", "/findings/"+id, ""), 200, &d)
	if len(d.Evidence) == 0 || d.Finding.Why == "" || d.Finding.Fix == "" || d.Finding.Resource.Name == "" {
		t.Errorf("%+v", d)
	}
	f.want(f.do("GET", "/findings/99999", ""), 404, &Error{})
	f.want(f.do("GET", "/findings/abc", ""), 400, &Error{})

	var x Finding
	for _, body := range []string{"", "{}", `{"days":0}`, `{"days":366}`, `{"days":7,"x":1}`, `{"days":7}{}`, "[]"} {
		if w := f.do("POST", "/findings/"+id+"/snooze", body); w.Code != 400 && w.Code != 415 {
			t.Errorf("snooze %q: %d", body, w.Code)
		}
	}
	f.want(f.do("POST", "/findings/"+id+"/snooze", `{"days":7}`), 200, &x)
	if x.Status != Snoozed || x.SnoozedUntil == nil || time.Until(*x.SnoozedUntil) < 6*24*time.Hour {
		t.Errorf("%+v", x)
	}
	f.want(f.do("GET", "/findings", ""), 200, &l)
	if l.Total != 32 {
		t.Errorf("%d open after snoozing", l.Total)
	}
	f.want(f.do("POST", "/findings/"+id+"/mute", ""), 200, &x)
	if x.Status != Muted || x.SnoozedUntil != nil {
		t.Errorf("%+v", x)
	}
	f.want(f.do("POST", "/findings/"+id+"/reopen", ""), 200, &x)
	if x.Status != Open {
		t.Errorf("%+v", x)
	}
	f.want(f.do("POST", "/findings/99999/mute", ""), 404, nil)
}

func TestResourcesAndSources(t *testing.T) {
	f := setup(t, nil)
	f.login()
	var l ResourceList
	f.want(f.do("GET", "/resources?kind=vm", ""), 200, &l)
	if l.Total == 0 || l.Summary.Resources != l.Total || l.Summary.MonthlyCost <= 0 || l.Summary.Flagged != l.Total || l.Summary.SavingMonth <= 0 ||
		strings.Join(l.Summary.Sources, " ") != "aws azure do gcp" {
		t.Fatalf("%+v", l)
	}
	for _, r := range l.Resources {
		if r.Resource.Kind != Vm || len(r.Metrics) == 0 || len(r.OpenFindings) != 1 || r.Tags == nil {
			t.Errorf("%+v", r)
		}
	}
	var all ResourceList
	f.want(f.do("GET", "/resources?limit=500", ""), 200, &all)
	f.want(f.do("GET", "/resources?kind=nope", ""), 400, nil)
	f.want(f.do("GET", "/resources?flagged=maybe", ""), 400, nil)
	f.want(f.do("GET", "/resources?kind=vm&source=aws&limit=1", ""), 200, &l)
	if l.Total != 3 || len(l.Resources) != 1 || l.Resources[0].Resource.Source != "aws" || l.Summary.Resources <= 3 {
		t.Errorf("filtered by source: %+v", l)
	}
	f.want(f.do("GET", "/resources?flagged=true&limit=500", ""), 200, &l)
	if l.Total != 33 || l.Total >= all.Total {
		t.Errorf("%d flagged of %d", l.Total, all.Total)
	}

	var s SourceList
	f.want(f.do("GET", "/sources", ""), 200, &s)
	resources, open := 0, 0
	for _, x := range s.Sources {
		if x.Status != SourceStatusOk || x.LastScanAt == nil {
			t.Errorf("%+v", x)
		}
		resources, open = resources+x.Resources, open+x.OpenFindings
	}
	if len(s.Sources) != 6 || resources != all.Total || open != 33 {
		t.Errorf("%d sources, %d of %d resources, %d findings", len(s.Sources), resources, all.Total, open)
	}
}

func TestRuleSwitch(t *testing.T) {
	f := setup(t, nil)
	f.login()
	count := func(q string) int {
		t.Helper()
		var l FindingList
		f.want(f.do("GET", "/findings?"+q, ""), 200, &l)
		return l.Total
	}
	before := count("rule=CLOUD-01")
	var rl RuleList
	f.want(f.do("GET", "/rules", ""), 200, &rl)
	if len(rl.Rules) != 10 {
		t.Errorf("%d rules", len(rl.Rules))
	}
	// The command-line demo data has nothing for the sources that need setup.
	noData := map[string]bool{"AI-01": true, "AI-03": true, "AI-04": true, "CI-01": true}
	for _, r := range rl.Rules {
		if !r.Enabled || (r.OpenFindings == 0) != noData[r.Id] || r.Trigger == "" || strings.Contains(r.Trigger, "{{") {
			t.Errorf("%+v", r)
		}
	}
	for _, body := range []string{"{}", `{"enabled":null}`, `{"enabled":"no"}`} {
		f.want(f.do("PATCH", "/rules/CLOUD-01", body), 400, nil)
	}
	f.want(f.do("PATCH", "/rules/NOPE", `{"enabled":false}`), 404, nil)

	var r Rule
	f.want(f.do("PATCH", "/rules/CLOUD-01", `{"enabled":false}`), 200, &r)
	if r.Enabled || r.OpenFindings != 0 || count("rule=CLOUD-01&status=resolved") != before {
		t.Errorf("%+v", r)
	}
	id := func() string {
		var l FindingList
		f.want(f.do("GET", "/findings?rule=CLOUD-01&status=resolved", ""), 200, &l)
		return itoa(int(l.Findings[0].Id))
	}()
	f.want(f.do("POST", "/findings/"+id+"/snooze", `{"days":7}`), 409, nil)
	f.scan()
	if n := count("rule=CLOUD-01"); n != 0 {
		t.Errorf("%d findings from a rule that is off", n)
	}
	// Restarting reads the rule files again; the switch stays off.
	set, _ := audit.LoadBuiltinRules()
	if err := f.db.SyncRules(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	if err := f.db.ApplyRuleSwitches(t.Context(), set); err != nil || set.Get("CLOUD-01").Enabled {
		t.Error("the switch was lost", err)
	}
	f.want(f.do("PATCH", "/rules/CLOUD-01", `{"enabled":true}`), 200, &r)
	f.scan()
	if n := count("rule=CLOUD-01"); !r.Enabled || n != before {
		t.Errorf("%d findings after turning the rule on, want %d", n, before)
	}
}

func TestTokens(t *testing.T) {
	f := setup(t, nil)
	f.login()
	for _, body := range []string{`{"name":" "}`, `{"name":"` + strings.Repeat("x", 101) + `"}`} {
		f.want(f.do("POST", "/tokens", body), 400, nil)
	}
	var c TokenCreated
	f.want(f.do("POST", "/tokens", `{"name":"ci"}`), 201, &c)
	w := f.do("GET", "/tokens", "")
	var l TokenList
	f.want(w, 200, &l)
	if len(l.Tokens) != 1 || l.Tokens[0].Name != "ci" || l.Tokens[0].LastUsedAt != nil || strings.Contains(w.Body.String(), c.Secret) {
		t.Errorf("%s", w.Body)
	}

	script := &fixture{t: t, h: f.h}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+c.Secret) }
	var fl FindingList
	script.want(script.do("GET", "/findings", "", bearer), 200, &fl)
	script.want(script.do("POST", "/findings/"+itoa(int(fl.Findings[0].Id))+"/mute", "", bearer), 200, nil)
	script.want(script.do("GET", "/tokens", "", bearer), 403, nil)
	script.want(script.do("POST", "/tokens", `{"name":"x"}`, bearer), 403, nil)
	if got := f.audit.actions[len(f.audit.actions)-1]; !strings.HasPrefix(got, "token:ci findings.mute") {
		t.Errorf("audited %q", got)
	}
	f.want(f.do("DELETE", "/tokens/"+itoa(int(c.Token.Id)), ""), 204, nil)
	f.want(f.do("DELETE", "/tokens/"+itoa(int(c.Token.Id)), ""), 404, nil)
	script.want(script.do("GET", "/findings", "", bearer), 401, nil)
}
