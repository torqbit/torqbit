package license

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	start = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	end   = time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
)

type signer struct {
	priv ed25519.PrivateKey
	keys map[string]ed25519.PublicKey
}

func newSigner(t *testing.T) signer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := ed25519.GenerateKey(nil)
	return signer{priv, map[string]ed25519.PublicKey{"test": pub, "other": other}}
}

func (s signer) raw(payload string) string {
	signed := prefix + "." + base64.RawURLEncoding.EncodeToString([]byte(payload))
	return signed + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(s.priv, []byte(signed)))
}

// token signs a good payload with some fields changed; nil removes one.
func (s signer) token(t *testing.T, change map[string]any) string {
	t.Helper()
	p := map[string]any{"id": "lic_1", "key_id": "test", "customer": "Example Corp", "features": []string{"sso", "audit_log"},
		"limits": map[string]int{"clusters": 5}, "issued_at": start, "not_before": start, "expires_at": end}
	maps.Copy(p, change)
	maps.DeleteFunc(p, func(_ string, v any) bool { return v == nil })
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return s.raw(string(b))
}

func TestParse(t *testing.T) {
	s := newSigner(t)
	l, err := parse("\n "+s.token(t, map[string]any{"features": []string{"sso", "from_the_future", "audit_log", "sso"}, "new_field": 1, "not_before": nil})+" \n", s.keys)
	if err != nil {
		t.Fatal(err)
	}
	if l.Customer != "Example Corp" || !slices.Equal(l.Features, []Feature{AuditLog, SSO}) || l.Limits["clusters"] != 5 || !l.NotBefore.Equal(start) {
		t.Errorf("%+v", l)
	}
}

func TestParseRejects(t *testing.T) {
	s, stranger := newSigner(t), newSigner(t)
	good := s.token(t, nil)
	parts := strings.Split(good, ".")
	flip := func(x string) string { // change the first character
		c := byte('A')
		if x[0] == c {
			c = 'B'
		}
		return string(c) + x[1:]
	}
	for name, c := range map[string]struct {
		token string
		want  error
	}{
		"empty":               {"", errFormat},
		"garbage":             {"hello", errFormat},
		"no signature":        {parts[0] + "." + parts[1], errFormat},
		"extra part":          {good + ".x", errFormat},
		"other version":       {"torqbit-license-v2." + parts[1] + "." + parts[2], errFormat},
		"padded":              {good + "==", errFormat},
		"line break inside":   {parts[0] + "." + parts[1][:8] + "\n" + parts[1][8:] + "." + parts[2], errFormat},
		"short signature":     {parts[0] + "." + parts[1] + ".AAAA", errFormat},
		"oversized":           {good + strings.Repeat("A", maxToken), errTooLarge},
		"tampered payload":    {parts[0] + "." + flip(parts[1]) + "." + parts[2], errSignature},
		"tampered signature":  {parts[0] + "." + parts[1] + "." + flip(parts[2]), errSignature},
		"wrong key":           {stranger.token(t, nil), errSignature},
		"not JSON":            {s.raw("hello"), errContent},
		"trailing data":       {s.raw("{}{}"), errContent},
		"wrong type":          {s.token(t, map[string]any{"expires_at": "soon"}), errContent},
		"key_id of other key": {s.token(t, map[string]any{"key_id": "other"}), errContent},
		"no key_id":           {s.token(t, map[string]any{"key_id": nil}), errContent},
		"no id":               {s.token(t, map[string]any{"id": nil}), errFields},
		"no customer":         {s.token(t, map[string]any{"customer": nil}), errFields},
		"no features":         {s.token(t, map[string]any{"features": nil}), errFields},
		"no issue date":       {s.token(t, map[string]any{"issued_at": nil}), errFields},
		"no expiry":           {s.token(t, map[string]any{"expires_at": nil}), errFields},
		"ends before start":   {s.token(t, map[string]any{"expires_at": start}), errDates},
	} {
		t.Run(name, func(t *testing.T) {
			if l, err := parse(c.token, s.keys); err != c.want || l != nil {
				t.Errorf("got %v, %v; want %v", l, err, c.want)
			}
		})
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStateBoundaries(t *testing.T) {
	s := newSigner(t)
	path := filepath.Join(t.TempDir(), "license")
	write(t, path, s.token(t, nil))
	var now time.Time
	m := open(path, s.keys, func() time.Time { return now }, slog.New(slog.DiscardHandler))
	for _, c := range []struct {
		at     time.Time
		want   State
		on     bool
		notice bool
	}{
		{start.Add(-time.Nanosecond), StateNotYetValid, false, true},
		{start, StateValid, true, false},
		{end.Add(-renewNotice - time.Nanosecond), StateValid, true, false},
		{end.Add(-renewNotice), StateValid, true, true},
		{end.Add(-time.Nanosecond), StateValid, true, true},
		{end, StateGrace, true, true},
		{end.Add(GracePeriod - time.Nanosecond), StateGrace, true, true},
		{end.Add(GracePeriod), StateExpired, false, true},
	} {
		now = c.at
		st := m.Status()
		if st.State != c.want || m.Has(SSO) != c.on || (st.Notice != "") != c.notice {
			t.Errorf("%s: state %s, Has %v, notice %q", c.at, st.State, m.Has(SSO), st.Notice)
		}
		if m.Has(Chargeback) || m.Has("from_the_future") {
			t.Errorf("%s: has a feature that is not licensed", c.at)
		}
	}
}

func TestReload(t *testing.T) {
	s := newSigner(t)
	path := filepath.Join(t.TempDir(), "license")
	now := start
	var log bytes.Buffer
	m := open(path, s.keys, func() time.Time { return now }, slog.New(slog.NewTextHandler(&log, nil)))
	if st := m.Status(); st.State != StateInvalid || st.Problem == "" || m.Has(SSO) {
		t.Fatalf("missing file: %+v", st)
	}

	first := s.token(t, nil)
	write(t, path, first)
	m.Reload()
	if st := m.Status(); st.State != StateValid || st.Problem != "" || !m.Has(SSO) {
		t.Fatalf("after adding the file: %+v", st)
	}

	second := s.token(t, map[string]any{"id": "lic_2", "features": []string{"alerts"}})
	write(t, path, second)
	m.Reload()
	if m.Has(SSO) || !m.Has(Alerts) {
		t.Fatal("the new license is not in use")
	}

	// A broken file keeps the license, and warns once.
	log.Reset()
	bad := second[:len(second)-4]
	write(t, path, bad)
	m.Reload()
	m.Reload()
	if st := m.Status(); st.State != StateValid || st.Problem == "" || !m.Has(Alerts) {
		t.Fatalf("after a broken file: %+v", st)
	}
	if n := strings.Count(log.String(), "cannot use the license file"); n != 1 {
		t.Errorf("warned %d times", n)
	}
	// ... but not beyond its own expiry.
	now = end.Add(GracePeriod)
	m.Reload()
	if m.Has(Alerts) || m.Status().State != StateExpired {
		t.Error("a broken file extends the license")
	}
	for _, tok := range []string{first, second, bad} {
		for _, part := range strings.Split(tok, ".")[1:] {
			if strings.Contains(log.String(), part) || strings.Contains(m.Status().Problem, part) {
				t.Error("part of a token was logged")
			}
		}
	}
}

func TestNoLicense(t *testing.T) {
	m := Open("", nil)
	m.Run(t.Context()) // returns at once
	if st := m.Status(); st.State != StateNone || st.Problem != "" || m.Has(SSO) {
		t.Errorf("%+v", st)
	}
}

// An all-zero or otherwise low-order key would accept forged signatures.
func TestEmbeddedKeysRejectTrivialForgery(t *testing.T) {
	forged := make([]byte, ed25519.SignatureSize)
	for id, k := range publicKeys {
		if bytes.Equal(k, make([]byte, ed25519.PublicKeySize)) {
			t.Errorf("key %s is all zero", id)
		}
		for range 64 {
			forged[0]++
			if ed25519.Verify(k, forged, forged) {
				t.Errorf("key %s accepts a forged signature", id)
			}
		}
	}
}
