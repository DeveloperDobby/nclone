#!/usr/bin/env bash
# Builds the nclone release archives into dist/:
#   dist/nclone-VERSION-OS-ARCH.zip   one per target, each holding the program,
#                                     README.md, README.ko.md, LICENSE, NOTICE
#                                     and notion-types.txt
#   dist/SHA256SUMS.txt               sha256 of every zip
#
# Usage: bash scripts/build-release.sh v1.2.3
#   TARGETS="linux/amd64 windows/amd64" limits the targets (default: all below).
#
# Needs Linux (or WSL) with go, zip and sha256sum. The same version built from
# the same commit with the Go toolchain in go.mod gives the same files: file
# times in the zips are set to the commit time (SOURCE_DATE_EPOCH).
set -euo pipefail

VERSION=${1:-}
if [[ ! $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "usage: bash scripts/build-release.sh vX.Y.Z (or vX.Y.Z-suffix); got '${VERSION}'" >&2
  exit 2
fi
TARGETS=${TARGETS:-"windows/amd64 windows/arm64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"}

cd "$(dirname "$0")/.."
for tool in go zip sha256sum; do
  command -v "$tool" > /dev/null || { echo "missing tool: $tool" >&2; exit 2; }
done
if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
  SOURCE_DATE_EPOCH=$(git log -1 --format=%ct 2> /dev/null || date +%s)
fi
export TZ=UTC   # zip stores local times

RCLONE_VERSION=$(go list -m -f '{{.Version}}' github.com/rclone/rclone)
LDFLAGS="-s -w -X main.version=${VERSION} -X github.com/rclone/rclone/fs.Version=${RCLONE_VERSION}-nclone.${VERSION#v}"
DOCS="README.md README.ko.md LICENSE NOTICE notion-types.txt"

rm -rf dist
mkdir -p dist
for target in $TARGETS; do
  goos=${target%/*}
  goarch=${target#*/}
  name="nclone-${VERSION}-${goos}-${goarch}"
  exe=nclone
  [ "$goos" = windows ] && exe=nclone.exe
  echo "building ${name}"
  mkdir "dist/${name}"
  CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch \
    go build -trimpath -tags noselfupdate -ldflags "$LDFLAGS" -o "dist/${name}/${exe}" .
  # shellcheck disable=SC2086 # DOCS is a list of plain file names
  cp $DOCS "dist/${name}/"
  find "dist/${name}" -exec touch -h -d "@${SOURCE_DATE_EPOCH}" {} +
  (cd dist && find "$name" | LC_ALL=C sort | zip -q -X -@ "${name}.zip")
  rm -rf "dist/${name}"
done
(cd dist && sha256sum -- *.zip > SHA256SUMS.txt)
echo "done: rclone ${RCLONE_VERSION}, $(go env GOVERSION)"
cat dist/SHA256SUMS.txt
