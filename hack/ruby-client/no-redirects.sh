#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

# Makes a generated Ruby API client follow no redirect unless a call passes
# follow_location: true. Every request carries the client's credential, and the
# generator's `opts[:follow_location] || true` ignores follow_location: false.
# Safe to run again on a rewritten file; fails when it finds nothing to rewrite.
# Usage: no-redirects.sh <api_client.rb>

if [ $# -ne 1 ]; then
  echo "Usage: $0 <api_client.rb>" >&2
  exit 1
fi

FILE="$1"

sed -i -E 's/^([[:space:]]*)follow_location = opts\[:follow_location\] \|\| true$/\1follow_location = opts.fetch(:follow_location, false)/' "$FILE"

if [ "$(grep -c '^[[:space:]]*follow_location = opts.fetch(:follow_location, false)$' "$FILE")" -ne 1 ] ||
  grep -q 'follow_location\] || true' "$FILE"; then
  echo "ERROR: could not turn redirects off in $FILE" >&2
  exit 1
fi
