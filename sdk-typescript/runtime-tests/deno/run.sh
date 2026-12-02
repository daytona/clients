#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# shellcheck source-path=SCRIPTDIR/.. source=lib.sh
source "$RUNTIME_LIB"
require_binary deno "https://deno.com"
install_sdk
# Over HTTPS, as against a real deployment: Deno's node:https keeps
# connections alive (its node:http does not), which the bulk-read check needs.
# The mock's certificate is trusted through DENO_CERT (fetch) and
# NODE_EXTRA_CA_CERTS (node:https, which needs --allow-sys=ca to read it).
tls_flags=()
if [ -n "${RUNTIME_TEST_TLS_API_URL:-}" ]; then
  export DAYTONA_V2_API_URL="$RUNTIME_TEST_TLS_API_URL" DENO_CERT="$RUNTIME_TEST_TLS_CA" NODE_EXTRA_CA_CERTS="$RUNTIME_TEST_TLS_CA"
  tls_flags=(--allow-sys=ca)
elif [ -n "${CI:-}" ] && [ "${CI}" != false ]; then
  echo "FAIL: no HTTPS mock (openssl missing?); CI runs Deno over HTTPS" >&2
  exit 1
else
  echo "NOTE: no HTTPS mock (openssl missing?); running Deno over plain HTTP"
fi
result="$(deno run --allow-env --allow-net=127.0.0.1 --allow-read "${tls_flags[@]}" --no-lock --no-check test.ts)"
assert_response "$result"
