#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# Tests for release-notes.sh: a scratch repository with tagged releases and
# changelog fragments in, the release notes out.
#
# Usage: bash scripts/release-notes_test.sh

set -euo pipefail
# The script names this repository in its links; a fork's CI sets another.
unset GITHUB_REPOSITORY

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

cd "$work"
git init -q
git config user.email t@example.com
git config user.name t
mkdir changelog.d
echo 'Fragment rules.' >changelog.d/README.md
add() { printf '%s\n' "$2" >"changelog.d/$1"; git add -A; git commit -qm "$1"; }

notes() { bash "$root/scripts/release-notes.sh" "$1" "$root/scripts/changelog/assemble.py"; }
git add -A; git commit -qm readme

# Given only the README: no entries.
out=$(notes 2.0.0)
grep -qx 'No changelog entries.' <<<"$out" || fail "no fragments: $out"
out=$(MAX_NOTES_BYTES=5 notes 2.0.0)
grep -qx 'No changelog entries.' <<<"$out" || fail "no fragments, small cap: $out"

add 1.fixed.md '**Before any release** — first.'

# Given no 2.x tag yet: every fragment, no compare link.
out=$(notes 2.0.0)
grep -qx '## Changes' <<<"$out" || fail "no previous release: heading: $out"
grep -qF '**Before any release** — first. (#1)' <<<"$out" || fail "no previous release: fragment: $out"
! grep -q 'Full diff' <<<"$out" || fail "no previous release: compare link: $out"

git tag v2.1.0
git tag v0.300.0
add 20.added.md '**Alpha feature** — a.'
git tag v2.2.0-alpha.1
add 21-slug.fixed.md '**Later fix** — b.'
add README.md 'Fragment rules, edited.'

# A stable release lists everything since the previous stable one.
out=$(notes 2.2.0)
grep -qx '## Changes since v2.1.0' <<<"$out" || fail "stable: heading: $out"
grep -qF '**Alpha feature** — a. (#20)' <<<"$out" || fail "stable: alpha fragment: $out"
grep -qF '**Later fix** — b. (#21)' <<<"$out" || fail "stable: fix fragment: $out"
! grep -q 'Before any release\|Fragment rules' <<<"$out" || fail "stable: old fragment or README: $out"
grep -qx 'Full diff: https://github.com/daytona/clients/compare/v2.1.0...v2.2.0' <<<"$out" || fail "stable: compare link: $out"

# A pre-release lists what changed since the previous release of any channel.
out=$(notes 2.2.0-alpha.2)
grep -qx '## Changes since v2.2.0-alpha.1' <<<"$out" || fail "alpha: heading: $out"
grep -qF '**Later fix**' <<<"$out" || fail "alpha: fix fragment: $out"
! grep -q 'Alpha feature' <<<"$out" || fail "alpha: earlier fragment: $out"

# A resumed run (the version's tag already on HEAD) gives the same notes.
git tag v2.2.0
out=$(notes 2.2.0)
grep -qx '## Changes since v2.1.0' <<<"$out" || fail "resume: heading: $out"

# No new fragment since the previous release.
out=$(notes 2.2.1)
grep -qx '## Changes since v2.2.0' <<<"$out" || fail "empty: heading: $out"
grep -qx 'No changelog entries.' <<<"$out" || fail "empty: body: $out"

# Notes over the size limit become a pointer to the fragments.
add 22.added.md "**Long** — $(head -c 3000 /dev/zero | tr '\0' 'x')"
out=$(MAX_NOTES_BYTES=1000 notes 2.2.1)
grep -qF 'The 1 changelog entries of this release are too long for these notes' <<<"$out" || fail "cap: pointer: $out"
grep -qF '](https://github.com/daytona/clients/tree/v2.2.1/changelog.d) since v2.2.0.' <<<"$out" || fail "cap: link: $out"
! grep -q 'xxxx' <<<"$out" || fail "cap: body kept: $out"
grep -qx 'Full diff: https://github.com/daytona/clients/compare/v2.2.0...v2.2.1' <<<"$out" || fail "cap: compare link: $out"

# A git that cannot describe HEAD although 2.x tags exist fails the run
# instead of listing every fragment.
mkdir -p "$work/bin"
real_git=$(command -v git)
# shellcheck disable=SC2016 # the shim's $1 and $@ are expanded when it runs
printf '#!/usr/bin/env bash\n[ "$1" = describe ] && exit 128\nexec %q "$@"\n' "$real_git" >"$work/bin/git"
chmod +x "$work/bin/git"
if PATH="$work/bin:$PATH" notes 2.2.1 >/dev/null 2>&1; then fail "describe failure: no error"; fi

echo "ok: release-notes.sh"
