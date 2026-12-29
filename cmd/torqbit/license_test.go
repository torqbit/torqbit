package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/torqbit/torqbit/internal/license"
)

func TestLicenseStatusCommand(t *testing.T) {
	t.Setenv("TORQBIT_LICENSE_FILE", "")
	if code, out, stderr := runCLI(t, "license", "status"); code != 0 || !strings.HasPrefix(out, "State:     none\n") || stderr != "" {
		t.Errorf("no license: exit %d, %q, %q", code, out, stderr)
	}
	bad := filepath.Join(t.TempDir(), "license")
	const secret = "torqbit-license-v1.c2VjcmV0.c2VjcmV0"
	if err := os.WriteFile(bad, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TORQBIT_LICENSE_FILE", bad)
	code, out, stderr := runCLI(t, "license", "status")
	if code != 1 || !strings.Contains(out, "State:     invalid\nProblem:   ") || strings.Contains(out+stderr, "c2VjcmV0") {
		t.Errorf("bad license: exit %d, %q, %q", code, out, stderr)
	}
	// A bad license must not get in the way of anything else.
	if code, _, stderr := runCLI(t, "audit", "--demo"); code != 0 || stderr != "" {
		t.Errorf("audit with a bad license: exit %d, %s", code, stderr)
	}
	for _, args := range [][]string{{"license"}, {"license", "install"}, {"license", "status", "--nope"}} {
		if code, _, _ := runCLI(t, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestPrintLicense(t *testing.T) {
	end := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &license.License{ID: "lic_example_0001", Customer: "Example\x1b[31m Corp", Features: []license.Feature{license.AuditLog, license.SSO},
		Limits: map[string]int{"clusters": 5}, ExpiresAt: end}
	var b bytes.Buffer
	code := printLicense(&b, license.Status{State: license.StateValid, License: l}, end.AddDate(0, 0, -365), true)
	want := `State:     valid
Customer:  Example[31m Corp
License:   lic_example_0001
Features:  audit_log, sso
Limits:    clusters 5 (not enforced)
Expires:   2028-01-01 (365 days left)
`
	if code != 0 || b.String() != want {
		t.Errorf("exit %d:\n%s", code, b.String())
	}
	for st, want := range map[license.State]int{license.StateNone: 0, license.StateValid: 0, license.StateGrace: 0,
		license.StateNotYetValid: 1, license.StateExpired: 1, license.StateInvalid: 1} {
		b.Reset()
		if got := printLicense(&b, license.Status{State: st}, end, false); got != want {
			t.Errorf("%s: exit %d, want %d", st, got, want)
		}
		if !strings.Contains(b.String(), "does not include enterprise features") {
			t.Errorf("%s: %q", st, b.String())
		}
	}
}
