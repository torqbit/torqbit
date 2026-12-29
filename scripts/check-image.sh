#!/usr/bin/env bash
# Checks that a torqbit container image works with the restrictions of the
# Helm chart (no root, read-only root filesystem, no capabilities):
#
#   scripts/check-image.sh ghcr.io/torqbit/torqbit:0.1.0 [expected version]
set -euo pipefail

image=${1:?usage: scripts/check-image.sh <image> [expected version]}
version=${2:-}
name=torqbit-check-$$
dir=$(mktemp -d)
cleanup() {
  docker rm -f "$name" > /dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT

die() { echo "check-image: $*" >&2; docker logs "$name" >&2 || true; exit 1; }

if [ -n "$version" ]; then
  out=$(docker run --rm "$image" version)
  case $out in *"torqbit $version "*) ;; *) die "expected version $version, got: $out" ;; esac
fi

echo 'server: {listen: ":8081"}' > "$dir/quotas.yaml"
chmod 755 "$dir" && chmod 644 "$dir/quotas.yaml" # the container has another user
docker run -d --name "$name" --user 65532:65532 --read-only --cap-drop ALL --security-opt no-new-privileges \
  --tmpfs /var/lib/torqbit:uid=65532,gid=65532,mode=0700 -v "$dir/quotas.yaml:/etc/torqbit/quotas.yaml:ro" \
  -p 127.0.0.1:18581:8081 -p 127.0.0.1:18590:9090 \
  "$image" serve --demo --config /etc/torqbit/quotas.yaml --data-dir /var/lib/torqbit > /dev/null

for _ in $(seq 1 60); do
  curl -fs "http://127.0.0.1:18590/metrics" 2> /dev/null > "$dir/metrics" && grep -q '^torqbit_findings_open' "$dir/metrics" && break
  sleep 0.5
done
grep -q '^torqbit_findings_open' "$dir/metrics" || die "no findings were stored"
curl -fsS "http://127.0.0.1:18581/inbox" > "$dir/page.html" || die "no web interface"
grep -q '\.js"' "$dir/page.html" || die "the image has no web interface"
echo "The image works: $image"
