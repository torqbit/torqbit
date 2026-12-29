package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestUI(t *testing.T) {
	files := fstest.MapFS{
		"index.html":      {Data: []byte("<!doctype html>app")},
		"assets/a-1.js":   {Data: []byte("js")},
		"assets/f.woff2":  {Data: []byte("font")},
		"favicon.svg":     {Data: []byte("<svg/>")},
		"licenses/x.html": {Data: []byte("x")},
	}
	h := uiHandler(files)
	for _, c := range []struct {
		method, path string
		status       int
		body, typ    string
		cached       bool
	}{
		{"GET", "/", 200, "<!doctype html>app", "text/html", false},
		{"GET", "/inbox/12", 200, "<!doctype html>app", "text/html", false},
		{"GET", "/index.html", 200, "<!doctype html>app", "text/html", false},
		{"GET", "/assets", 200, "<!doctype html>app", "text/html", false},
		{"GET", "/../../secret", 200, "<!doctype html>app", "text/html", false},
		{"HEAD", "/", 200, "", "text/html", false},
		{"GET", "/assets/a-1.js", 200, "js", "javascript", true},
		{"GET", "/assets/f.woff2", 200, "font", "font/woff2", true},
		{"GET", "/assets/old.js", 404, "404 page not found\n", "text/plain", false},
		{"GET", "/favicon.svg", 200, "<svg/>", "image/svg", false},
		{"POST", "/", 405, "method not allowed\n", "text/plain", false},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.status || w.Body.String() != c.body || !strings.Contains(w.Header().Get("Content-Type"), c.typ) {
			t.Errorf("%s %s: %d %q %s", c.method, c.path, w.Code, w.Body, w.Header().Get("Content-Type"))
		}
		if got := strings.Contains(w.Header().Get("Cache-Control"), "immutable"); got != c.cached {
			t.Errorf("%s: Cache-Control %q", c.path, w.Header().Get("Cache-Control"))
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s: policy %q", c.path, csp)
		}
	}
}

func TestUIRouting(t *testing.T) {
	f := setup(t, nil)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	if w := get("/rules"); w.Code != 200 || !strings.Contains(w.Body.String(), "no web interface") {
		t.Errorf("without an interface: %d %s", w.Code, w.Body)
	}
	for _, p := range []string{"/api", "/api/v1/findings", "/api/v2/x"} {
		if w := get(p); w.Code != 401 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}
