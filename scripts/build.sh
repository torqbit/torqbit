#!/usr/bin/env bash
# Cross-compile torqbit for macOS, Linux (Ubuntu and any other distro) and
# Windows, and package release archives with a SHA-256 checksum file.
#
#   scripts/build.sh                 # version from `git describe`
#   scripts/build.sh v1.2.0          # explicit version
#   TARGETS="linux/amd64 darwin/arm64" scripts/build.sh v1.2.0
#   CHECKSUMS=0 TARGETS=linux/arm64 scripts/build.sh v1.2.0   # one archive, no checksum file
#   scripts/build.sh --checksums v1.2.0   # only write the checksum file for archives already in dist/
#
# The release workflow builds each target in its own parallel job with
# CHECKSUMS=0, merges the archives into one dist/, then runs --checksums.
#
# The web interface must be built first (`make ui`); `make dist` does both.
#
# Output (in dist/, or $DIST_DIR):
#   torqbit_<version>_darwin_amd64.tar.gz   torqbit_<version>_darwin_arm64.tar.gz
#   torqbit_<version>_linux_amd64.tar.gz    torqbit_<version>_linux_arm64.tar.gz
#   torqbit_<version>_windows_amd64.zip     torqbit_<version>_windows_arm64.zip
#   torqbit_<version>_checksums.txt
#
# The installers (scripts/install.sh, scripts/install.ps1) expect exactly
# these names, with <version> being the release tag without its leading "v".
# Binaries are static (CGO_ENABLED=0), so the Linux build runs on any distro.
set -euo pipefail

cd "$(dirname "$0")/.."

BINARY=torqbit
PKG=./cmd/torqbit
DIST_DIR=${DIST_DIR:-dist}
CHECKSUMS=${CHECKSUMS:-1}
only_checksums=false
if [ "${1:-}" = --checksums ]; then
  only_checksums=true
  shift
fi
TARGETS=${TARGETS:-"darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"}

VERSION=${1:-${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}}
VERSION_NUM=${VERSION#v} # file names use 1.2.0, not v1.2.0
COMMIT=${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}
DATE=${DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}"

die() { echo "build: $*" >&2; exit 1; }

if command -v sha256sum >/dev/null; then
  sha256() { sha256sum "$@"; }
elif command -v shasum >/dev/null; then
  sha256() { shasum -a 256 "$@"; }
else
  die "sha256sum or shasum is required"
fi

write_checksums() {
  local sums="${BINARY}_${VERSION_NUM}_checksums.txt"
  (
    cd "$DIST_DIR"
    shopt -s nullglob
    archives=("${BINARY}_${VERSION_NUM}"_*.tar.gz "${BINARY}_${VERSION_NUM}"_*.zip)
    [ ${#archives[@]} -gt 0 ] || die "no ${BINARY}_${VERSION_NUM} archives in $DIST_DIR"
    sha256 "${archives[@]}" > "$sums"
  )
  echo "  checksums       ${DIST_DIR#"$PWD"/}/$sums"
}

if $only_checksums; then
  [ -d "$DIST_DIR" ] || die "$DIST_DIR does not exist"
  DIST_DIR=$(cd "$DIST_DIR" && pwd)
  write_checksums
  exit 0
fi

command -v go >/dev/null || die "go is not installed"
[ -f web/dist/index.html ] || die "the web interface is not built; run: make ui"
command -v zip >/dev/null || die "zip is required for the Windows archives"

# Archive entries owned by root with a stable order, whichever tar this is.
tar_flags=()
case "$(tar --version 2>/dev/null)" in
  *GNU*) tar_flags=(--owner=0 --group=0 --sort=name) ;;
  *bsdtar*) tar_flags=(--uid 0 --gid 0) ;;
esac

rm -rf "$DIST_DIR"
mkdir -p "$DIST_DIR"
DIST_DIR=$(cd "$DIST_DIR" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "Building torqbit ${VERSION} (commit ${COMMIT})"
for target in $TARGETS; do
  os=${target%/*}
  arch=${target#*/}
  name="${BINARY}_${VERSION_NUM}_${os}_${arch}"
  exe=$BINARY
  [ "$os" = windows ] && exe="${BINARY}.exe"

  stage="$work/$name"
  mkdir -p "$stage"
  printf '  %-15s ' "$os/$arch"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch \
    go build -tags ui -trimpath -ldflags "$LDFLAGS" -o "$stage/$exe" "$PKG"
  cp README.md quotas.yaml "$stage/"
  if [ -f LICENSE ]; then cp LICENSE "$stage/"; fi

  if [ "$os" = windows ]; then
    (cd "$work" && zip -qr -X "$DIST_DIR/$name.zip" "$name")
    echo "${DIST_DIR#"$PWD"/}/$name.zip"
  else
    tar -C "$work" "${tar_flags[@]+"${tar_flags[@]}"}" -czf "$DIST_DIR/$name.tar.gz" "$name"
    echo "${DIST_DIR#"$PWD"/}/$name.tar.gz"
  fi
done

if [ "$CHECKSUMS" != 0 ]; then
  write_checksums
fi
