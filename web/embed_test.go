//go:build ui

package web

import (
	"io/fs"
	"regexp"
	"testing"
)

// The embedded page must be complete, and must not load anything from
// elsewhere.
func TestEmbeddedUI(t *testing.T) {
	page, err := fs.ReadFile(Files(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	refs := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllSubmatch(page, -1)
	if len(refs) < 2 {
		t.Fatalf("page refers to %d files:\n%s", len(refs), page)
	}
	for _, r := range refs {
		p := string(r[1])
		if p[0] != '/' || (len(p) > 1 && p[1] == '/') {
			t.Errorf("%s is not on this server", p)
			continue
		}
		if _, err := fs.Stat(Files(), p[1:]); err != nil {
			t.Error(err)
		}
	}
	if m, _ := fs.Glob(Files(), "licenses/*"); len(m) < 3 {
		t.Errorf("font and package licenses are missing: %v", m)
	}
}
