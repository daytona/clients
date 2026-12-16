#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

set -euo pipefail
rm -rf node_modules package-lock.json dist
npm install --silent
npm install --silent "$API_CLIENT_TARBALL" "$TOOLBOX_API_CLIENT_TARBALL" "$ANALYTICS_API_CLIENT_TARBALL" "$SDK_TARBALL"
# esbuild eagerly resolves require('expand-tilde') at bundle time
npm install --silent expand-tilde
npm run build >/dev/null
node dist/test.js
# The bundle must also run with no node_modules in reach, and explain the missing OpenTelemetry packages.
# It runs from a working directory that has its own copy of @opentelemetry/api, which must not be loaded.
isolated="$(mktemp -d)"
trap 'rm -rf "$isolated"' EXIT
mkdir -p "$isolated/app" "$isolated/cwd/node_modules/@opentelemetry/api"
cp dist/isolated.js "$isolated/app/"
echo '{"name":"@opentelemetry/api","version":"0.0.0","main":"index.js"}' >"$isolated/cwd/node_modules/@opentelemetry/api/package.json"
echo "require('fs').writeFileSync('$isolated/loaded', 'x'); module.exports = {}" >"$isolated/cwd/node_modules/@opentelemetry/api/index.js"
(cd "$isolated/cwd" && env -u NODE_PATH node ../app/isolated.js)
if [ -e "$isolated/loaded" ]; then
  echo "FAIL: @opentelemetry/api was loaded from the working directory"
  exit 1
fi
