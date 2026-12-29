// Package api serves the HTTP API described in api/openapi.yaml. The types
// and routes in openapi.gen.go are generated from it (make generate).
package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/torqbit/torqbit/internal/auth"
	"github.com/torqbit/torqbit/internal/ext"
	"github.com/torqbit/torqbit/internal/rules"
	"github.com/torqbit/torqbit/internal/store"
)

const (
	basePath     = "/api/v1"
	maxBody      = 64 << 10
	defaultLimit = 100
	maxLimit     = 500
	maxSnooze    = 365
)

// Permissions checked with ext.Access.
const (
	permRead          ext.Permission = "read"
	permFindingsWrite ext.Permission = "findings.write"
	permRulesWrite    ext.Permission = "rules.write"
	permTokens        ext.Permission = "tokens.manage"
	permSelf          ext.Permission = "" // about one's own session; always allowed
)

// access says who may use a route. A route that is missing here is refused.
type access struct {
	public      bool // no sign-in
	sessionOnly bool // not with an API token
	perm        ext.Permission
}

var routes = map[string]access{
	"GET " + basePath + "/health":                {public: true},
	"POST " + basePath + "/session":              {public: true},
	"GET " + basePath + "/session":               {perm: permSelf},
	"DELETE " + basePath + "/session":            {perm: permSelf},
	"GET " + basePath + "/version":               {perm: permRead},
	"GET " + basePath + "/findings":              {perm: permRead},
	"GET " + basePath + "/findings/{id}":         {perm: permRead},
	"POST " + basePath + "/findings/{id}/snooze": {perm: permFindingsWrite},
	"POST " + basePath + "/findings/{id}/mute":   {perm: permFindingsWrite},
	"POST " + basePath + "/findings/{id}/reopen": {perm: permFindingsWrite},
	"GET " + basePath + "/resources":             {perm: permRead},
	"GET " + basePath + "/sources":               {perm: permRead},
	"GET " + basePath + "/rules":                 {perm: permRead},
	"PATCH " + basePath + "/rules/{id}":          {perm: permRulesWrite},
	"GET " + basePath + "/tokens":                {perm: permTokens, sessionOnly: true},
	"POST " + basePath + "/tokens":               {perm: permTokens, sessionOnly: true},
	"DELETE " + basePath + "/tokens/{id}":        {perm: permTokens, sessionOnly: true},
}

// Options configures the API.
type Options struct {
	Store        *store.Store
	Auth         *auth.Service
	Rules        *rules.Set
	LookbackDays int // for the trigger texts of rules
	Extensions   ext.Set
	Version      string
	Commit       string
	Demo         bool
	UI           fs.FS // nil = no web interface
	Logger       *slog.Logger
}

type server struct {
	Options
	crossOrigin *http.CrossOriginProtection
}

var _ ServerInterface = (*server)(nil)

// NewHandler builds the API and the web interface.
func NewHandler(o Options) http.Handler {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	s := &server{Options: o, crossOrigin: http.NewCrossOriginProtection()}
	mux := http.NewServeMux()
	HandlerWithOptions(s, StdHTTPServerOptions{BaseURL: basePath, BaseRouter: mux, ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
		fail(w, http.StatusBadRequest, "a parameter is malformed")
	}})
	api, ui := s.guard(mux), uiHandler(o.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			api.ServeHTTP(w, r)
			return
		}
		ui.ServeHTTP(w, r)
	})
}

// guard decides whether a request may reach its handler.
func (s *server) guard(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")

		if err := s.crossOrigin.Check(r); err != nil {
			fail(w, http.StatusForbidden, "requests from other sites are not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		_, pattern := mux.Handler(r)
		a, known := routes[pattern]
		if a.public {
			mux.ServeHTTP(w, r)
			return
		}
		id, err := s.Auth.Authenticate(r)
		switch {
		case errors.Is(err, auth.ErrNotSignedIn):
			h.Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, err.Error())
			return
		case err != nil:
			s.internal(w, r, err)
			return
		case !known:
			fail(w, http.StatusNotFound, "no such endpoint")
			return
		case r.Method != http.MethodGet && r.Method != http.MethodHead && !id.CheckCSRF(r):
			fail(w, http.StatusForbidden, "the "+auth.CSRFHeader+" header is missing or wrong")
			return
		case a.sessionOnly && !id.Session:
			fail(w, http.StatusForbidden, "API tokens cannot manage API tokens; sign in instead")
			return
		case a.perm != permSelf && !s.Extensions.Access.Allowed(r.Context(), id.User, a.perm):
			fail(w, http.StatusForbidden, "you are not allowed to do this")
			return
		}
		mux.ServeHTTP(w, r.WithContext(withIdentity(r.Context(), id)))
	})
}

// --- session -----------------------------------------------------------------

func (s *server) GetHealth(w http.ResponseWriter, _ *http.Request) {
	reply(w, http.StatusOK, Health{Status: "ok"})
}

func (s *server) GetVersion(w http.ResponseWriter, _ *http.Request) {
	reply(w, http.StatusOK, Version{Version: s.Version, Commit: s.Commit, Demo: s.Demo})
}

func (s *server) CreateSession(w http.ResponseWriter, r *http.Request) {
	var in Login
	if !read(w, r, &in) {
		return
	}
	cookie, id, err := s.Auth.Login(r.Context(), in.Password, r.RemoteAddr)
	var wait auth.TooManyAttempts
	switch {
	case errors.As(err, &wait):
		w.Header().Set("Retry-After", itoa(int(wait.RetryAfter/time.Second)+1))
		fail(w, http.StatusTooManyRequests, err.Error())
		return
	case errors.Is(err, auth.ErrWrongPassword):
		s.Logger.Warn("failed login", "client", r.RemoteAddr)
		s.record(r, "unknown", "session.failed", "")
		fail(w, http.StatusUnauthorized, err.Error())
		return
	case err != nil:
		s.internal(w, r, err)
		return
	}
	s.setCookie(w, r, cookie, int(time.Until(id.ExpiresAt)/time.Second))
	s.record(r, id.Actor, "session.create", "")
	reply(w, http.StatusOK, sessionOf(id))
}

func (s *server) GetSession(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, sessionOf(identity(r)))
}

func (s *server) DeleteSession(w http.ResponseWriter, r *http.Request) {
	if err := s.Auth.Logout(r.Context(), identity(r)); err != nil {
		s.internal(w, r, err)
		return
	}
	s.setCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) setCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		// Torqbit itself speaks HTTP; a proxy in front may add TLS.
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")})
}

func sessionOf(id auth.Identity) Session {
	out := Session{User: id.User.ID}
	if id.Session {
		out.CsrfToken, out.ExpiresAt = &id.CSRFToken, &id.ExpiresAt
	}
	return out
}

// --- findings ----------------------------------------------------------------

func (s *server) ListFindings(w http.ResponseWriter, r *http.Request, p ListFindingsParams) {
	q := store.FindingFilter{Status: store.StatusOpen}
	var ok bool
	if q.Limit, q.Offset, ok = page(w, p.Limit, p.Offset); !ok {
		return
	}
	if p.Status != nil {
		if q.Status = string(*p.Status); !p.Status.Valid() {
			fail(w, http.StatusBadRequest, "unknown status")
			return
		}
	}
	if p.Severity != nil {
		if q.Severity = string(*p.Severity); !p.Severity.Valid() {
			fail(w, http.StatusBadRequest, "unknown severity")
			return
		}
	}
	if p.Area != nil {
		q.Area = *p.Area
	}
	if p.Rule != nil {
		q.RuleID = *p.Rule
	}
	res, err := s.Store.ListFindings(r.Context(), q)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := FindingList{Findings: []Finding{}, Total: res.Total, TotalSavingMonth: res.TotalSaving}
	for _, f := range res.Findings {
		out.Findings = append(out.Findings, findingOf(f))
	}
	reply(w, http.StatusOK, out)
}

func (s *server) GetFinding(w http.ResponseWriter, r *http.Request, id FindingId) {
	f, evidence, err := s.Store.Finding(r.Context(), id)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	out := FindingDetail{Finding: findingOf(f), Evidence: []Evidence{}}
	for _, e := range evidence {
		out.Evidence = append(out.Evidence, Evidence{Key: e.Key, Value: e.Value, ObservedAt: e.ObservedAt})
	}
	reply(w, http.StatusOK, out)
}

func (s *server) SnoozeFinding(w http.ResponseWriter, r *http.Request, id FindingId) {
	var in Snooze
	if !read(w, r, &in) {
		return
	}
	if in.Days < 1 || in.Days > maxSnooze {
		fail(w, http.StatusBadRequest, "days must be between 1 and "+itoa(maxSnooze))
		return
	}
	s.changeFinding(w, r, id, "findings.snooze", s.Store.Snooze(r.Context(), id, time.Now().AddDate(0, 0, in.Days), identity(r).Actor))
}

func (s *server) MuteFinding(w http.ResponseWriter, r *http.Request, id FindingId) {
	s.changeFinding(w, r, id, "findings.mute", s.Store.Mute(r.Context(), id, identity(r).Actor))
}

func (s *server) ReopenFinding(w http.ResponseWriter, r *http.Request, id FindingId) {
	s.changeFinding(w, r, id, "findings.reopen", s.Store.Reopen(r.Context(), id, identity(r).Actor))
}

// changeFinding replies with the finding after a change that returned err.
func (s *server) changeFinding(w http.ResponseWriter, r *http.Request, id int64, action string, err error) {
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	s.record(r, identity(r).Actor, action, itoa(int(id)))
	f, _, err := s.Store.Finding(r.Context(), id)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	reply(w, http.StatusOK, findingOf(f))
}

func findingOf(f store.Finding) Finding {
	out := Finding{Id: f.ID, RuleId: f.RuleID, Area: f.Area, Status: FindingStatus(f.Status), Severity: Severity(f.Severity), Title: f.Title, Why: f.Why,
		Fix: f.Fix, FixDestructive: f.FixDestructive, EstSavingMonth: f.EstSavingMonth, FirstSeen: f.FirstSeen, LastSeen: f.LastSeen,
		SnoozedUntil: optional(f.SnoozedUntil),
		Resource: ResourceRef{Id: f.ResourceKey, Kind: ResourceKind(f.ResourceKind), Type: f.ResourceType, ExternalId: f.ResourceID, Name: f.ResourceName,
			Source: f.Source, Account: f.Account, Region: f.Region, Namespace: f.Namespace, Owner: f.Owner, Team: f.Team}}
	return out
}

// --- resources, sources and rules ----------------------------------------------

func (s *server) ListResources(w http.ResponseWriter, r *http.Request, p ListResourcesParams) {
	limit, offset, ok := page(w, p.Limit, p.Offset)
	if !ok {
		return
	}
	q := store.ResourceFilter{Limit: limit, Offset: offset, Flagged: p.Flagged != nil && *p.Flagged}
	if p.Source != nil {
		q.Source = *p.Source
	}
	if p.Kind != nil {
		if q.Kind = string(*p.Kind); !p.Kind.Valid() {
			fail(w, http.StatusBadRequest, "unknown kind")
			return
		}
	}
	res, err := s.Store.Resources(r.Context(), q)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	sum := res.Summary
	out := ResourceList{Resources: []Resource{}, Total: res.Total, Summary: ResourceSummary{Resources: sum.Resources, MonthlyCost: sum.MonthlyCost,
		Flagged: sum.Flagged, SavingMonth: sum.Saving, Sources: sum.Sources}}
	for _, x := range res.Resources {
		out.Resources = append(out.Resources, Resource{Tags: x.Tags, MonthlyCost: x.MonthlyCost, LastSeen: x.LastSeen, Metrics: x.Metrics, OpenFindings: x.OpenFindings,
			Resource: ResourceRef{Id: x.Key, Kind: ResourceKind(x.Kind), Type: x.Type, ExternalId: x.ID, Name: x.Name, Source: x.Source,
				Account: x.Account, Region: x.Region, Namespace: x.Namespace, Owner: x.Owner, Team: x.Team}})
	}
	reply(w, http.StatusOK, out)
}

func (s *server) ListSources(w http.ResponseWriter, r *http.Request) {
	src, err := s.Store.Sources(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := SourceList{Sources: []Source{}}
	for _, x := range src {
		out.Sources = append(out.Sources, Source{Id: x.ID, Kind: x.Kind, Status: SourceStatus(x.Status), LastScanAt: optional(x.LastScan), Resources: x.Resources, OpenFindings: x.OpenFindings})
	}
	reply(w, http.StatusOK, out)
}

func (s *server) ListRules(w http.ResponseWriter, r *http.Request) {
	states, err := s.Store.RuleStates(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := RuleList{Rules: []Rule{}}
	for _, x := range s.Rules.All() {
		rule, err := s.ruleOf(x, states)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		out.Rules = append(out.Rules, rule)
	}
	reply(w, http.StatusOK, out)
}

func (s *server) UpdateRule(w http.ResponseWriter, r *http.Request, id string) {
	// A pointer, so that leaving the field out does not turn the rule off.
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !read(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		fail(w, http.StatusBadRequest, "enabled is required")
		return
	}
	x := s.Rules.Get(id)
	if x == nil {
		fail(w, http.StatusNotFound, store.ErrNotFound.Error())
		return
	}
	if err := s.Store.SetRuleEnabled(r.Context(), id, *in.Enabled, identity(r).Actor); err != nil {
		s.storeError(w, r, err)
		return
	}
	s.record(r, identity(r).Actor, map[bool]string{true: "rules.enable", false: "rules.disable"}[*in.Enabled], id)
	states, err := s.Store.RuleStates(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out, err := s.ruleOf(x, states)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	reply(w, http.StatusOK, out)
}

// ruleOf must not read r.Enabled: the audit loop sets it before each scan.
func (s *server) ruleOf(r *rules.Rule, states map[string]store.RuleState) (Rule, error) {
	trigger, err := r.Trigger(s.LookbackDays)
	st := states[r.ID]
	return Rule{Id: r.ID, Area: r.Area, Severity: r.Severity, Title: r.Title, Description: r.Description, Trigger: trigger, Savings: r.Savings,
		Enabled: st.Enabled, OpenFindings: st.OpenFindings}, err
}

// --- API tokens ----------------------------------------------------------------

func (s *server) ListTokens(w http.ResponseWriter, r *http.Request) {
	ts, err := s.Store.APITokens(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := TokenList{Tokens: []Token{}}
	for _, t := range ts {
		out.Tokens = append(out.Tokens, tokenOf(t))
	}
	reply(w, http.StatusOK, out)
}

func (s *server) CreateToken(w http.ResponseWriter, r *http.Request) {
	var in TokenCreate
	if !read(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if n := len([]rune(name)); n < 1 || n > 100 {
		fail(w, http.StatusBadRequest, "name must have 1 to 100 characters")
		return
	}
	t, secret, err := s.Auth.CreateToken(r.Context(), name)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.record(r, identity(r).Actor, "tokens.create", itoa(int(t.ID)))
	reply(w, http.StatusCreated, TokenCreated{Token: tokenOf(t), Secret: secret})
}

func (s *server) DeleteToken(w http.ResponseWriter, r *http.Request, id int64) {
	if err := s.Store.DeleteAPIToken(r.Context(), id); err != nil {
		s.storeError(w, r, err)
		return
	}
	s.record(r, identity(r).Actor, "tokens.delete", itoa(int(id)))
	w.WriteHeader(http.StatusNoContent)
}

func tokenOf(t store.APIToken) Token {
	return Token{Id: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, LastUsedAt: optional(t.LastUsedAt)}
}

// --- helpers -------------------------------------------------------------------

// record tells the audit sink. A failing sink does not undo the action.
func (s *server) record(r *http.Request, actor, action, target string) {
	if err := s.Extensions.Audit.Record(r.Context(), ext.AuditEvent{At: time.Now().UTC(), Actor: actor, Action: action, Target: target}); err != nil {
		s.Logger.Error("cannot record audit event", "action", action, "err", err)
	}
}

func (s *server) storeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrResolved):
		fail(w, http.StatusConflict, err.Error())
	default:
		s.internal(w, r, err)
	}
}

// internal hides the cause from the client.
func (s *server) internal(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() == nil {
		s.Logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	fail(w, http.StatusInternalServerError, "internal error; see the server log")
}

func page(w http.ResponseWriter, l *Limit, o *Offset) (limit, offset int, ok bool) {
	limit = defaultLimit
	if l != nil {
		limit = *l
	}
	if o != nil {
		offset = *o
	}
	if limit < 1 || limit > maxLimit || offset < 0 {
		fail(w, http.StatusBadRequest, "limit must be between 1 and "+itoa(maxLimit)+", and offset 0 or more")
		return 0, 0, false
	}
	return limit, offset, true
}

// read decodes a JSON body, or replies with an error and returns false.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(ct), "application/json") {
		fail(w, http.StatusUnsupportedMediaType, "send application/json")
		return false
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		if _, err = d.Token(); err == io.EOF {
			return true
		}
	}
	fail(w, http.StatusBadRequest, "the request body is not valid")
	return false
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) { reply(w, status, Error{Error: msg}) }

func optional(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
