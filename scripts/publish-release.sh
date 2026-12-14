#!/usr/bin/env bash
# Creates the GitHub release for a tag with the given files, or, when that
# release already exists (a re-run), replaces its files. Uses the gh CLI with
# GH_TOKEN and GH_REPO set. A tag with a "-" (v1.2.3-rc1) becomes a pre-release.
# Usage: bash scripts/publish-release.sh TAG NOTES_FILE FILE...
set -euo pipefail
if [ $# -lt 3 ]; then
  echo "usage: bash scripts/publish-release.sh TAG NOTES_FILE FILE..." >&2
  exit 2
fi
tag=$1
notes=$2
shift 2

if out=$(gh release view "$tag" --json tagName 2>&1); then
  echo "release ${tag} exists: replacing its files"
  gh release upload "$tag" "$@" --clobber
elif grep -qi 'not found' <<< "$out"; then
  echo "creating release ${tag}"
  prerelease=()
  [[ $tag == *-* ]] && prerelease=(--prerelease)
  gh release create "$tag" "$@" --verify-tag --title "nclone ${tag}" --notes-file "$notes" ${prerelease[@]+"${prerelease[@]}"}
else
  echo "could not check for release ${tag}: ${out}" >&2
  exit 1
fi
