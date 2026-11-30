#!/usr/bin/env bash
# Build haify-sync for the machines that keep a directory in sync with a sync
# gateway, into <out>/haify-sync-<os>-<arch>[.exe] with a .sha256 each.
# Usage: scripts/build-sync-clients.sh <out dir>
set -euo pipefail

out=${1:?usage: $0 <out dir>}
root=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$out"
cd "$root"
for target in darwin/arm64 darwin/amd64 windows/amd64 windows/arm64 linux/amd64 linux/arm64; do
	os=${target%/*} arch=${target#*/}
	name="haify-sync-$os-$arch"
	[ "$os" = windows ] && name="$name.exe"
	GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$out/$name" ./cmd/haify-sync
	(cd "$out" && shasum -a 256 "$name" > "$name.sha256")
	echo "$out/$name"
done
