//go:build ui

// Package web holds the browser interface. Building with -tags ui embeds
// web/dist, which `make ui` creates; other builds have no interface.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files returns the built interface, or nil if this build has none.
func Files() fs.FS {
	f, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // only for an invalid path
	}
	return f
}
