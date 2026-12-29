//go:build ee && release

package license

// Enterprise releases are built with -tags ee,release. If this line fails to
// compile with "duplicate key true", keys.go still has the placeholder key.
var _ = map[bool]struct{}{true: {}, placeholderKey: {}}
