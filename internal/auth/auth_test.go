package auth

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/torqbit/torqbit/internal/store"
)

const (
	pw   = "correct horse battery"
	home = "192.0.2.1:1234"
)

func newService(t *testing.T, dir string, o Options) *Service {
	t.Helper()
	db, err := store.Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	o.DataDir = dir
	s, err := New(t.Context(), db, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func withCookie(c string) *http.Request {
	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: c})
	return r
}

func withBearer(tok string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func TestHash(t *testing.T) {
	h := hashPassword(pw)
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") || h == hashPassword(pw) {
		t.Errorf("hash %s", h)
	}
	if !checkPassword(h, pw) || checkPassword(h, pw+"x") || checkPassword(h, "") {
		t.Error("wrong result")
	}
	for _, bad := range []string{"", "x", "$argon2id$v=19$m=19456,t=2,p=1$", "$argon2id$v=19$m=19456,t=2,p=1$$", strings.Replace(h, "t=2", "t=1", 1), h[:len(h)-3]} {
		if checkPassword(bad, pw) || checkPassword(bad, "") {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPasswordSources(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secret")
	os.WriteFile(file, []byte(pw+"\n"), 0o600)
	short := filepath.Join(dir, "short")
	os.WriteFile(short, []byte("hunter2\n"), 0o600)
	for name, c := range map[string]struct {
		o  Options
		ok bool
	}{
		"environment": {Options{Password: pw}, true},
		"file":        {Options{PasswordFile: file}, true},
		"both":        {Options{Password: pw, PasswordFile: file}, false},
		"missing":     {Options{PasswordFile: filepath.Join(dir, "nope")}, false},
		"short":       {Options{PasswordFile: short}, false},
	} {
		c.o.DataDir = dir
		got, generated, err := loadPassword(c.o)
		if (err == nil) != c.ok || (c.ok && got != pw) || generated != "" {
			t.Errorf("%s: %q, %q, %v", name, got, generated, err)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Error("the error shows the password")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, PasswordFileName)); err == nil {
		t.Error("generated a password although one is configured")
	}
}

func TestGeneratedPassword(t *testing.T) {
	dir := t.TempDir()
	var log bytes.Buffer
	o := Options{Logger: slog.New(slog.NewTextHandler(&log, nil))}
	s := newService(t, dir, o)
	path := filepath.Join(dir, PasswordFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	password := strings.TrimSpace(string(raw))
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if len(password) < 20 || strings.Contains(log.String(), password) || !strings.Contains(log.String(), PasswordFileName) {
		t.Errorf("log: %s", log.String())
	}
	cookie, _, err := s.Login(t.Context(), password, home)
	if err != nil {
		t.Fatal(err)
	}
	// A restart keeps the password and the session.
	if _, err := newService(t, dir, o).Authenticate(withCookie(cookie)); err != nil {
		t.Error(err)
	}
	// Another password signs everyone out.
	if _, err := newService(t, dir, Options{Password: pw}).Authenticate(withCookie(cookie)); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("session survived a password change: %v", err)
	}
}

func TestSessions(t *testing.T) {
	s := newService(t, t.TempDir(), Options{Password: pw})
	if _, _, err := s.Login(t.Context(), "wrong", home); !errors.Is(err, ErrWrongPassword) {
		t.Fatal(err)
	}
	cookie, first, err := s.Login(t.Context(), pw, home)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Authenticate(withCookie(cookie))
	if err != nil || id != first || !id.Session || id.User.ID != "admin" {
		t.Fatalf("%+v, %v", id, err)
	}
	r := withCookie(cookie)
	if id.CheckCSRF(r) {
		t.Error("no CSRF header accepted")
	}
	r.Header.Set(CSRFHeader, cookie)
	if id.CheckCSRF(r) {
		t.Error("wrong CSRF header accepted")
	}
	r.Header.Set(CSRFHeader, id.CSRFToken)
	if !id.CheckCSRF(r) {
		t.Error("right CSRF header refused")
	}
	if err := s.Logout(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{cookie, "", "x", id.tokenHash} {
		if _, err := s.Authenticate(withCookie(c)); !errors.Is(err, ErrNotSignedIn) {
			t.Errorf("cookie %q: %v", c, err)
		}
	}
	// Expired sessions are refused.
	s.now = func() time.Time { return time.Now().Add(-sessionLength - time.Minute) }
	old, _, err := s.Login(t.Context(), pw, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(withCookie(old)); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("expired session: %v", err)
	}
}

func TestAPITokens(t *testing.T) {
	s := newService(t, t.TempDir(), Options{Password: pw})
	tok, secret, err := s.CreateToken(t.Context(), "ci")
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Authenticate(withBearer(secret))
	if err != nil || id.Session || id.Actor != "token:ci" || !id.CheckCSRF(withBearer(secret)) {
		t.Fatalf("%+v, %v", id, err)
	}
	cookie, _, _ := s.Login(t.Context(), pw, home)
	for _, h := range []string{"Bearer " + secret + "x", "Bearer " + hashToken(secret), "Bearer " + cookie, "Bearer", "Basic " + secret, secret} {
		r := withCookie(cookie) // a bad header must not fall back to the cookie
		r.Header.Set("Authorization", h)
		if _, err := s.Authenticate(r); !errors.Is(err, ErrNotSignedIn) {
			t.Errorf("%q: %v", h, err)
		}
	}
	if err := s.db.DeleteAPIToken(t.Context(), tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(withBearer(secret)); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("revoked token: %v", err)
	}
}

func TestLoginLimit(t *testing.T) {
	now := time.Now()
	var l limiter
	for range maxFailures {
		if w := l.take("a", now); w != 0 {
			t.Fatal("limited too early")
		}
	}
	if w := l.take("a", now.Add(time.Minute)); w != failureWindow-time.Minute {
		t.Errorf("wait %v", w)
	}
	if l.take("b", now) != 0 {
		t.Error("another client is limited too")
	}
	if l.take("a", now.Add(failureWindow)) != 0 {
		t.Error("still limited after the window")
	}
	l.reset("a")
	if len(l.clients) != 1 {
		t.Error("reset kept the client")
	}
	for a, want := range map[string]string{"192.0.2.1:9": "192.0.2.1", "[::ffff:192.0.2.1]:9": "192.0.2.1", "[2001:db8:0:1:2::3]:9": "2001:db8:0:1::/64"} {
		if got := clientKey(a); got != want {
			t.Errorf("clientKey(%s) = %s", a, got)
		}
	}
	// Even the right password is refused while limited.
	s := newService(t, t.TempDir(), Options{Password: pw})
	for range maxFailures {
		s.attempts.take(clientKey(home), time.Now())
	}
	var too TooManyAttempts
	if _, _, err := s.Login(t.Context(), pw, home); !errors.As(err, &too) {
		t.Errorf("not limited: %v", err)
	}
}
