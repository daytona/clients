#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
#
# Tests for postprocess.sh: path parameters are rewritten to %20 spaces, a
# call it cannot rewrite fails the run (also next to a rewritten call on the
# same line), and a rewritten client passes a second run unchanged.
#
# Usage: bash hack/ruby-client/postprocess.test.sh

set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/postprocess.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

failures=0
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}

# shellcheck disable=SC2016 # Ruby source, not shell expansions
ok_line="local_var_path = '/s/{a}/c/{b}'.sub('{a}', CGI.escape(session_id.to_s)).sub('{b}', CGI.escape(command_id.to_s))"
# shellcheck disable=SC2016
want_line="local_var_path = '/s/{a}/c/{b}'.sub('{a}', CGI.escape(session_id.to_s).gsub('+', '%20')).sub('{b}', CGI.escape(command_id.to_s).gsub('+', '%20'))"

mkdir -p "$work/ok"
printf '%s\n' "$ok_line" > "$work/ok/api.rb"
if ! bash "$script" "$work/ok" >/dev/null 2>&1; then
  fail "rewritable client was refused"
elif [ "$(cat "$work/ok/api.rb")" != "$want_line" ]; then
  fail "unexpected rewrite: $(cat "$work/ok/api.rb")"
fi
if ! bash "$script" "$work/ok" >/dev/null 2>&1 || [ "$(cat "$work/ok/api.rb")" != "$want_line" ]; then
  fail "second run changed or refused a rewritten client"
fi

mkdir -p "$work/mixed"
# shellcheck disable=SC2016
printf '%s\n' "x = CGI.escape(session_id.to_s) + CGI.escape(sessionId.to_s)" > "$work/mixed/api.rb"
if bash "$script" "$work/mixed" >/dev/null 2>&1; then
  fail "a line with one rewritten and one unrewritten call was accepted"
fi

mkdir -p "$work/none"
printf '%s\n' "x = 1" > "$work/none/api.rb"
if bash "$script" "$work/none" >/dev/null 2>&1; then
  fail "a client without path parameters was accepted"
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "postprocess.sh: all tests passed"
