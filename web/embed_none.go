//go:build !ui

// Package web holds the browser interface. Building with -tags ui embeds
// web/dist, which `make ui` creates; other builds have no interface.
package web

import "io/fs"

// Files returns the built interface, or nil if this build has none.
func Files() fs.FS { return nil }
