#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# shellcheck source-path=SCRIPTDIR/.. source=lib.sh
source "$RUNTIME_LIB"
install_traps
rm -rf .next
install_sdk
make_context_dir

export NEXT_TELEMETRY_DISABLED=1
BUILD_LOG="$PWD/next-build.log"
npm run build >"$BUILD_LOG" 2>&1
# Only the traced output: move node_modules away, so the server cannot fall
# back to the project's own install.
mv node_modules node_modules.build
start_server_on_free_port "$PWD/next-start.log" "http://127.0.0.1:{PORT}/" env HOSTNAME=127.0.0.1 PORT="{PORT}" node .next/standalone/server.js
result="$(curl -sf -m 60 "http://127.0.0.1:$PORT/api/sandboxes")"
assert_response "$result"
