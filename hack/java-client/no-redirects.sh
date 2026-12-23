#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

# Makes the OkHttp client that a generated Java API client builds for itself
# follow no redirect: every request carries the client's credential, and OkHttp
# follows redirects by default. A caller-supplied OkHttpClient is left as given.
# Safe to run again on a rewritten file; fails when it finds nothing to rewrite.
# Usage: no-redirects.sh <ApiClient.java>

if [ $# -ne 1 ]; then
  echo "Usage: $0 <ApiClient.java>" >&2
  exit 1
fi

FILE="$1"
# Basic regular expressions: parentheses are literal.
BUILDER='OkHttpClient\.Builder builder = new OkHttpClient\.Builder();'
RULE='builder\.followRedirects(false)\.followSslRedirects(false);'

if ! grep -q "^[[:space:]]*${RULE}\$" "$FILE"; then
  sed -i "s/^\([[:space:]]*\)${BUILDER}\$/&\n\1builder.followRedirects(false).followSslRedirects(false);/" "$FILE"
fi

if [ "$(grep -c "^[[:space:]]*${BUILDER}\$" "$FILE")" -ne 1 ] ||
  [ "$(grep -c "^[[:space:]]*${RULE}\$" "$FILE")" -ne 1 ] ||
  ! grep -A1 "^[[:space:]]*${BUILDER}\$" "$FILE" | tail -n 1 | grep -q "^[[:space:]]*${RULE}\$"; then
  echo "ERROR: could not turn redirects off in $FILE" >&2
  exit 1
fi
