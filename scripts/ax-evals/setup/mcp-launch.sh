#!/usr/bin/env bash
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# Firegoat injects prompt credentials only after setup. Provision at connection
# time, before launching the stdio server; never print setup output to stdout.
set -euo pipefail
binary=${DAYTONA_AX_BINARY:-/opt/daytona-cli/bin/daytona}
state=${DAYTONA_AX_STATE:-/opt/daytona-mcp}
mode=$(cat "$state/mode" 2>/dev/null || printf '%s' project)
args=(mcp)
owned=""
child=""
# shellcheck disable=SC2329 # Registered as the EXIT trap, not called directly.
cleanup() {
  if [ -n "$child" ]; then
    kill "$child" 2>/dev/null || true
    wait "$child" 2>/dev/null || true
  fi
  if [ -n "$owned" ]; then
    # --no-wait accepts deletion without blocking the MCP client's shutdown.
    "$binary" sandbox delete "$owned" --no-wait --yes >&2 ||
      echo "could not delete eval sandbox; its lifetime remains bounded" >&2
  fi
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
# The session that grades the run reads the same .mcp.json: it gets no server,
# so it creates no fixture of its own and calls nothing.
if ! node "$state/mcp-agent.cjs"; then
  echo "the eval's Daytona MCP serves only the evaluated agent's session" >&2
  exit 1
fi
case "$mode" in
  sandbox|csv)
    label="ax_eval_fixture=$mode"
    [ "$mode" != csv ] || label=ax_eval_input=true
    # --no-wait preserves the id even if booting takes longer than the CLI wait.
    owned=$("$binary" sandbox create --no-wait --output json \
      --name "ax-eval-$(date +%s)-$$" --label "$label" \
      --lifecycle-timeout 30m --on-lifecycle-timeout delete \
      --idle-timeout 10m --on-idle-timeout delete |
      node -e '
        let data = ""
        process.stdin.on("data", (chunk) => {
          data += chunk
          if (data.length > 1024 * 1024) process.exit(1)
        })
        process.stdin.on("end", () => {
          const { id } = JSON.parse(data)
          if (typeof id !== "string" || !/^[A-Za-z0-9_-]+$/.test(id)) process.exit(1)
          process.stdout.write(id)
        })
      ')
    if [ "$mode" = sandbox ]; then
      args+=(--sandbox "$owned")
    else
      "$binary" sandbox wait "$owned" --for running --timeout 5m >&2
      "$binary" sandbox exec "$owned" -- mkdir -p /tmp/ax-eval >&2
      printf 'region,quantity,unit_price\nEast,2,10\nWest,3,15\nEast,5,5\nWest,1,15\n' |
        "$binary" sandbox cp - "$owned:/tmp/ax-eval/sales.csv" >&2
    fi
    ;;
  project) ;;
  *) echo "unknown MCP eval mode: $mode" >&2; exit 1 ;;
esac
# An explicit stdin redirect keeps the protocol open for the background child.
"$binary" "${args[@]}" <&0 &
child=$!
status=0
wait "$child" || status=$?
child=""
exit "$status"
