#!/usr/bin/env bash
# Checks that a torqbit binary serves its web interface:
#
#   scripts/check-ui.sh ./bin/torqbit
#
# Starts it with demo data on local ports, fetches the page and every file the
# page refers to, then stops it.
set -euo pipefail

bin=${1:?usage: scripts/check-ui.sh <torqbit binary>}
url=http://127.0.0.1:18481
dir=$(mktemp -d)
pid=
cleanup() {
  if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf "$dir"
}
trap cleanup EXIT

die() { echo "check-ui: $*" >&2; cat "$dir/log" >&2 || true; exit 1; }

echo 'server: {listen: "127.0.0.1:18481"}' > "$dir/config.yaml"
"$bin" serve --demo --config "$dir/config.yaml" --data-dir "$dir/data" \
  --listen 127.0.0.1:18480 --metrics-listen 127.0.0.1:18490 > "$dir/log" 2>&1 &
pid=$!

for _ in $(seq 1 60); do
  kill -0 "$pid" 2>/dev/null || die "the server stopped"
  curl -fs -o /dev/null "$url/api/v1/health" && break
  sleep 0.5
done

curl -fsS "$url/inbox" > "$dir/page.html" || die "no page"
files=$(grep -oE '(src|href)="/[^"]+"' "$dir/page.html" | cut -d'"' -f2 || true)
case $files in *.js*) ;; *) die "this binary has no web interface" ;; esac
for f in $files; do
  curl -fsS -o /dev/null "$url$f" || die "$f is missing"
done
echo "The web interface works: $(echo "$files" | wc -l | tr -d ' ') files"
