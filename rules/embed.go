// Package rules embeds the built-in audit rules. See internal/rules for the
// file format and loader.
package rules

import "embed"

// FS holds <area>/<rule>.yaml.
//
//go:embed */*.yaml
var FS embed.FS
