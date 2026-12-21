#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# shellcheck source-path=SCRIPTDIR/.. source=lib.sh
source "$RUNTIME_LIB"
require_binary bun "https://bun.sh"
rm -rf node_modules bun.lock bun.lockb
bun add --silent "$SDK_TARBALL"
result="$(bun run test.ts)"
assert_response "$result"
# Bun loads the working directory's .env on its own: it must not choose the
# API endpoint (dotenv-endpoint.mjs).
node "$RUNTIME_TESTS_DIR/dotenv-endpoint.mjs" bun
