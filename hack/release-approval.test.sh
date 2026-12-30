#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# The `release` environment (the publishing credentials) has no reviewers:
# each job on it must run only after the `approve` job of its run, the only
# job on `release-approval` (the required reviewers). This checks every
# workflow file and fails closed: an environment that is not a plain
# job-level `release` or `release-approval` (an expression, a mapping, any
# other name) fails, and so does any job on `release` not listed here.
#
# Usage: bash hack/release-approval.test.sh

set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
expected='prepare-release.yaml:prepare release.yaml:release sdk_publish.yaml:publish'
expected_if="github.repository == 'daytona/clients'"
fail() { echo "FAIL: $*" >&2; exit 1; }

found=''
for path in "$root"/.github/workflows/*.y*ml; do
  file=$(basename "$path")
  # Explicit keys (`? key`), merge keys, anchors/aliases and escaped quoted keys
  # can give a job an environment this line-based reader does not see: refuse them.
  opaque=$(grep -nE '^[[:space:]]*(- +)?[?]([[:space:]]|$)|^[[:space:]]*(- +)?<<[[:space:]]*:|[:,[{-][[:space:]]+[&*][A-Za-z0-9_-]+|^[[:space:]]*(- +)?"[^"]*[\\][^"]*"[[:space:]]*:([[:space:]]|$)' "$path" | grep -vE '^[0-9]+:[[:space:]]*#' || true)
  [ -z "$opaque" ] || fail "$file: no explicit keys, merge keys, anchors, aliases or escaped keys: $opaque"
  # Flow-style jobs or keys hide an environment from the reader below: every
  # environment key must be a plain job-level one, `jobs:` must be a
  # block, and every job must open with a plain `  id:` line.
  loose=$(grep -nE "^[[:space:]]*(- +)?[\"']?environment[\"']?[[:space:]]*:" "$path" | grep -vE "^[0-9]+:    environment: [\"']?(release|release-approval)[\"']?[[:space:]]*(#.*)?$" || true)
  [ -z "$loose" ] || fail "$file: environment only as a plain job-level release or release-approval line: $loose"
  flow=$(grep -nE '^jobs:' "$path" | grep -vE '^[0-9]+:jobs:[[:space:]]*$' || true)
  [ -z "$flow" ] || fail "$file: jobs must be a block mapping: $flow"
  headers=$(awk '/^jobs:/ { j = 1; next } j && /^[^ ]/ { j = 0 } j && /^  [^ #]/ && $0 !~ /^  [A-Za-z_][A-Za-z0-9_-]*:[[:space:]]*$/ { print FNR ": " $0 }' "$path")
  [ -z "$headers" ] || fail "$file: each job must open with a plain id line: $headers"
  # job<TAB>environment<TAB>needs<TAB>if (folded if lines joined), plus one
  # BAD line per environment key that is not a plain job-level name.
  rows=$(awk '
    function flush() { if (job != "") printf "%s\t%s\t%s\t%s\t%s\n", job, env, needs, cond, coe; }
    /^[[:space:]]*#/ { next }
    /^jobs:[[:space:]]*(#.*)?$/ { injobs = 1; next }
    injobs && /^[^ ]/ { flush(); job = ""; injobs = 0 }
    injobs && /^  [^ #]/ {
      flush(); env = ""; needs = ""; cond = ""; coe = ""; infold = 0
      line = $0; sub(/^  /, "", line); sub(/:[[:space:]]*(#.*)?$/, "", line); gsub(/["\047]/, "", line)
      job = line; next
    }
    injobs && /^    [^ ]/ { infold = 0 }
    injobs && infold { cond = cond " " $0; next }
    /^[[:space:]]*["\047]?environment["\047]?[[:space:]]*:/ {
      if ($0 !~ /^    environment:[[:space:]]*["\047]?(release|release-approval)["\047]?[[:space:]]*(#.*)?$/) { print "BAD\t" $0; next }
      v = $0; sub(/^    environment:[[:space:]]*/, "", v); sub(/[[:space:]]*#.*$/, "", v); gsub(/["\047]/, "", v); env = v; next
    }
    injobs && /^    needs:/ { v = $0; sub(/^    needs:[[:space:]]*/, "", v); needs = v; next }
    injobs && /^    continue-on-error:/ { coe = "yes"; next }
    injobs && /^    if:/ { v = $0; sub(/^    if:[[:space:]]*/, "", v); if (v ~ /^[>|]/) { infold = 1; cond = "" } else cond = v; next }
    END { flush() }
  ' "$path")
  bad=$(printf '%s\n' "$rows" | awk -F'\t' '$1 == "BAD" { print $2 }')
  [ -z "$bad" ] || fail "$file: environment must be a plain job-level release or release-approval: $bad"
  release_jobs=$(printf '%s\n' "$rows" | awk -F'\t' '$2 == "release" { print $1 }')
  approve_jobs=$(printf '%s\n' "$rows" | awk -F'\t' '$2 == "release-approval" { print $1 }')
  if [ -z "$release_jobs" ]; then
    [ -z "$approve_jobs" ] || fail "$file: a release-approval job without a release job"
    continue
  fi
  [ "$approve_jobs" = approve ] || fail "$file: expected exactly one release-approval job named approve, got: $approve_jobs"
  approve_row=$(printf '%s\n' "$rows" | awk -F'\t' '$1 == "approve"')
  [ "$(cut -f5 <<<"$approve_row")" = '' ] || fail "$file: approve must not continue on error"
  while IFS= read -r job; do
    row=$(printf '%s\n' "$rows" | awk -F'\t' -v j="$job" '$1 == j')
    [ "$(cut -f3 <<<"$row")" = approve ] || fail "$file/$job: needs must be exactly approve (got '$(cut -f3 <<<"$row")')"
    # Exact match, so the implicit success() of approve stays: any status
    # function, negation or || would let the job run without the approval.
    cond=$(cut -f4 <<<"$row")
    [ "$cond" = "$expected_if" ] || fail "$file/$job: if must be exactly $expected_if (got '$cond')"
    [ "$(cut -f5 <<<"$row")" = '' ] || fail "$file/$job: must not continue on error"
    found="$found $file:$job"
  done <<<"$release_jobs"
done

[ "${found# }" = "$expected" ] || fail "jobs on release: '${found# }', expected '$expected'"
echo "ok: every job on release runs behind approve ($expected)"
