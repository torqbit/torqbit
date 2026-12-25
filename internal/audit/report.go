package audit

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
)

// Output formats.
const (
	FormatTable    = "table"
	FormatJSON     = "json"
	FormatMarkdown = "markdown"
)

// Render writes the summary in the requested format. When withPatches is set,
// table and markdown output include patches and commands; JSON always
// includes actions.
func Render(w io.Writer, s *AuditSummary, format string, withPatches bool) error {
	switch format {
	case "", FormatTable:
		if err := RenderTable(w, s); err != nil {
			return err
		}
		if withPatches {
			fmt.Fprintln(w)
			return RenderPatches(w, s)
		}
		return nil
	case FormatJSON:
		return RenderJSON(w, s)
	case FormatMarkdown, "md":
		return RenderMarkdown(w, s, withPatches)
	default:
		return fmt.Errorf("unknown output format %q (want table, json or markdown)", format)
	}
}

// RenderJSON writes indented JSON.
func RenderJSON(w io.Writer, s *AuditSummary) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// RenderTable writes a human-readable terminal report.
func RenderTable(w io.Writer, s *AuditSummary) error {
	title := "Torqbit Cost Audit"
	if s.Demo {
		title += " (demo data)"
	}
	fmt.Fprintf(w, "%s  -  %s\n", title, s.GeneratedAt.Format("2006-01-02 15:04 MST"))
	fmt.Fprintf(w, "Potential savings: %s/month (%s/year) across %d findings; affected spend %s/month\n\n",
		usd(s.TotalMonthlySavingsUSD), usd(s.TotalMonthlySavingsUSD*12), len(s.Findings), usd(s.TotalMonthlyCostUSD))

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PROVIDER\tSTATUS\tFINDINGS\tSAVINGS/MO\tNOTE")
	for _, p := range s.Providers {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", p.Provider, p.Status, p.Findings, usd(s.SavingsByProvider[p.Provider]), truncate(p.Message, 70))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(s.Findings) == 0 {
		fmt.Fprintln(w, "\nNo waste found above the reporting threshold.")
		return nil
	}
	fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tSEV\tPROVIDER\tCATEGORY\tRESOURCE\tCURRENT\tRECOMMENDED\tUTILIZATION\tSAVINGS/MO")
	for i, f := range s.Findings {
		res := f.ResourceName
		if res == "" {
			res = f.ResourceID
		}
		if f.Namespace != "" {
			res = f.Namespace + "/" + res
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", i+1, sevMark(f.Severity), f.Provider, f.Category,
			truncate(res, 48), truncate(f.Current, 30), truncate(f.Recommended, 30), truncate(f.Utilization, 34), usd(f.MonthlySavingsUSD))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nTOTAL: %s/month\n", usd(s.TotalMonthlySavingsUSD))
	fmt.Fprintln(w, "Run with --generate-patches for YAML diffs and CLI commands, or --output json for automation.")
	return nil
}

// RenderMarkdown writes a report suitable for a PR comment or wiki page.
func RenderMarkdown(w io.Writer, s *AuditSummary, withPatches bool) error {
	b := &strings.Builder{}
	fmt.Fprintf(b, "# Torqbit Cost Audit%s\n\n", map[bool]string{true: " (demo data)"}[s.Demo])
	fmt.Fprintf(b, "_Generated %s_\n\n", s.GeneratedAt.Format("2006-01-02 15:04 MST"))
	fmt.Fprintf(b, "**Potential savings: %s/month (%s/year)** across %d findings.\n\n", usd(s.TotalMonthlySavingsUSD), usd(s.TotalMonthlySavingsUSD*12), len(s.Findings))

	b.WriteString("## Savings by category\n\n| Category | Savings / month |\n|---|---:|\n")
	for _, c := range sortedKeys(s.SavingsByCategory) {
		fmt.Fprintf(b, "| %s | %s |\n", c, usd(s.SavingsByCategory[c]))
	}
	b.WriteString("\n## Providers\n\n| Provider | Status | Findings | Savings / month | Note |\n|---|---|---:|---:|---|\n")
	for _, p := range s.Providers {
		fmt.Fprintf(b, "| %s | %s | %d | %s | %s |\n", p.Provider, p.Status, p.Findings, usd(s.SavingsByProvider[p.Provider]), mdEscape(p.Message))
	}
	b.WriteString("\n## Findings\n\n| # | Severity | Provider | Resource | Current | Recommended | Utilization | Savings / month |\n|---:|---|---|---|---|---|---|---:|\n")
	for i, f := range s.Findings {
		res := f.ResourceName
		if res == "" {
			res = f.ResourceID
		}
		if f.Namespace != "" {
			res = f.Namespace + "/" + res
		}
		fmt.Fprintf(b, "| %d | %s | %s | `%s` | %s | %s | %s | %s |\n", i+1, f.Severity, f.Provider, mdEscape(res),
			mdEscape(f.Current), mdEscape(f.Recommended), mdEscape(f.Utilization), usd(f.MonthlySavingsUSD))
	}
	if withPatches {
		b.WriteString("\n## Remediation\n\n")
		for _, pf := range GeneratePatches(s) {
			lang := "bash"
			if strings.HasSuffix(pf.Path, ".diff") {
				lang = "diff"
			}
			fmt.Fprintf(b, "### `%s`\n\n```%s\n%s```\n\n", pf.Path, lang, pf.Content)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// PatchFile is one generated remediation artifact.
type PatchFile struct {
	Path    string
	Content string
}

// GeneratePatches builds one unified diff per Kubernetes workload and one
// shell script with every cloud CLI command.
func GeneratePatches(s *AuditSummary) []PatchFile {
	type wl struct{ ns, kind, name string }
	byWorkload := map[wl][]*K8sPatch{}
	var order []wl
	var script strings.Builder
	script.WriteString("#!/usr/bin/env bash\n# Generated by torqbit audit. Review every command before running it.\n# Commands marked DESTRUCTIVE delete resources; snapshots are taken first.\nset -euo pipefail\n")
	cmdCount := 0
	for _, f := range s.Findings {
		for _, a := range f.Actions {
			switch {
			case a.Kind == ActionK8sPatch && a.Patch != nil:
				k := wl{a.Patch.Namespace, a.Patch.Kind, a.Patch.Name}
				if _, ok := byWorkload[k]; !ok {
					order = append(order, k)
				}
				byWorkload[k] = append(byWorkload[k], a.Patch)
			case a.Command != "":
				cmdCount++
				tag := ""
				if a.Destructive {
					tag = " [DESTRUCTIVE]"
				}
				fmt.Fprintf(&script, "\n# %s%s — saves %s/month\n# %s\n%s\n", f.ID, tag, usd(f.MonthlySavingsUSD), a.Description, a.Command)
			}
		}
	}
	var out []PatchFile
	for _, k := range order {
		patches := byWorkload[k]
		sort.Slice(patches, func(i, j int) bool { return patches[i].Container < patches[j].Container })
		before := workloadYAML(k.ns, k.kind, k.name, patches, false)
		after := workloadYAML(k.ns, k.kind, k.name, patches, true)
		path := fmt.Sprintf("k8s/%s/%s-%s.diff", k.ns, strings.ToLower(k.kind), k.name)
		var c strings.Builder
		fmt.Fprintf(&c, "# Apply with:\n#   %s\n", strategicPatchCommand(k.ns, k.kind, k.name, patches))
		c.WriteString(UnifiedDiff(before, after, "a/"+strings.TrimSuffix(path, ".diff")+".yaml", "b/"+strings.TrimSuffix(path, ".diff")+".yaml", 3))
		out = append(out, PatchFile{Path: path, Content: c.String()})
	}
	if cmdCount > 0 {
		out = append(out, PatchFile{Path: "remediation.sh", Content: script.String()})
	}
	return out
}

// RenderPatches prints all patches to w.
func RenderPatches(w io.Writer, s *AuditSummary) error {
	files := GeneratePatches(s)
	if len(files) == 0 {
		_, err := fmt.Fprintln(w, "No patches to generate.")
		return err
	}
	for _, pf := range files {
		if _, err := fmt.Fprintf(w, "==> %s <==\n%s\n", pf.Path, pf.Content); err != nil {
			return err
		}
	}
	return nil
}

// WritePatches writes patches under dir, creating subdirectories.
func WritePatches(dir string, s *AuditSummary) ([]string, error) {
	var written []string
	for _, pf := range GeneratePatches(s) {
		p := filepath.Join(dir, filepath.FromSlash(pf.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return written, err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(pf.Content), mode); err != nil {
			return written, err
		}
		written = append(written, p)
	}
	return written, nil
}

func workloadYAML(ns, kind, name string, patches []*K8sPatch, recommended bool) []string {
	api := "apps/v1"
	lines := []string{
		"apiVersion: " + api,
		"kind: " + kind,
		"metadata:",
		"  name: " + name,
		"  namespace: " + ns,
		"spec:",
		"  template:",
		"    spec:",
		"      containers:",
	}
	for _, p := range patches {
		r := p.Current
		if recommended {
			r = p.Recommended
		}
		lines = append(lines,
			"      - name: "+p.Container,
			"        resources:",
			"          requests:",
			fmt.Sprintf("            cpu: %q", FormatCPU(r.CPUMilli)),
			fmt.Sprintf("            memory: %q", FormatMem(r.MemoryMiB)),
		)
	}
	return lines
}

func strategicPatchCommand(ns, kind, name string, patches []*K8sPatch) string {
	type req struct {
		CPU    string `json:"cpu"`
		Memory string `json:"memory"`
	}
	type ctr struct {
		Name      string `json:"name"`
		Resources struct {
			Requests req `json:"requests"`
		} `json:"resources"`
	}
	cs := make([]ctr, 0, len(patches))
	for _, p := range patches {
		c := ctr{Name: p.Container}
		c.Resources.Requests = req{FormatCPU(p.Recommended.CPUMilli), FormatMem(p.Recommended.MemoryMiB)}
		cs = append(cs, c)
	}
	body := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": cs}}}}
	j, _ := json.Marshal(body)
	return fmt.Sprintf("kubectl -n %s patch %s %s --type strategic -p %s", shellQuote(ns), strings.ToLower(kind), shellQuote(name), shellQuote(string(j)))
}

// UnifiedDiff returns a unified diff of a and b with n lines of context.
// It returns "" when the inputs are identical.
func UnifiedDiff(a, b []string, fromName, toName string, n int) string {
	ops := diffOps(a, b)
	// Find hunks: ranges of ops containing changes, expanded by context.
	type hunk struct{ start, end int } // indices into ops, [start,end)
	var hunks []hunk
	for i := 0; i < len(ops); i++ {
		if ops[i].kind == ' ' {
			continue
		}
		start := max(i-n, 0)
		j := i
		for j < len(ops) {
			if ops[j].kind != ' ' {
				j++
				continue
			}
			// count run of equal lines
			k := j
			for k < len(ops) && ops[k].kind == ' ' {
				k++
			}
			if k == len(ops) || k-j > 2*n {
				break
			}
			j = k
		}
		end := min(j+n, len(ops))
		if len(hunks) > 0 && start <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = end
		} else {
			hunks = append(hunks, hunk{start, end})
		}
		i = j
	}
	if len(hunks) == 0 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", fromName, toName)
	for _, h := range hunks {
		aStart, bStart, aLen, bLen := 0, 0, 0, 0
		// line numbers of the first op in the hunk
		for _, op := range ops[:h.start] {
			if op.kind != '+' {
				aStart++
			}
			if op.kind != '-' {
				bStart++
			}
		}
		for _, op := range ops[h.start:h.end] {
			if op.kind != '+' {
				aLen++
			}
			if op.kind != '-' {
				bLen++
			}
		}
		fmt.Fprintf(&sb, "@@ -%s +%s @@\n", hunkRange(aStart, aLen), hunkRange(bStart, bLen))
		for _, op := range ops[h.start:h.end] {
			sb.WriteByte(op.kind)
			sb.WriteString(op.line)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func hunkRange(start, length int) string {
	if length == 0 {
		return fmt.Sprintf("%d,0", start)
	}
	if length == 1 {
		return fmt.Sprintf("%d", start+1)
	}
	return fmt.Sprintf("%d,%d", start+1, length)
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
}

// diffOps computes an LCS-based edit script. Inputs are small manifests, so
// the O(n*m) table is fine.
func diffOps(a, b []string) []diffOp {
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}

func usd(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	whole := int64(v)
	cents := int64((v-float64(whole))*100 + 0.5)
	if cents == 100 {
		whole++
		cents = 0
	}
	s := fmt.Sprintf("%d", whole)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	sign := ""
	if neg {
		sign = "-"
	}
	return fmt.Sprintf("%s$%s.%02d", sign, out, cents)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func sevMark(s Severity) string {
	switch s {
	case SeverityHigh:
		return "HIGH"
	case SeverityMedium:
		return "MED"
	default:
		return "LOW"
	}
}

func mdEscape(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

func sortedKeys[K ~string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}
