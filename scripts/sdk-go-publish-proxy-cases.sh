#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# Sourced by sdk-go-publish_test.sh; reuse its workflow extraction and fake transport.
tmp=${tmp:?source this file from scripts/sdk-go-publish_test.sh}
# The go-proxy job waits for the module proxy and checks the version it reports.
export TAG_STATE=absent
for PROXY_CODE in 200 retry; do
  export PROXY_CODE PROXY_BODY='{"Version":"v2.1.0"}'
  run_case success "$tmp/proxy"
  grep -qF 'https://proxy.golang.org/go.daytona.com/sdk/v2/@v/v2.1.0.info' "$CALLS" || fail 'proxy not asked for the version'
  if [ "$PROXY_CODE" = retry ]; then grep -q '^sleep$' "$CALLS" || fail 'proxy was not retried'; fi
done
export PROXY_CODE=200
for body_kind in wrong malformed missing; do
  case "$body_kind" in
    wrong) PROXY_BODY='{"Version":"v2.1.1"}' ;;
    malformed) PROXY_BODY='not JSON' ;;
    missing) PROXY_BODY='{}' ;;
  esac
  export PROXY_BODY
  run_case failure "$tmp/proxy"
done
# shellcheck disable=SC2016 # Literal shell code, executed by the child bash.
sed -E 's/deadline=\$\(\( SECONDS \+ [0-9]+ \)\)/deadline=$(( SECONDS - 1 ))/' "$tmp/proxy" > "$tmp/expired"
# shellcheck disable=SC2016 # Match literal shell code, not the current clock.
grep -qF 'deadline=$(( SECONDS - 1 ))' "$tmp/expired" || fail 'could not expire the proxy deadline'
export PROXY_BODY='{"Version":"v2.1.0"}'
for PROXY_CODE in 404 410 429 500 403; do
  export PROXY_CODE
  run_case failure "$tmp/expired"
done
export PROXY_CODE=200 CURL_EXIT=18
run_case failure "$tmp/expired"
