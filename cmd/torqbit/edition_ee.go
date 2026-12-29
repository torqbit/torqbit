//go:build ee

package main

// enterpriseBuild reports whether this binary was built with -tags ee. This
// file is the only place that may import ee/, to register its
// implementations of the internal/ext interfaces. There are none yet.
const enterpriseBuild = true
