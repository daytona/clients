// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { spawnSync } = require('node:child_process')
const path = require('node:path')
const { test } = require('node:test')

test('MCP-only hook fails closed when input is malformed or has no event object', () => {
  // Given unexpected hook payloads, including valid JSON with the wrong shape.
  const inputs = ['', '{', 'null', '[]', '"tool"', '{}', '{"tool_name":null}', '{"tool_name":12}']
  // When the real hook receives each event.
  const statuses = inputs.map((input) => spawnSync(process.execPath, [path.join(__dirname, 'setup/mcp-only.cjs')], {
    input, encoding: 'utf8',
  }).status)
  // Then every event explicitly blocks; none crash with the nonblocking status 1.
  assert.deepEqual(statuses, inputs.map(() => 2))
})
