// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { spawnSync } = require('node:child_process')
const path = require('node:path')
const { test } = require('node:test')

// The coding agent's session: Firegoat sets the prompt's DAYTONA_API_KEY on it.
const agent = { ...process.env, DAYTONA_API_KEY: 'local-fixture' }

test('MCP-only hook fails closed in the agent session when input is malformed or has no event object', () => {
  // Given unexpected hook payloads, including valid JSON with the wrong shape.
  const inputs = ['', '{', 'null', '[]', '"tool"', '{}', '{"tool_name":null}', '{"tool_name":12}']
  // When the real hook receives each event in the agent's session.
  const statuses = inputs.map((input) => spawnSync(process.execPath, [path.join(__dirname, 'setup/mcp-only.cjs')], {
    input, encoding: 'utf8', env: agent,
  }).status)
  // Then every event explicitly blocks; none crash with the nonblocking status 1.
  assert.deepEqual(statuses, inputs.map(() => 2))
})

test('MCP-only hook leaves a session without the eval credential alone', () => {
  // Given the session that grades the run, which has no DAYTONA_API_KEY.
  const env = { ...process.env }
  delete env.DAYTONA_API_KEY
  // When it calls built-in tools, including the one that returns its result.
  const statuses = ['Read', 'Grep', 'Bash', 'StructuredOutput', '{'].map((name) => spawnSync(
    process.execPath, [path.join(__dirname, 'setup/mcp-only.cjs')],
    { input: name === '{' ? name : JSON.stringify({ tool_name: name }), encoding: 'utf8', env },
  ).status)
  // Then the hook allows every call.
  assert.deepEqual(statuses, [0, 0, 0, 0, 0])
})
