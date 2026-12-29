package main

import (
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/torqbit/torqbit/internal/license"
)

const licenseUsage = `Usage:
  torqbit license status [flags]   Show the enterprise license, if any
`

func cmdLicense(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, licenseUsage)
		return 2
	}
	switch args[0] {
	case "status":
	case "help", "-h", "--help":
		fmt.Fprint(stdout, licenseUsage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command \"license %s\"\n\n%s", args[0], licenseUsage)
		return 2
	}
	fs := flag.NewFlagSet("license status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c common
	c.register(fs, "error") // the output already says what is wrong
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	cfg, log, err := c.load()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return printLicense(stdout, license.Open(cfg.Server.LicenseFile, log).Status(), time.Now(), enterpriseBuild)
}

// printLicense returns the exit code: 1 if a license is configured but its
// features are off.
func printLicense(w io.Writer, st license.Status, now time.Time, enterprise bool) int {
	line := func(k, v string) { fmt.Fprintf(w, "%-10s %s\n", k+":", v) }
	line("State", string(st.State))
	if l := st.License; l != nil {
		line("Customer", oneLine(l.Customer))
		line("License", oneLine(l.ID))
		var names []string
		for _, f := range l.Features {
			names = append(names, string(f))
		}
		line("Features", strings.Join(names, ", "))
		var limits []string
		for k, v := range l.Limits {
			limits = append(limits, fmt.Sprintf("%s %d", oneLine(k), v))
		}
		if len(limits) > 0 {
			slices.Sort(limits)
			line("Limits", strings.Join(limits, ", ")+" (not enforced)")
		}
		expires := l.ExpiresAt.UTC().Format(time.DateOnly)
		if l.ExpiresAt.After(now) {
			expires += fmt.Sprintf(" (%d days left)", license.DaysLeft(l.ExpiresAt, now))
		}
		line("Expires", expires)
	}
	if st.Problem != "" {
		line("Problem", st.Problem)
	}
	if st.Notice != "" {
		fmt.Fprintf(w, "\n%s\n", st.Notice)
	}
	if !enterprise {
		fmt.Fprint(w, "\nThis build does not include enterprise features.\n")
	}
	switch st.State {
	case license.StateNone, license.StateValid, license.StateGrace:
		return 0
	}
	return 1
}

// oneLine drops control characters, so text from a file cannot affect the
// terminal.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}
