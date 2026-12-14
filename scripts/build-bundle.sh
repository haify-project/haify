#!/usr/bin/env bash
# Build the bundle the installer runs from:
#   <out>/haify-bundle-linux-<arch>.tar.gz  (and .sha256)
# holding haify-bundle/{bin,configs,deploy,docs}. deploy/install/get.sh
# downloads it and runs haify-bundle/deploy/install/haify-install.sh.
#
# Usage: scripts/build-bundle.sh <out dir> <version> [amd64|arm64]
# The web UI must already be in ui/dist (make ui-sync, or the release job).
set -euo pipefail

out=${1:?usage: $0 <out dir> <version> [amd64|arm64]}
version=${2:?usage: $0 <out dir> <version> [amd64|arm64]}
arch=${3:-amd64}
case "$arch" in
	amd64 | arm64) ;;
	*) echo "unsupported arch: $arch (expected amd64 or arm64)" >&2; exit 1 ;;
esac
root=$(cd "$(dirname "$0")/.." && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
b="$stage/haify-bundle"
mkdir -p "$b/bin" "$b/docs" "$out"

export GOOS=linux GOARCH="$arch" CGO_ENABLED=0
cd "$root"
go build -ldflags "-s -w -X main.version=$version" -o "$b/bin/haify-controller" ./cmd/controller
go build -ldflags "-s -w -X main.version=$version" -o "$b/bin/haify-mcp" ./cmd/mcp
for c in cli:haify haify-installer:haify-installer service-ip:service-ip haify-csi:haify-csi haify-docker:haify-docker haify-opennebula:haify-opennebula haify-sync:haify-sync; do
	go build -ldflags "-s -w" -o "$b/bin/${c#*:}" "./cmd/${c%%:*}"
done

cp -R configs "$b/configs"
# The integrations the installer applies, without their tests and caches.
mkdir -p "$b/deploy"
for d in install proxmox xcp-ng libvirt opennebula docker helm k8s nomad openstack; do
	cp -R "deploy/$d" "$b/deploy/$d"
done
find "$b/deploy" \( -name __pycache__ -o -name tests -o -name 't' -o -name 'test*.sh' -o -name 'test_*.py' -o -name 'stub-ssh.sh' \) -prune -exec rm -rf {} +
cp docs/harvester.md docs/node-prerequisites.md "$b/docs/"
printf '%s\n' "$version" > "$b/VERSION"

# No macOS extended attributes in the archive: Linux tar warns on each.
archive="haify-bundle-linux-${arch}.tar.gz"
COPYFILE_DISABLE=1 tar --no-xattrs -C "$stage" -czf "$out/$archive" haify-bundle
(cd "$out" && sha256sum "$archive" > "$archive.sha256")
cp deploy/install/get.sh "$out/install.sh"
echo "$out/$archive"
