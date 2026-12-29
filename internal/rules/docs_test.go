package rules_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/torqbit/torqbit/internal/audit"
)

// TestReference keeps docs/rules.md in step with the rule files.
func TestReference(t *testing.T) {
	raw, err := os.ReadFile("../../docs/rules.md")
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string]string{}
	for _, s := range strings.Split(string(raw), "\n### ")[1:] {
		id, _, _ := strings.Cut(s, " ")
		sections[id], _, _ = strings.Cut(s, "\n## ")
	}
	set, err := audit.LoadBuiltinRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range set.All() {
		doc := sections[r.ID]
		delete(sections, r.ID)
		if !strings.HasPrefix(doc, r.ID+" "+r.Title+"\n") {
			t.Errorf("no section %q", r.ID+" "+r.Title)
		}
		severity := "Severity: " + string(r.Severity) + "."
		if r.Severity == "auto" {
			severity = "Severity: from the saving."
		}
		if !strings.Contains(doc, severity) {
			t.Errorf("%s: want %q", r.ID, severity)
		}
		for name, v := range r.Params {
			if row := fmt.Sprintf("| `%s` | %v |", name, v); !strings.Contains(doc, row) {
				t.Errorf("%s: no row %q", r.ID, row)
			}
		}
		if got := strings.Count(doc, "\n| `"); got != len(r.Params) {
			t.Errorf("%s: %d parameters documented, want %d", r.ID, got, len(r.Params))
		}
	}
	for id := range sections {
		t.Errorf("%s is documented but does not exist", id)
	}
}
