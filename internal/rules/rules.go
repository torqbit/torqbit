// Package rules loads audit rules from YAML. A rule describes what to look
// for, its thresholds, how savings are estimated and how to fix a finding.
// The detection algorithm itself is Go code in internal/audit, named by the
// rule's evaluator field.
//
// Built-in rules are embedded (see the top-level rules directory). A user
// rules directory can change the thresholds, texts, severity and fixes of a
// built-in rule, or disable it, by repeating its id with only the fields to
// change.
package rules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

// SeverityAuto derives severity from the estimated monthly saving.
const SeverityAuto = "auto"

var severities = []string{SeverityAuto, "low", "medium", "high"}

// Rule is one audit rule.
type Rule struct {
	ID          string
	Area        string
	Severity    string
	Title       string
	Description string
	Evaluator   string
	Enabled     bool
	Savings     string
	// TriggerText is a template over the parameters and lookback_days.
	TriggerText string
	Params      map[string]float64
	Fixes       map[string]Fix

	// changedBy records the file that last set each parameter ("" = built-in).
	changedBy map[string]string
}

// Fix is a remediation template. Values are inserted with {{.name}}; use
// {{quote .name}} for anything a user chose, to make it shell-safe.
type Fix struct {
	Action      string `yaml:"action"`
	Command     string `yaml:"command"`
	Destructive bool   `yaml:"destructive"`
}

// file is the YAML form. Pointers tell "absent" from "empty" in user files.
type file struct {
	ID          string  `yaml:"id"`
	Area        string  `yaml:"area"`
	Severity    *string `yaml:"severity"`
	Title       *string `yaml:"title"`
	Description *string `yaml:"description"`
	Evaluator   string  `yaml:"evaluator"`
	Enabled     *bool   `yaml:"enabled"`
	Savings     *string `yaml:"savings"`
	Trigger     struct {
		Text   *string            `yaml:"text"`
		Params map[string]float64 `yaml:"params"`
	} `yaml:"trigger"`
	Fixes map[string]Fix `yaml:"fixes"`
}

// Set is a loaded collection of rules.
type Set struct {
	rules []*Rule
	byID  map[string]*Rule
}

// Load reads built-in rules and, when user is not nil, applies the files in
// the user rules directory on top.
func Load(builtin, user fs.FS) (*Set, error) {
	s := &Set{byID: map[string]*Rule{}}
	files, err := readAll(builtin)
	if err != nil {
		return nil, fmt.Errorf("built-in rules: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f := files[name]
		if s.byID[f.ID] != nil {
			return nil, fmt.Errorf("built-in rule %s: duplicate id %s", name, f.ID)
		}
		r := &Rule{ID: f.ID, Area: f.Area, Severity: SeverityAuto, Evaluator: f.Evaluator, Enabled: true,
			Params: map[string]float64{}, Fixes: map[string]Fix{}, changedBy: map[string]string{}}
		maps.Copy(r.Params, f.Trigger.Params)
		maps.Copy(r.Fixes, f.Fixes)
		r.apply(f)
		if err := r.validate(); err != nil {
			return nil, fmt.Errorf("built-in rule %s: %w", name, err)
		}
		s.rules = append(s.rules, r)
		s.byID[r.ID] = r
	}
	slices.SortFunc(s.rules, func(a, b *Rule) int { return strings.Compare(a.ID, b.ID) })
	if user == nil {
		return s, nil
	}
	if files, err = readAll(user); err != nil {
		return nil, fmt.Errorf("user rules: %w", err)
	}
	seen := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f := files[name]
		if other, dup := seen[f.ID]; dup {
			return nil, fmt.Errorf("user rules: %s and %s both change rule %s", other, name, f.ID)
		}
		seen[f.ID] = name
		if err := s.applyUser(name, f); err != nil {
			return nil, fmt.Errorf("user rule %s: %w", name, err)
		}
	}
	return s, nil
}

func (s *Set) applyUser(name string, f file) error {
	r := s.byID[f.ID]
	switch {
	case r == nil:
		return fmt.Errorf("unknown rule id %q (user files can change built-in rules, not add new ones)", f.ID)
	case f.Evaluator != "" && f.Evaluator != r.Evaluator:
		return fmt.Errorf("evaluator of %s cannot be changed", r.ID)
	case f.Area != "" && f.Area != r.Area:
		return fmt.Errorf("area of %s cannot be changed", r.ID)
	}
	for _, k := range slices.Sorted(maps.Keys(f.Trigger.Params)) {
		if _, ok := r.Params[k]; !ok {
			return fmt.Errorf("%s has no parameter %q (known: %s)", r.ID, k, strings.Join(slices.Sorted(maps.Keys(r.Params)), ", "))
		}
		r.Params[k] = f.Trigger.Params[k]
		r.changedBy[k] = name
	}
	for _, k := range slices.Sorted(maps.Keys(f.Fixes)) {
		if _, ok := r.Fixes[k]; !ok {
			return fmt.Errorf("%s has no fix %q (known: %s)", r.ID, k, strings.Join(slices.Sorted(maps.Keys(r.Fixes)), ", "))
		}
		r.Fixes[k] = f.Fixes[k]
	}
	r.apply(f)
	return r.validate()
}

func (r *Rule) apply(f file) {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&r.Severity, f.Severity)
	set(&r.Title, f.Title)
	set(&r.Description, f.Description)
	set(&r.Savings, f.Savings)
	set(&r.TriggerText, f.Trigger.Text)
	if f.Enabled != nil {
		r.Enabled = *f.Enabled
	}
}

func (r *Rule) validate() error {
	for name, v := range map[string]string{"id": r.ID, "area": r.Area, "title": r.Title, "description": r.Description,
		"evaluator": r.Evaluator, "savings": r.Savings, "trigger.text": r.TriggerText} {
		if v == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	if !slices.Contains(severities, r.Severity) {
		return fmt.Errorf("severity %q must be one of %s", r.Severity, strings.Join(severities, ", "))
	}
	for k, v := range r.Params {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return fmt.Errorf("trigger.params.%s must be a number >= 0", k)
		}
	}
	if len(r.Fixes) == 0 {
		return errors.New("at least one fix is required")
	}
	for name, f := range r.Fixes {
		if f.Action == "" {
			return fmt.Errorf("fixes.%s.action is required", name)
		}
		for _, t := range []string{f.Action, f.Command} {
			if _, err := parse(t); err != nil {
				return fmt.Errorf("fixes.%s: %w", name, err)
			}
		}
	}
	_, err := r.Trigger(7)
	return err
}

// readAll parses every .yaml and .yml file. Names starting with a dot are
// skipped, which also skips the ..data directories of ConfigMap volumes.
func readAll(fsys fs.FS) (map[string]file, error) {
	out := map[string]file{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != "." && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ext := path.Ext(p); d.IsDir() || ext != ".yaml" && ext != ".yml" {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		var f file
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&f); err != nil {
			if errors.Is(err, io.EOF) {
				return nil // empty file
			}
			return fmt.Errorf("%s: %w", p, err)
		}
		if f.ID == "" {
			return fmt.Errorf("%s: id is required", p)
		}
		out[p] = f
		return nil
	})
	return out, err
}

// All returns the rules ordered by id.
func (s *Set) All() []*Rule { return s.rules }

// Get returns a rule by id, or nil.
func (s *Set) Get(id string) *Rule { return s.byID[id] }

// Override sets a parameter from the main configuration, which wins over
// rule files. It returns the user rule file whose different value was
// replaced, or "".
func (s *Set) Override(id, param string, v float64) (replaced string, err error) {
	r := s.byID[id]
	if r == nil {
		return "", fmt.Errorf("unknown rule %q", id)
	}
	old, ok := r.Params[param]
	if !ok {
		return "", fmt.Errorf("rule %s has no parameter %q", id, param)
	}
	if old != v {
		replaced = r.changedBy[param]
	}
	r.Params[param] = v
	delete(r.changedBy, param)
	return replaced, nil
}

// Param returns a parameter. It panics on an unknown name, which is a
// mismatch between an evaluator and its embedded rule file.
func (r *Rule) Param(name string) float64 {
	v, ok := r.Params[name]
	if !ok {
		panic(fmt.Sprintf("rule %s has no parameter %q", r.ID, name))
	}
	return v
}

// Trigger renders the trigger text with the current thresholds.
func (r *Rule) Trigger(lookbackDays int) (string, error) {
	data := map[string]float64{"lookback_days": float64(lookbackDays)}
	maps.Copy(data, r.Params)
	s, err := render(r.TriggerText, data)
	if err != nil {
		return "", fmt.Errorf("trigger.text: %w", err)
	}
	return s, nil
}

// Render fills the fix templates.
func (f Fix) Render(vars map[string]string) (action, command string, err error) {
	if action, err = render(f.Action, vars); err != nil {
		return "", "", err
	}
	command, err = render(f.Command, vars)
	return action, command, err
}

func parse(text string) (*template.Template, error) {
	return template.New("").Option("missingkey=error").Funcs(template.FuncMap{"quote": ShellQuote}).Parse(text)
}

func render(text string, data any) (string, error) {
	t, err := parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// ShellQuote single-quotes s for POSIX shells unless it is already safe.
func ShellQuote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
