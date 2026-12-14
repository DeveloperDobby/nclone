#!/usr/bin/env bash
# Prints the release notes for a version: its section of CHANGELOG.md
# (from "## vX.Y.Z" up to the next "## "), then the download notes. A
# pre-release such as v1.2.3-rc1 without a section of its own gets the
# section of v1.2.3.
# Usage: bash scripts/release-notes.sh v1.2.3
set -euo pipefail
VERSION=${1:?usage: bash scripts/release-notes.sh vX.Y.Z}
REPO=${GH_REPO:-${GITHUB_REPOSITORY:-DeveloperDobby/nclone}}
cd "$(dirname "$0")/.."

changes() {
  awk -v v="$1" '
    /^## / { if (found) exit; split($0, w, " "); if (w[2] == v) { found = 1; next } }
    found { print }
  ' CHANGELOG.md
}
section=$(changes "$VERSION")
if [ -z "$(printf '%s' "$section" | tr -d '[:space:]')" ] && [[ $VERSION == *-* ]]; then
  base=${VERSION%%-*}
  section=$(changes "$base")
  if [ -n "$(printf '%s' "$section" | tr -d '[:space:]')" ]; then
    section=$(printf 'Pre-release of %s, for testing.\n\n%s' "$base" "$(printf '%s\n' "$section" | sed -e '/./,$!d')")
  fi
fi
if [ -n "$(printf '%s' "$section" | tr -d '[:space:]')" ]; then
  printf '%s\n' "$section" | sed -e '/./,$!d'   # drop leading blank lines
else
  echo "See CHANGELOG.md."
fi
cat <<NOTES

### Download

Pick the zip for your system, unzip it and run \`nclone version\`. \`SHA256SUMS.txt\` lists the sha256 of each zip, and \`gh attestation verify FILE --repo ${REPO}\` checks that a zip was built by this repository's release workflow.
Setup and usage: README.md in the zip (Korean: README.ko.md), the same as on the repository page.

nclone is an unofficial fork of rclone and a personal project. It is not affiliated with, endorsed by or sponsored by the rclone project or Notion Labs, Inc.
NOTES
