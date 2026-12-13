#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Builds the release binaries into dist/ with the version and commit linked
# in, and the compose bundle (what a host needs to run the release image:
# docker-compose.yml, .env.example, backup.sh, restore.sh and the
# collectors' env file examples), plus SHA256SUMS:
#   scripts/release.sh v0.1.0
# The release workflow (.github/workflows/release.yml) runs it on a tag and
# attaches dist/* to the GitHub release; it also works locally.
set -eu
version=${1:?usage: scripts/release.sh VERSION (for example v0.1.0)}
commit=$(git rev-parse --short=12 HEAD)
cd "$(dirname "$0")/.."
rm -rf dist
mkdir -p dist
ldflags="-s -w -X github.com/soupyframe/ngcdb/internal/version.Version=$version -X github.com/soupyframe/ngcdb/internal/version.Commit=$commit"

# command  space-separated os/arch targets
targets() {
  case $1 in
    ngcdb-agent|ngcdbctl) echo "linux/amd64 linux/arm64 windows/amd64" ;;
    # Runs next to the assistant's MCP client, on a workstation.
    ngcdb-mcp) echo "linux/amd64 linux/arm64 windows/amd64 darwin/arm64" ;;
    *) echo "linux/amd64 linux/arm64" ;;
  esac
}
for cmd in ngcdb ngcdbctl ngcdb-mcp ngcdb-agent collect-proxmox collect-azure; do
  for t in $(targets "$cmd"); do
    os=${t%/*} arch=${t#*/}
    ext=""; [ "$os" = windows ] && ext=.exe
    out="dist/${cmd}_${version}_${os}_${arch}${ext}"
    echo "building $out"
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$out" "./cmd/$cmd"
  done
done
# The bundle's .env.example names this release's image (tags have no "v").
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir "$stage/ngcdb"
cp deploy/docker-compose.yml deploy/backup.sh deploy/restore.sh   deploy/collect-azure.env.example deploy/collect-proxmox.env.example "$stage/ngcdb/"
chmod 755 "$stage/ngcdb" "$stage/ngcdb/backup.sh" "$stage/ngcdb/restore.sh"
chmod 644 "$stage/ngcdb/docker-compose.yml" "$stage/ngcdb"/collect-*.env.example
sed "s|^NGCDB_IMAGE=.*|NGCDB_IMAGE=ghcr.io/soupyframe/ngcdb:${version#v}|" deploy/.env.example > "$stage/ngcdb/.env.example"
grep -q "^NGCDB_IMAGE=.*:${version#v}\$" "$stage/ngcdb/.env.example"
bundle="dist/ngcdb-compose_${version}.tar.gz"
echo "building $bundle"
tar -C "$stage" --owner=0 --group=0 -czf "$bundle" ngcdb
(cd dist && sha256sum -- * > SHA256SUMS)
echo "done: $(ls dist | wc -l) files in dist/"
