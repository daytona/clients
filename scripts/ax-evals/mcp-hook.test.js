// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { spawnSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { test } = require('node:test')

const hook = path.join(__dirname, 'setup/mcp-only.cjs')
const agentCheck = path.join(__dirname, 'setup/mcp-agent.cjs')

// A project whose harness launch file gives the agent its own configuration
// directory, as Firegoat's /app/.acpxrc.json does.
function project(t, launch) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-session-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  if (launch !== undefined) fs.writeFileSync(path.join(dir, '.acpxrc.json'), launch)
  return dir
}
const launchFile = JSON.stringify({
  agents: { target: { command: 'sh', args: ['-c', 'exec "$@"', 'sh', 'env', 'CLAUDE_CONFIG_DIR=/logs/agent/sessions', 'claude-agent-acp'] } },
  defaultAgent: 'target',
})
function env(projectDir, configDir) {
  const result = { ...process.env, CLAUDE_PROJECT_DIR: projectDir }
  delete result.CLAUDE_CONFIG_DIR
  if (configDir !== undefined) result.CLAUDE_CONFIG_DIR = configDir
  return result
}

test('the agent check names the session the harness launch file configures, and fails closed without one', (t) => {
  // Given projects with and without a usable launch file.
  const launched = project(t, launchFile)
  const cases = [
    [env(launched, '/logs/agent/sessions'), 0],
    [env(launched, '/logs/agent/sessions/'), 0],
    [env(launched, '/logs/verifier/claude'), 3],
    [env(launched, undefined), 3],
    [env(project(t, undefined), '/anything'), 0],
    [env(project(t, '{'), '/anything'), 0],
    [env(project(t, JSON.stringify({ agents: {} })), '/anything'), 0],
  ]
  // When the check runs in each session.
  const statuses = cases.map(([sessionEnv]) => spawnSync(process.execPath, [agentCheck], { env: sessionEnv }).status)
  // Then only the configured directory, or no usable launch file, is the agent's.
  assert.deepEqual(statuses, cases.map(([, status]) => status))
})

test('MCP-only hook fails closed in the agent session when input is malformed or has no event object', (t) => {
  // Given unexpected hook payloads, including valid JSON with the wrong shape.
  const inputs = ['', '{', 'null', '[]', '"tool"', '{}', '{"tool_name":null}', '{"tool_name":12}']
  const agent = env(project(t, launchFile), '/logs/agent/sessions')
  // When the real hook receives each event in the agent's session.
  const statuses = inputs.map((input) => spawnSync(process.execPath, [hook], { input, encoding: 'utf8', env: agent }).status)
  // Then every event explicitly blocks; none crash with the nonblocking status 1.
  assert.deepEqual(statuses, inputs.map(() => 2))
})

test('MCP-only hook leaves the grading session alone', (t) => {
  // Given the session that grades the run: same project, another configuration
  // directory, and the eval's credential in its environment too.
  const grader = { ...env(project(t, launchFile), '/logs/verifier/claude'), DAYTONA_API_KEY: 'local-fixture' }
  // When it calls built-in tools, including the one that returns its result.
  const statuses = ['Read', 'Grep', 'Bash', 'StructuredOutput', '{'].map((name) => spawnSync(process.execPath, [hook], {
    input: name === '{' ? name : JSON.stringify({ tool_name: name }), encoding: 'utf8', env: grader,
  }).status)
  // Then the hook allows every call.
  assert.deepEqual(statuses, [0, 0, 0, 0, 0])
})
