#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# Tests for no-redirects.sh: the generator's follow_location default becomes
# false (and follow_location: false is honoured), a second run leaves the file
# unchanged, a file without the line fails the run, and the checked-in clients
# are already rewritten.
#
# Usage: bash hack/ruby-client/no-redirects.test.sh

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

want='      follow_location = opts.fetch(:follow_location, false)'
printf '%s\n' '      follow_location = opts[:follow_location] || true' > "$work/api_client.rb"
if ! bash "$script" "$work/api_client.rb" >/dev/null 2>&1; then
  fail "generated client was refused"
elif [ "$(cat "$work/api_client.rb")" != "$want" ]; then
  fail "unexpected rewrite: $(cat "$work/api_client.rb")"
fi
if ! bash "$script" "$work/api_client.rb" >/dev/null 2>&1 || [ "$(cat "$work/api_client.rb")" != "$want" ]; then
  fail "second run changed or refused a rewritten client"
fi

printf '%s\n' 'x = 1' > "$work/other.rb"
if bash "$script" "$work/other.rb" >/dev/null 2>&1; then
  fail "a client without follow_location was accepted"
fi

for client in api-client-ruby/lib/daytona_api_client toolbox-api-client-ruby/lib/daytona_toolbox_api_client \
  analytics-api-client-ruby/lib/daytona_analytics_api_client; do
  if ! grep -qx "$want" "$root/$client/api_client.rb"; then
    fail "$client/api_client.rb follows redirects by default"
  fi
done

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "no-redirects.sh: all tests passed"
