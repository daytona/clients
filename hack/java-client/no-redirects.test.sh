#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# Tests for no-redirects.sh: the OkHttp builder of a generated client turns
# redirects off, a second run leaves the file unchanged, a file without the
# builder fails the run, and the checked-in clients are what the script makes
# of them (it accepts them and leaves them unchanged).
#
# Usage: bash hack/java-client/no-redirects.test.sh

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
script="$here/no-redirects.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

failures=0
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}

builder='        OkHttpClient.Builder builder = new OkHttpClient.Builder();'
rule='        builder.followRedirects(false).followSslRedirects(false);'
after='        builder.addNetworkInterceptor(getProgressInterceptor());'
printf '%s\n' "$builder" "$after" > "$work/ApiClient.java"
want="$(printf '%s\n' "$builder" "$rule" "$after")"
if ! bash "$script" "$work/ApiClient.java" >/dev/null 2>&1; then
  fail "generated client was refused"
elif [ "$(cat "$work/ApiClient.java")" != "$want" ]; then
  fail "unexpected rewrite: $(cat "$work/ApiClient.java")"
fi
if ! bash "$script" "$work/ApiClient.java" >/dev/null 2>&1 || [ "$(cat "$work/ApiClient.java")" != "$want" ]; then
  fail "second run changed or refused a rewritten client"
fi

printf '%s\n' 'class ApiClient {}' > "$work/Other.java"
if bash "$script" "$work/Other.java" >/dev/null 2>&1; then
  fail "a client without the OkHttp builder was accepted"
fi

for client in api-client-java/src/main/java/io/daytona/api/client \
  toolbox-api-client-java/src/main/java/io/daytona/toolbox/client \
  analytics-api-client-java/src/main/java/io/daytona/analytics/api/client; do
  copy="$work/$(basename "$(dirname "$client")")-ApiClient.java"
  cp "$root/$client/ApiClient.java" "$copy"
  if ! bash "$script" "$copy" >/dev/null 2>&1; then
    fail "$client/ApiClient.java was refused"
  elif ! cmp -s "$copy" "$root/$client/ApiClient.java"; then
    fail "$client/ApiClient.java follows redirects by default"
  fi
done

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "no-redirects.sh: all tests passed"
