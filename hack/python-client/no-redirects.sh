#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

# Turns redirects off in a generated Python REST client. Every request carries
# the client's credential, and urllib3 (sync) and aiohttp (async) follow
# redirects by default. Safe to run again on a rewritten file; fails when it
# cannot rewrite every request.
# Usage: no-redirects.sh <rest.py>

if [ $# -ne 1 ]; then
  echo "Usage: $0 <rest.py>" >&2
  exit 1
fi

REST="$1"

if grep -q "^import aiohttp" "$REST"; then
  sed -i -E 's/^([[:space:]]*)"headers": headers$/\1"headers": headers,\n\1"allow_redirects": False/' "$REST"
  if [ "$(grep -c '"allow_redirects": False' "$REST")" -ne 1 ] || [ "$(grep -c 'pool_manager\.request(\*\*args)' "$REST")" -ne 1 ]; then
    echo "ERROR: could not turn redirects off in $REST" >&2
    exit 1
  fi
else
  sed -i -E 's/preload_content=False(, redirect=False)?/preload_content=False, redirect=False/g' "$REST"
  calls=$(grep -c "self\.pool_manager\.request(" "$REST" || true)
  off=$(grep -c "redirect=False" "$REST" || true)
  if [ "$calls" -eq 0 ] || [ "$calls" -ne "$off" ]; then
    echo "ERROR: $off of $calls requests in $REST follow no redirect" >&2
    exit 1
  fi
fi
