package api

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// Everything the interface needs comes from this server.
const uiPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

const noUI = `<!doctype html>
<html lang="en">
<meta charset="utf-8">
<title>Torqbit</title>
<h1>This build has no web interface</h1>
<p>The API at <code>/api/v1</code> works as usual. Release binaries and the container image include the interface.
When building from source, use <code>make build</code>, which needs Node.js.</p>
</html>
`

// uiHandler serves the built interface. Paths that are not files get
// index.html, because the interface handles its own routes. The files hold no
// data: they are the same for everyone and need no sign-in.
func uiHandler(files fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", uiPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if files == nil {
			h.Set("Content-Type", "text/html; charset=utf-8")
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(noUI))
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		raw, err := fs.ReadFile(files, name)
		switch {
		case err == nil && strings.HasPrefix(name, "assets/"):
			h.Set("Cache-Control", "public, max-age=31536000, immutable") // names contain a hash
		case err != nil && strings.HasPrefix(name, "assets/"):
			http.NotFound(w, r)
			return
		case err != nil:
			name = "index.html"
			if raw, err = fs.ReadFile(files, name); err != nil {
				http.Error(w, "the web interface is incomplete", http.StatusInternalServerError)
				return
			}
		}
		if path.Ext(name) == ".woff2" {
			h.Set("Content-Type", "font/woff2") // not known on every system
		}
		http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(raw))
	})
}
