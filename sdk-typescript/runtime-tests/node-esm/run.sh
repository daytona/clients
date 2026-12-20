#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# shellcheck source-path=SCRIPTDIR/.. source=lib.sh
source "$RUNTIME_LIB"
install_sdk
make_context_dir
result="$(node test.mjs)"
assert_response "$result"
# A working-directory dotenv file loaded by `node --env-file` or a dotenv
# preload must not choose the API endpoint (dotenv-endpoint.mjs).
npm install --silent --no-save dotenv
node "$RUNTIME_TESTS_DIR/dotenv-endpoint.mjs" node-env-file
node "$RUNTIME_TESTS_DIR/dotenv-endpoint.mjs" node-dotenv-preload
