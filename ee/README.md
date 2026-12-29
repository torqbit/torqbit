# Enterprise code

Reserved for Torqbit's enterprise features. There are none yet.

- Code here is not covered by the Apache License in the root `LICENSE` file. See [LICENSE](LICENSE) in this directory.
- It is only compiled with `go build -tags ee`. Every Go file here must start with `//go:build ee`.
- It may import `internal/...` and implements the interfaces in `internal/ext`. Nothing outside this directory may import it, except `cmd/torqbit/edition_ee.go`. `make boundary` checks this.
- Enterprise releases are built with `-tags ee,release`, which fails while `internal/license/keys.go` holds the placeholder key.

The design is in [ee-boundary-and-license.md](../docs/design/ee-boundary-and-license.md).
