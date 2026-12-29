// Package boundary checks that open-source code does not depend on ee/.
// See docs/design/ee-boundary-and-license.md.
package boundary

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const eePackage = "github.com/torqbit/torqbit/ee"

// violations lists imports of ee/ from outside it. The one exception is a
// file in cmd/torqbit that is only built with -tags ee.
func violations(repo fs.FS) ([]string, error) {
	var out []string
	err := fs.WalkDir(repo, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == "ee" || d.Name() == "testdata" || d.Name() == "node_modules" || (p != "." && strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if path.Ext(p) != ".go" {
			return nil
		}
		src, err := fs.ReadFile(repo, p)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		eeOnly := false
		for _, g := range f.Comments {
			for _, c := range g.List {
				eeOnly = eeOnly || (c.Pos() < f.Package && c.Text == "//go:build ee")
			}
		}
		for _, i := range f.Imports {
			name, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			if name != eePackage && !strings.HasPrefix(name, eePackage+"/") {
				continue
			}
			if path.Dir(p) == "cmd/torqbit" && eeOnly {
				continue
			}
			out = append(out, fmt.Sprintf("%s imports %s", p, name))
		}
		return nil
	})
	return out, err
}

func TestCoreDoesNotImportEE(t *testing.T) {
	if _, err := os.Stat("../../go.mod"); err != nil {
		t.Fatalf("not at the expected place in the repository: %v", err)
	}
	got, err := violations(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range got {
		t.Errorf("%s; only a cmd/torqbit file with \"//go:build ee\" may do that", v)
	}
}

func TestViolations(t *testing.T) {
	const imp = "import _ \"" + eePackage + "/sso\"\n"
	for name, c := range map[string]struct {
		file, src string
		bad       bool
	}{
		"core package":             {"internal/audit/a.go", "package audit\n" + imp, true},
		"core package with tag":    {"internal/audit/a.go", "//go:build ee\n\npackage audit\n" + imp, true},
		"core test":                {"internal/audit/a_test.go", "package audit\n" + imp, true},
		"root of ee":               {"rules/a.go", "package rules\nimport _ \"" + eePackage + "\"\n", true},
		"command without tag":      {"cmd/torqbit/ee.go", "package main\n" + imp, true},
		"command with loose tag":   {"cmd/torqbit/ee.go", "//go:build ee || linux\n\npackage main\n" + imp, true},
		"command with negated tag": {"cmd/torqbit/ee.go", "//go:build !ee\n\npackage main\n" + imp, true},
		"tag after package clause": {"cmd/torqbit/ee.go", "package main\n\n//go:build ee\n" + imp, true},
		"command with tag":         {"cmd/torqbit/ee.go", "//go:build ee\n\npackage main\n" + imp, false},
		"inside ee":                {"ee/sso/a.go", "package sso\n" + imp, false},
		"similar name":             {"internal/a/a.go", "package a\nimport _ \"" + eePackage + "k\"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := violations(fstest.MapFS{c.file: &fstest.MapFile{Data: []byte(c.src)}})
			if err != nil {
				t.Fatal(err)
			}
			if (len(got) > 0) != c.bad {
				t.Errorf("violations: %v", got)
			}
		})
	}
}
