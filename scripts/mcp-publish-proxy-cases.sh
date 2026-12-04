#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# Sourced by mcp-publish_test.sh; reuse its extracted workflow and offline harness.
tmp=${tmp:?source this file from scripts/mcp-publish_test.sh}
# Proxy visibility is checked after tagging, with bounded retries and exact metadata.
export MCP_VERSION=v2.1.0 PROXY_BODY='{"Version":"v2.1.0"}'
for PROXY_CODE in 200 retry; do
  export PROXY_CODE
  run_case success "$tmp/proxy"
  grep -qF "https://proxy.golang.org/$MCP_MODULE/@v/$MCP_VERSION.info" "$CALLS" || fail 'wrong module proxy URL'
  grep -qxF "Sandbox-tools module proxy: https://proxy.golang.org/$MCP_MODULE/@v/$MCP_VERSION.info" "$GITHUB_STEP_SUMMARY" || fail 'proxy visibility URL not reported'
  if [ "$PROXY_CODE" = retry ]; then grep -qx sleep "$CALLS" || fail 'proxy did not retry'; fi
done
export PROXY_CODE=200
for body_kind in wrong missing malformed; do
  case "$body_kind" in
    wrong) PROXY_BODY='{"Version":"v2.1.1"}' ;;
    missing) PROXY_BODY='{}' ;;
    malformed) PROXY_BODY='not JSON' ;;
  esac
  export PROXY_BODY
  run_case failure "$tmp/proxy"
done
# Expire the clock only, leaving the workflow retry implementation intact.
# shellcheck disable=SC2016 # Literal shell code executed by the child bash.
sed -E 's/deadline=\$\(\( SECONDS \+ [0-9]+ \)\)/deadline=$(( SECONDS - 1 ))/' "$tmp/proxy" > "$tmp/expired"
grep -qF 'SECONDS - 1' "$tmp/expired" || fail 'proxy deadline was not expired'
export PROXY_BODY='{"Version":"v2.1.0"}'
for PROXY_CODE in 404 410 429 500; do
  export PROXY_CODE
  run_case failure "$tmp/expired"
done
export PROXY_CODE=200 CURL_EXIT=18
run_case failure "$tmp/expired"
export CURL_EXIT=0

# Given: a terminal status while the normal workflow deadline is still live.
# Fail fast if a regression sends this case into the retry loop.
# shellcheck disable=SC2016 # CALLS is expanded by the child shell, not this writer.
printf '#!/usr/bin/env bash\necho sleep >> "$CALLS"\nexit 1\n' > "$tmp/bin/sleep"
export PROXY_CODE=403
# When.
run_case failure "$tmp/proxy"
# Then: terminal failures never wait or make a second request.
! grep -qx sleep "$CALLS" || fail 'terminal proxy status retried'
[ "$(wc -l < "$CALLS")" -eq 1 ] || fail 'terminal proxy status made multiple requests'

# Supply empty defaults for the actual summary step's environment bindings.
while read -r variable; do export "$variable="; done < <(
  job summary | sed -nE 's/^          ([A-Z_0-9]+):.*/\1/p'
)
export MCP_VERSION=v2.1.0 MCP_TAG=mcp/v2.1.0 MCP_MODULE=github.com/daytona/clients/mcp/v2
export MCP_BUILD=success MCP_PUBLISH=success PUBLISH_RESULT=success
for MCP_PROXY in success failure cancelled; do
  export MCP_PROXY
  want=failure
  if [ "$MCP_PROXY" = success ]; then want=success; fi
  run_case "$want" "$tmp/summarize"
  grep -qF 'go get github.com/daytona/clients/mcp/v2@v2.1.0' "$GITHUB_STEP_SUMMARY" || fail 'MCP summary row missing'
  if [ "$MCP_PROXY" != success ]; then
    grep -qF 'TAGGED, MODULE PROXY NOT SERVING — re-run the mcp-proxy job' "$GITHUB_STEP_SUMMARY" || fail 'proxy failure hidden'
  fi
done
export MCP_VERSION="" MCP_BUILD=skipped MCP_PUBLISH=skipped MCP_PROXY=skipped
run_case success "$tmp/summarize"
grep 'Sandbox tools' "$GITHUB_STEP_SUMMARY" | grep -qF 'skipped (not requested)' || fail 'historical MCP summary not skipped'
echo 'mcp-publish: proxy visibility and summary status checks passed'
