#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# Tests for no-redirects.sh: every urllib3 request of a sync client and the
# aiohttp request of an async client get redirects off, a second run leaves the
# file unchanged, a client it cannot fully rewrite fails the run, and the
# checked-in clients are already rewritten.
#
# Usage: bash hack/python-client/no-redirects.test.sh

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

cat > "$work/sync.py" <<'PY'
import urllib3
r = self.pool_manager.request(
    method,
    preload_content=False
)
r = self.pool_manager.request(
    preload_content=False,
    timeout=timeout)
PY
if ! bash "$script" "$work/sync.py" >/dev/null 2>&1; then
  fail "sync client was refused"
elif [ "$(grep -c 'redirect=False' "$work/sync.py")" -ne 2 ]; then
  fail "sync client not fully rewritten: $(cat "$work/sync.py")"
fi
before="$(cat "$work/sync.py")"
if ! bash "$script" "$work/sync.py" >/dev/null 2>&1 || [ "$(cat "$work/sync.py")" != "$before" ]; then
  fail "second run changed or refused a rewritten sync client"
fi

cat > "$work/async.py" <<'PY'
import aiohttp
        args = {
            "method": method,
            "headers": headers
        }
        r = await pool_manager.request(**args)
PY
if ! bash "$script" "$work/async.py" >/dev/null 2>&1; then
  fail "async client was refused"
elif ! grep -q '"allow_redirects": False' "$work/async.py"; then
  fail "async client not rewritten: $(cat "$work/async.py")"
fi
before="$(cat "$work/async.py")"
if ! bash "$script" "$work/async.py" >/dev/null 2>&1 || [ "$(cat "$work/async.py")" != "$before" ]; then
  fail "second run changed or refused a rewritten async client"
fi

cat > "$work/partial.py" <<'PY'
import urllib3
r = self.pool_manager.request(method, url)
r = self.pool_manager.request(
    preload_content=False
)
PY
if bash "$script" "$work/partial.py" >/dev/null 2>&1; then
  fail "a sync client with a request it cannot rewrite was accepted"
fi

for rest in "$root"/*-client-python*/daytona_*/rest.py; do
  cp "$rest" "$work/check.py"
  bash "$script" "$work/check.py" >/dev/null 2>&1 || fail "${rest#"$root/"} cannot be rewritten"
  cmp -s "$rest" "$work/check.py" || fail "${rest#"$root/"} still follows redirects"
done

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "no-redirects.sh: all tests passed"
