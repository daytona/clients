#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# Print a 2.x release's notes: the changelog fragments (changelog.d/) added
# since the previous release, rendered by scripts/changelog/assemble.py.
# Fragments are never folded or deleted on main, so a release's changes are
# exactly the fragment files its commit has and the previous release's tag
# does not.
#
# The previous release is the nearest 2.x tag reachable from HEAD other than
# this version's own: for a stable version, the previous stable release (a
# stable release lists everything since the last stable one, pre-releases
# included); for an alpha or rc, the previous release of any channel.
#
# Usage (in a checkout of the release commit, with tags):
#   scripts/release-notes.sh <X.Y.Z[-pre.N]> [assemble.py]
# The second argument is the assembler to run (default: this checkout's).

set -euo pipefail

version=${1:?usage: release-notes.sh <X.Y.Z[-pre.N]> [assemble.py]}
assemble=${2:-$(dirname "$0")/changelog/assemble.py}
repo=${GITHUB_REPOSITORY:-daytona/clients}

exclude=(--exclude "v${version}")
case "$version" in
  *-*) ;;
  *) exclude+=(--exclude 'v2.*-*') ;;
esac
prev=$(git describe --tags --abbrev=0 --match 'v2.*' "${exclude[@]}" HEAD 2>/dev/null || true)

listing() { git ls-tree --name-only "$1" -- changelog.d/ | grep -v '^changelog.d/README.md$' | sort; }
if [ -n "$prev" ]; then
  added=$(comm -13 <(listing "$prev") <(listing HEAD))
else
  added=$(listing HEAD)
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
while IFS= read -r path; do
  [ -n "$path" ] || continue
  git show "HEAD:${path}" >"${work}/${path#changelog.d/}"
done <<<"$added"

if [ -n "$prev" ]; then
  echo "## Changes since ${prev}"
else
  echo "## Changes"
fi
echo
if [ -z "$added" ]; then
  echo "No changelog entries."
else
  python3 "$assemble" render --dir "$work" --pr-links
fi
if [ -n "$prev" ]; then
  echo
  echo "Full diff: https://github.com/${repo}/compare/${prev}...v${version}"
fi
