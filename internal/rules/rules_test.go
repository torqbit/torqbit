package rules_test

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/torqbit/torqbit/internal/rules"
	builtin "github.com/torqbit/torqbit/rules"
)

func user(files ...string) fs.FS {
	m := fstest.MapFS{}
	for i := 0; i < len(files); i += 2 {
		m[files[i]] = &fstest.MapFile{Data: []byte(files[i+1])}
	}
	return m
}

func TestBuiltinRulesLoad(t *testing.T) {
	s, err := rules.Load(builtin.FS, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"AI-02", "CLOUD-01", "CLOUD-02", "CLOUD-03", "K8S-01", "K8S-02"} {
		if r := s.Get(id); r == nil || !r.Enabled {
			t.Errorf("rule %s missing or disabled", id)
		}
	}
	// The documented default must not drift.
	if v := s.Get("CLOUD-01").Param("avg_cpu_below_pct"); v != 5 {
		t.Errorf("idle VM threshold = %v, want 5", v)
	}
	text, err := s.Get("CLOUD-01").Trigger(7)
	if err != nil || !strings.HasPrefix(text, "Average CPU below 5% over 7 days.") {
		t.Errorf("trigger text %q, %v", text, err)
	}
}

func TestUserRulesOverride(t *testing.T) {
	s, err := rules.Load(builtin.FS, user(
		"vm.yaml", "id: CLOUD-01\nseverity: high\ntrigger: {params: {avg_cpu_below_pct: 8}}\n",
		"sub/ai.yml", "id: AI-02\nenabled: false\n",
		"empty.yaml", "# nothing\n",
		"notes.txt", "not a rule",
		"..2026_01_01/vm.yaml", "id: CLOUD-01\n", // ConfigMap volume internals
	))
	if err != nil {
		t.Fatal(err)
	}
	vm := s.Get("CLOUD-01")
	if vm.Severity != "high" || vm.Param("avg_cpu_below_pct") != 8 {
		t.Errorf("override not applied: %+v", vm)
	}
	if vm.Param("one_step_p95_below_pct") != 30 || vm.Title == "" || len(vm.Fixes) != 5 {
		t.Errorf("unmentioned fields changed: %+v", vm)
	}
	if s.Get("AI-02").Enabled {
		t.Error("AI-02 should be disabled")
	}
	if from, err := s.Override("CLOUD-01", "avg_cpu_below_pct", 5); err != nil || from != "vm.yaml" {
		t.Errorf("Override reported %q, %v", from, err)
	}
	if from, _ := s.Override("CLOUD-01", "one_step_p95_below_pct", 20); from != "" {
		t.Errorf("a built-in value is not a user value: %q", from)
	}
	// Loading must not leak user changes into the built-in rules.
	fresh, _ := rules.Load(builtin.FS, nil)
	if fresh.Get("CLOUD-01").Param("avg_cpu_below_pct") != 5 {
		t.Error("built-in rule was modified")
	}
}

func TestUserRulesRejectMistakes(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"unknown id":        {"id: CLOUD-99\n", "unknown rule id"},
		"no id":             {"severity: high\n", "id is required"},
		"unknown field":     {"id: CLOUD-01\nthreshold: 3\n", "threshold"},
		"unknown parameter": {"id: CLOUD-01\ntrigger: {params: {avg_cpu: 3}}\n", `no parameter "avg_cpu"`},
		"negative":          {"id: CLOUD-01\ntrigger: {params: {avg_cpu_below_pct: -1}}\n", ">= 0"},
		"severity":          {"id: CLOUD-01\nseverity: urgent\n", "severity"},
		"evaluator":         {"id: CLOUD-01\nevaluator: node-idle\n", "cannot be changed"},
		"unknown fix":       {"id: CLOUD-01\nfixes: {oracle: {action: x}}\n", `no fix "oracle"`},
		"bad template":      {"id: CLOUD-01\nfixes: {aws: {action: \"{{.id\"}}\n", "fixes.aws"},
		"bad trigger":       {"id: CLOUD-01\ntrigger: {text: \"{{.nope}}\"}\n", "trigger.text"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := rules.Load(builtin.FS, user("r.yaml", c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "r.yaml") {
				t.Errorf("error %v, want it to name r.yaml and contain %q", err, c.want)
			}
		})
	}
	if _, err := rules.Load(builtin.FS, user("a.yaml", "id: AI-02\n", "b.yaml", "id: AI-02\n")); err == nil {
		t.Error("two files for one rule accepted")
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"plain-1.x/y:z=1": "plain-1.x/y:z=1", "": "''", "a b": "'a b'", "it's; rm -rf /": `'it'\''s; rm -rf /'`} {
		if got := rules.ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
