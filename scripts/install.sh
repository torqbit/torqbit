#!/bin/sh
# Torqbit installer for macOS and Linux (also Git Bash / MSYS2 on Windows).
# Served at https://get.torqbit.com:
#
#   curl -fsSL https://get.torqbit.com | sh
#
# It downloads the latest GitHub release for this OS and CPU, verifies its
# SHA-256 checksum, and installs the `torqbit` binary.
#
# Options (flags after `sh -s --`, or environment variables):
#   --version v1.2.0   TORQBIT_VERSION       install a specific release (default: latest)
#   --dir ~/bin        TORQBIT_INSTALL_DIR   install directory
#                                            (default: /usr/local/bin, else ~/.local/bin)
#   --no-sudo          TORQBIT_NO_SUDO=1     never use sudo; fall back to ~/.local/bin
#                      TORQBIT_REPO          GitHub repo (default: torqbit/torqbit)
#                      TORQBIT_DOWNLOAD_URL  release download base, for mirrors
#                                            (default: https://github.com/$TORQBIT_REPO/releases)
#
#   curl -fsSL https://get.torqbit.com | sh -s -- --version v1.2.0 --dir "$HOME/bin"
#
# Everything is inside main(), called on the last line, so a partially
# downloaded script runs nothing.

set -eu

REPO=${TORQBIT_REPO:-torqbit/torqbit}
BINARY=torqbit

log() { printf '%s\n' "$*" >&2; }
die() {
	log "torqbit install: error: $*"
	exit 1
}
has() { command -v "$1" >/dev/null 2>&1; }

usage() {
	cat <<'USAGE'
Install torqbit from GitHub releases.

  curl -fsSL https://get.torqbit.com | sh -s -- [options]

Options:
  --version VERSION  install this release, e.g. v1.2.0 (default: latest)
  --dir DIR          install directory (default: /usr/local/bin, else ~/.local/bin)
  --no-sudo          never use sudo; fall back to ~/.local/bin
  -h, --help         show this help

Environment: TORQBIT_VERSION, TORQBIT_INSTALL_DIR, TORQBIT_NO_SUDO=1,
TORQBIT_REPO (default torqbit/torqbit), TORQBIT_DOWNLOAD_URL (mirror).
USAGE
}

# fetch URL FILE [progress]. HTTPS only, except for a mirror on localhost.
# With "progress", a progress bar is drawn on stderr when it is a terminal.
fetch() {
	case $1 in
	http://localhost[:/]* | http://127.0.0.1[:/]*) proto='=http,https' ;;
	*) proto='=https' ;;
	esac
	if [ "${3:-}" = progress ] && [ -t 2 ]; then
		fetch_bar "$1" "$2"
	else
		fetch_quiet "$1" "$2"
	fi
}

fetch_quiet() {
	if has curl; then
		curl -fsSL --retry 3 --proto "$proto" -o "$2" "$1"
	elif has wget; then
		case $proto in *http,*) wget -q -O "$2" "$1" ;; *) wget -q --https-only -O "$2" "$1" ;; esac
	else
		die "curl or wget is required"
	fi
}

# remote_size URL prints the size in bytes of the file at URL, after
# redirects, or 0 if the server does not say.
remote_size() {
	r_head=""
	if has curl; then
		r_head=$(curl -fsSIL --proto "$proto" "$1" 2>/dev/null) || r_head=""
	elif has wget; then
		r_head=$(wget -q -S --spider "$1" 2>&1) || r_head=""
	fi
	printf '%s\n' "$r_head" | tr -d '\r' | awk 'tolower($1) == "content-length:" { n = $2 } END { print n + 0 }'
}

# local_size FILE prints the size of FILE in bytes, 0 until it exists.
local_size() {
	if [ -f "$1" ]; then wc -c <"$1" | tr -d ' '; else echo 0; fi
}

# draw_bar DONE TOTAL redraws the progress line on stderr.
draw_bar() {
	awk -v d="$1" -v t="$2" 'BEGIN {
		mb = 1048576
		if (t > 0) {
			if (d > t) d = t
			w = 30; n = int(d * w / t)
			bar = ""
			for (i = 0; i < w; i++) bar = bar (i < n ? "#" : "-")
			printf "\r  [%s] %3d%%  %.1f / %.1f MB ", bar, int(d * 100 / t), d / mb, t / mb
		} else {
			printf "\r  %.1f MB ", d / mb
		}
	}' >&2
}

# fetch_bar URL FILE downloads in the background and draws its own bar from
# the file's size. curl's own bar animates while a redirect is followed and
# the size is still unknown, which looks broken on GitHub release downloads.
fetch_bar() {
	b_total=$(remote_size "$1")
	fetch_quiet "$1" "$2" &
	b_pid=$!
	while kill -0 "$b_pid" 2>/dev/null; do
		draw_bar "$(local_size "$2")" "$b_total"
		sleep 0.2 2>/dev/null || sleep 1
	done
	b_rc=0
	wait "$b_pid" || b_rc=$?
	[ "$b_rc" = 0 ] && draw_bar "$(local_size "$2")" "$b_total"
	printf '\n' >&2
	return "$b_rc"
}

detect_os() {
	case $(uname -s) in
	Darwin) echo darwin ;;
	Linux) echo linux ;;
	MINGW* | MSYS* | CYGWIN*) echo windows ;;
	*) die "unsupported operating system: $(uname -s). Download a build from https://github.com/$REPO/releases" ;;
	esac
}

detect_arch() {
	d_arch=$(uname -m)
	case $d_arch in
	x86_64 | amd64)
		# An x86_64 shell under Rosetta on Apple Silicon: install the native build.
		if [ "$(uname -s)" = Darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = 1 ]; then
			echo arm64
		else
			echo amd64
		fi
		;;
	arm64 | aarch64) echo arm64 ;;
	*) die "unsupported CPU architecture: $d_arch (builds exist for amd64 and arm64)" ;;
	esac
}

# latest_tag prints the newest release tag, e.g. v1.2.0.
latest_tag() {
	l_tag=""
	if has curl; then
		# The /releases/latest page redirects to /releases/tag/<tag>; this avoids
		# the GitHub API's 60 requests/hour limit.
		l_url=$(curl -fsSLI --proto '=https' -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" 2>/dev/null || true)
		case $l_url in
		*/releases/tag/*) l_tag=${l_url##*/} ;;
		esac
	fi
	if [ -z "$l_tag" ]; then
		l_json="$tmp/latest.json"
		fetch "https://api.github.com/repos/$REPO/releases/latest" "$l_json" 2>/dev/null ||
			die "could not find a release of $REPO. Is one published at https://github.com/$REPO/releases ?"
		l_tag=$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$l_json" | head -n 1)
	fi
	[ -n "$l_tag" ] || die "could not determine the latest release of $REPO"
	echo "$l_tag"
}

# verify FILE CHECKSUMS
# POSIX sh has no local variables: helpers use v_-prefixed names so they
# never overwrite main's.
verify() {
	v_file=$(basename "$1")
	v_want=$(awk -v f="$v_file" '$2 == f || $2 == "*" f { print $1 }' "$2")
	[ -n "$v_want" ] || die "$v_file is not listed in the release checksums"
	if has sha256sum; then
		v_got=$(sha256sum "$1" | awk '{ print $1 }')
	elif has shasum; then
		v_got=$(shasum -a 256 "$1" | awk '{ print $1 }')
	elif has openssl; then
		v_got=$(openssl dgst -sha256 "$1" | awk '{ print $NF }')
	else
		die "sha256sum, shasum or openssl is required to verify the download"
	fi
	[ "$v_got" = "$v_want" ] || die "checksum mismatch for $v_file (expected $v_want, got $v_got)"
}

# pick_dir chooses the install directory and whether sudo is needed for it.
pick_dir() {
	sudo=""
	if [ -n "$dir" ]; then
		mkdir -p "$dir" 2>/dev/null || true
		if [ ! -w "$dir" ]; then
			[ "$no_sudo" = 1 ] && die "$dir is not writable"
			has sudo || die "$dir is not writable and sudo is not available"
			sudo=sudo
		fi
		return
	fi
	if [ "$os" = windows ]; then
		dir="$HOME/bin"
	elif [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
		dir=/usr/local/bin
	elif [ "$no_sudo" != 1 ] && has sudo && [ -d /usr/local/bin ]; then
		dir=/usr/local/bin
		sudo=sudo
	else
		dir="$HOME/.local/bin"
	fi
	mkdir -p "$dir" 2>/dev/null || true
}

# next_steps prints what to run after installing.
next_steps() {
	cat >&2 <<'NEXT'

Next steps

  Audit from the terminal, without the web interface:
    torqbit audit --demo       # a report from built-in demo data
    torqbit audit              # a report of your own cloud accounts

  Start the server and web interface with demo data:
    torqbit serve --demo --data-dir ./torqbit-demo
    # open http://127.0.0.1:8081 and sign in with the password in
    # ./torqbit-demo/admin-password

  Connect your cloud accounts (read-only access is enough):
    AWS           https://torqbit.com/docs/credentials/aws-gcp#aws
    Google Cloud  https://torqbit.com/docs/credentials/aws-gcp#gcp
    Azure         https://torqbit.com/docs/credentials/azure
NEXT
}

main() {
	version=${TORQBIT_VERSION:-}
	dir=${TORQBIT_INSTALL_DIR:-}
	no_sudo=${TORQBIT_NO_SUDO:-0}
	while [ $# -gt 0 ]; do
		case $1 in
		--version) [ $# -ge 2 ] || die "--version needs a value"; version=$2; shift 2 ;;
		--version=*) version=${1#*=}; shift ;;
		--dir) [ $# -ge 2 ] || die "--dir needs a value"; dir=$2; shift 2 ;;
		--dir=*) dir=${1#*=}; shift ;;
		--no-sudo) no_sudo=1; shift ;;
		-h | --help)
			usage
			exit 0
			;;
		*) die "unknown option: $1" ;;
		esac
	done

	os=$(detect_os)
	arch=$(detect_arch)
	tmp=$(mktemp -d 2>/dev/null || mktemp -d -t torqbit)
	trap 'rm -rf "$tmp"' EXIT INT TERM

	if [ -z "$version" ] || [ "$version" = latest ]; then
		version=$(latest_tag)
	fi
	case $version in v*) ;; *) version="v$version" ;; esac
	num=${version#v}

	ext=tar.gz
	exe=$BINARY
	if [ "$os" = windows ]; then
		ext=zip
		exe="$BINARY.exe"
	fi
	name="${BINARY}_${num}_${os}_${arch}"
	base=${TORQBIT_DOWNLOAD_URL:-https://github.com/$REPO/releases}
	base="${base%/}/download/$version"

	log "Installing torqbit $version for $os/$arch"
	fetch "$base/$name.$ext" "$tmp/$name.$ext" progress ||
		die "download failed: $base/$name.$ext (does release $version have a $os/$arch build?)"
	fetch "$base/${BINARY}_${num}_checksums.txt" "$tmp/checksums.txt" ||
		die "download failed: $base/${BINARY}_${num}_checksums.txt"
	verify "$tmp/$name.$ext" "$tmp/checksums.txt"

	if [ "$ext" = zip ]; then
		has unzip || die "unzip is required; on Windows you can use PowerShell instead: irm https://get.torqbit.com/install.ps1 | iex"
		unzip -q "$tmp/$name.$ext" -d "$tmp"
	else
		tar -xzf "$tmp/$name.$ext" -C "$tmp"
	fi
	[ -f "$tmp/$name/$exe" ] || die "archive does not contain $name/$exe"

	pick_dir
	[ -n "$sudo" ] && log "Installing to $dir requires administrator rights; running sudo."
	$sudo mkdir -p "$dir"
	# Install via a temporary name, then rename: replacing a running binary is safe.
	$sudo cp "$tmp/$name/$exe" "$dir/.$exe.new"
	$sudo chmod 755 "$dir/.$exe.new"
	$sudo mv -f "$dir/.$exe.new" "$dir/$exe"

	log "Installed $("$dir/$exe" version 2>/dev/null || echo "torqbit $version") to $dir/$exe"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*)
		log ""
		log "$dir is not on your PATH. Add it with:"
		case ${SHELL:-} in
		*/zsh) log "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc && exec zsh" ;;
		*/fish) log "  fish_add_path $dir" ;;
		*) log "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.bashrc && exec bash" ;;
		esac
		;;
	esac
	next_steps
}

main "$@"
