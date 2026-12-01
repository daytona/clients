#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# Exercise the actual publishing shell without contacting GitHub or registries.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
fail() { echo "FAIL: $*" >&2; exit 1; }
extract() {
  awk -v name="$1" '
    index($0, "- name: " name) || index($0, "        name: " name) { step=1; next }
    step && /^        run: \|$/ { body=1; next }
    body && /^          / { print substr($0, 11); next }
    body && /^$/ { print; next }
    body { exit }
  ' .github/workflows/sdk_publish.yaml > "$2"
  [ -s "$2" ] || fail "missing workflow step: $1"
}
extract 'Refuse a version the registry already has (unless force_republish)' "$tmp/registry"
extract 'Release (or confirm) the shared sandbox-tools module tag' "$tmp/publish"
extract 'Snapshot SDK sources' "$tmp/snapshot"
extract 'Derive registry versions and the release channel (branch rule + gate)' "$tmp/derive"
extract 'Every requested target was built' "$tmp/built"
extract 'Verify, build, vet and test the sandbox-tools module' "$tmp/build"
extract 'Wait for the sandbox-tools module proxy' "$tmp/proxy"
extract 'Write run summary' "$tmp/summarize"
printf 'bash %q && bash %q\n' "$tmp/registry" "$tmp/publish" > "$tmp/checked"

# Read the real job graph, not a separately modeled dependency chain.
job() {
  awk -v job="$1" '
    $0 == "  " job ":" { active=1; next }
    active && /^  [^ ]/ { exit }
    active { print }
  ' .github/workflows/sdk_publish.yaml
}
job build-mcp | grep -qF 'needs: [gate, registry-check]' || fail 'MCP build bypasses preflight'
job build-mcp | grep -qF "if: needs.gate.outputs.mcp != ''" || fail 'historical releases require MCP'
job build-mcp | grep -qF 'working-directory: mcp' || fail 'build tests the wrong module'
job build-mcp | grep -qF 'go-version-file: mcp/go.mod' || fail 'build uses the wrong Go version'
job build-mcp | grep -qF 'name: sdk-src' || fail 'build does not use pinned source'
job publish | grep 'needs: \[' | grep -qw build-mcp || fail 'publish does not depend on MCP build'
# shellcheck disable=SC2016 # GitHub expressions are literal workflow text.
job publish | grep -F 'mcp: ${{ steps.mcp_publish.outcome }}' > /dev/null || fail 'MCP tag outcome missing'
job mcp-proxy | grep -qF 'needs: [gate, publish]' || fail 'proxy does not wait for publication'
job mcp-proxy | grep -qF "needs.publish.outputs.mcp == 'success'" || fail 'proxy ignores tag outcome'
for dependency in build-mcp mcp-proxy; do
  job summary | grep 'needs: \[' | grep -qw "$dependency" || fail "summary omits $dependency"
done
# shellcheck disable=SC2016 # GitHub expressions are literal workflow text.
for binding in 'MCP_BUILD: ${{ needs.build-mcp.result }}' 'MCP_PROXY: ${{ needs.mcp-proxy.result }}' \
  'MCP_PUBLISH: ${{ needs.publish.outputs.mcp }}'; do
  job summary | grep -F "$binding" > /dev/null || fail "summary omits $binding"
done

# The fake transport implements immutable refs, including annotated-tag peeling.
cat > "$tmp/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CALLS"
case "$*" in
  *'/git/matching-refs/'*)
    [ "$TAG_STATE" != error ] || exit 1
    if [ "$TAG_STATE" != absent ]; then echo "refs/tags/$MCP_TAG"; fi ;;
  *'/commits/'*)
    case "$TAG_STATE" in
      same|annotated) echo "$SOURCE_SHA" ;;
      different) echo bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb ;;
      *) exit 1 ;;
    esac ;;
  *'/git/refs -f ref=refs/tags/mcp/'*)
    [ "$TAG_STATE" = absent ] && [ "${CREATE_FAIL:-false}" != true ] ;;
  *) echo "unexpected gh: $*" >&2; exit 1 ;;
esac
SH
cat > "$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CALLS"
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
code=$PROXY_CODE
if [ "$code" = retry ]; then
  if [ -f "$RUNNER_TEMP/retried" ]; then code=200
  else touch "$RUNNER_TEMP/retried"; code=404
  fi
fi
printf '%s' "$PROXY_BODY" > "$out"
printf '%s' "$code"
exit "${CURL_EXIT:-0}"
SH
cat > "$tmp/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'go %s\n' "$*" >> "$CALLS"
[ "$*" != "${GO_FAIL:-}" ]
SH
cat > "$tmp/bin/sleep" <<'SH'
#!/usr/bin/env bash
echo sleep >> "$CALLS"
SH
# Record snapshot inputs instead of creating a release archive.
cat > "$tmp/bin/tar" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" >> "$CALLS"
SH
cat > "$tmp/bin/ls" <<'SH'
#!/usr/bin/env bash
exit 0
SH
cat > "$tmp/bin/git" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'rev-parse -q --verify refs/tags/'*)
    case "$TAG_STATE" in
      absent) exit 1 ;;
      same|annotated) echo "$SOURCE_SHA" ;;
      different) echo bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb ;;
      *) exit 1 ;;
    esac ;;
  *) echo "unexpected git: $*" >&2; exit 1 ;;
esac
SH
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH" RUNNER_TEMP="$tmp"
export GITHUB_REPOSITORY=daytona/clients SOURCE_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export MCP_VERSION=v2.1.0 MCP_TAG=mcp/v2.1.0 MCP_MODULE=github.com/daytona/clients/mcp/v2
export PYPI_VERSION="" NPM_VERSION="" CLI_VERSION="" UPGRADE_NPM="" UPGRADE_PYPI="" NPM_DIST_TAG="" GO_VERSION=""
export GITHUB_STEP_SUMMARY="$tmp/summary" CALLS="$tmp/calls"

run_case() {
  : > "$CALLS"
  : > "$GITHUB_STEP_SUMMARY"
  rm -f "$tmp/retried"
  local rc=0
  bash "$2" > "$tmp/output" 2>&1 || rc=$?
  case "$1" in
    success) [ "$rc" -eq 0 ] || { cat "$tmp/output"; fail "$2: exit $rc"; } ;;
    failure) [ "$rc" -ne 0 ] || fail "$2 unexpectedly succeeded" ;;
  esac
}

for FORCE in false true; do
  export FORCE
  for TAG_STATE in absent same annotated different error; do
    export TAG_STATE
    for PROXY_CODE in 200 404 410 403 500; do
      export PROXY_CODE
      for listed in true false; do
        # Given: a release state returned by GitHub and the module proxy.
        if [ "$listed" = true ]; then PROXY_BODY=$'v2.0.0\nv2.1.0\n'
        else PROXY_BODY=$'v2.0.0\nv2.1.0-alpha.1\n'; fi
        export PROXY_BODY
        want=failure
        if [[ "$TAG_STATE" != different && "$TAG_STATE" != error ]] \
          && { [[ "$PROXY_CODE" = 404 || "$PROXY_CODE" = 410 ]] \
            || [[ "$PROXY_CODE" = 200 && ( "$listed" = false || ( "$FORCE" = true && "$TAG_STATE" != absent ) ) ]]; }; then want=success; fi
        # When: preflighting the module, even during force_republish.
        run_case "$want" "$tmp/registry"
        # Then: the state is accepted only if immutable source identity holds.
        ! grep -q '/git/refs ' "$CALLS" || fail 'preflight wrote a ref'
        ! grep -q '/@v/v2.1.0.info' "$CALLS" || fail 'preflight cached an absent version'
      done
    done
  done
done
export FORCE=true TAG_STATE=absent PROXY_CODE=200 PROXY_BODY=v2.1.0
# Given: a proxy-listed version with no tag; when: resuming the whole sequence.
run_case failure "$tmp/checked"
# Then: no replacement ref is created.
! grep -q '/git/refs ' "$CALLS" || fail 'resume recreated an immutable version'
export PROXY_BODY="" CURL_EXIT=18
run_case failure "$tmp/registry"
export CURL_EXIT=0

for MCP_VERSION in v2.1.0 v2.2.0-alpha.1; do
  export MCP_VERSION MCP_TAG="mcp/$MCP_VERSION"
  for TAG_STATE in absent same annotated different error; do
    export TAG_STATE
    # Given: the live tag after approval; when: publishing from the pinned SHA.
    want=success
    case "$TAG_STATE" in different|error) want=failure ;; esac
    run_case "$want" "$tmp/publish"
    # Then: only an absent tag is created; an existing tag is never moved.
    if [ "$TAG_STATE" = absent ]; then
      grep -qF "/git/refs -f ref=refs/tags/$MCP_TAG -f sha=$SOURCE_SHA" "$CALLS" || fail 'wrong source tag'
    else
      ! grep -q '/git/refs ' "$CALLS" || fail 'existing tag changed'
    fi
  done
done
export TAG_STATE=absent CREATE_FAIL=true
run_case failure "$tmp/publish"
export CREATE_FAIL=false MCP_VERSION="" FORCE=false
# Given: historical source without MCP; when: checking the legacy registry set.
run_case success "$tmp/registry"
# Then: MCP adds no dependency on GitHub or the module proxy.
[ ! -s "$CALLS" ] || fail 'historical release contacted MCP registry'

mkdir "$tmp/source"
mkdir -p "$tmp/source/.publish-tools"
ln -s "$PWD/scripts" "$tmp/source/.publish-tools/scripts"
export VERSION_INPUT=v2.2.0-alpha.1 GITHUB_OUTPUT="$tmp/outputs"
export PUBLISH_PYPI=false PUBLISH_NPM=false PUBLISH_GO=false PUBLISH_UPGRADE=false
for present in false true; do
  # Given: a source tree before or after the module was introduced.
  if [ "$present" = true ]; then mkdir "$tmp/source/mcp"; fi
  # When: packing the actual workflow snapshot.
  (cd "$tmp/source"; run_case success "$tmp/snapshot")
  # Then: MCP is included only when present (the CLI replaces it locally).
  if [ "$present" = true ]; then
    grep -qxF mcp "$CALLS" || fail 'module missing from snapshot'
  else
    ! grep -qxF mcp "$CALLS" || fail 'historical snapshot requires MCP'
  fi
  if [ "$present" = true ]; then
    printf 'module github.com/daytona/clients/mcp/v2\n' > "$tmp/source/mcp/go.mod"
  fi
  for PUBLISH_CLI in true false; do
    # Given: the optional module and a CLI target independent of publish_go.
    export PUBLISH_CLI TAG_STATE=absent
    : > "$GITHUB_OUTPUT"
    # When: deriving the actual gate's outputs from a prerelease source.
    (cd "$tmp/source"; run_case success "$tmp/derive")
    # Then: only CLI releases containing the module request its tag.
    if [ "$present/$PUBLISH_CLI" = true/true ]; then
      grep -qxF 'mcp_tag=mcp/v2.2.0-alpha.1' "$GITHUB_OUTPUT" || fail 'CLI release omitted MCP tag'
    else
      grep -qxF 'mcp_tag=' "$GITHUB_OUTPUT" || fail 'unrequested MCP module was tagged'
    fi
  done
done
export PUBLISH_CLI=true TAG_STATE=different
# Given: an MCP tag at another commit; when: deriving the release.
(cd "$tmp/source"; run_case failure "$tmp/derive")
# Then: the MCP conflict is caught before the generic release-tag check.
grep -qF 'MCP tag mcp/v2.2.0-alpha.1 already points at' "$tmp/output" || fail 'MCP gate conflict missing'
export TAG_STATE=absent
printf 'module github.com/daytona/clients/mcp/v3\n' > "$tmp/source/mcp/go.mod"
# Given: a module from another major; when: deriving a CLI prerelease.
(cd "$tmp/source"; run_case failure "$tmp/derive")
# Then: malformed source cannot emit a module release.
grep -qF 'release major 2 must match' "$tmp/output" || fail 'MCP gate major check missing'

# Run the actual build shell with a failing compiler/test double.
export GO_FAIL=""
run_case success "$tmp/build"
for GO_FAIL in 'mod verify' 'build ./...' 'vet ./...' 'test -race -count=1 ./...'; do
  grep -qxF "go $GO_FAIL" "$CALLS" || fail "build omits go $GO_FAIL"
done
for GO_FAIL in 'mod verify' 'build ./...' 'vet ./...' 'test -race -count=1 ./...'; do
  export GO_FAIL
  run_case failure "$tmp/build"
done
export PYPI_VERSION="" NPM_VERSION="" CLI_VERSION=2.1.0 UPGRADE_VERSION="" GO_VERSION=""
export PY_BUILD=skipped NPM_BUILD=skipped CLI_BUILD=success UPGRADE_BUILD=skipped GO_BUILD=skipped
export MCP_VERSION=v2.1.0
for MCP_BUILD in success skipped failure cancelled; do
  export MCP_BUILD
  want=failure
  if [ "$MCP_BUILD" = success ]; then want=success; fi
  run_case "$want" "$tmp/built"
done
export MCP_VERSION="" MCP_BUILD=skipped
run_case success "$tmp/built"
echo 'mcp-publish: build dependency and failure guards passed'

source scripts/mcp-publish-proxy-cases.sh
echo 'mcp-publish: all workflow shell tests passed'
