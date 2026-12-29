package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

// volatile parts of the output: generation time, scan durations and the date
// in the name of the final RDS snapshot.
var volatile = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`"generated_at": "[^"]+"`), `"generated_at": "TIME"`},
	{regexp.MustCompile(`"duration_ns": \d+`), `"duration_ns": 0`},
	{regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2} UTC`), `TIME`},
	{regexp.MustCompile(`torqbit-final-\d{8}`), `torqbit-final-DATE`},
}

func normalize(s string) []byte {
	for _, v := range volatile {
		s = v.re.ReplaceAllString(s, v.with)
	}
	return []byte(s)
}

// TestDemoOutputIsUnchanged compares every output format with files recorded
// before audit rules moved into YAML. A diff here is a change users will see.
func TestDemoOutputIsUnchanged(t *testing.T) {
	dir, err := filepath.Abs("testdata/golden")
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"demo.table.txt":   {"audit", "--demo"},
		"demo.json":        {"audit", "--demo", "--output", "json"},
		"demo.md":          {"audit", "--demo", "--output", "markdown", "--generate-patches"},
		"demo.patches.txt": {"audit", "--demo", "--generate-patches"},
		"demo.min-300.txt": {"audit", "--demo", "--min-savings", "300"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, stderr := runCLI(t, args...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			got, path := normalize(out), filepath.Join(dir, name)
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("output differs from %s:\n%s", name, got)
			}
		})
	}
}
