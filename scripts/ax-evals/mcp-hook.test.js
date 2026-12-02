// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { spawn, spawnSync } = require('node:child_process')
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

test('the launcher agent check names the session the harness launch file configures, and fails closed without one', (t) => {
  // Given projects with and without a usable launch file.
  const launched = project(t, launchFile)
  const cases = [
    [env(launched, '/logs/agent/sessions'), 0],
    [env(launched, '/logs/agent/sessions/'), 0],
    [env(launched, '/logs/verifier/claude'), 3],
    [env(launched, undefined), 3],
    [env(project(t, undefined), '/anything'), 3],
    [env(project(t, '{'), '/anything'), 3],
    [env(project(t, JSON.stringify({ agents: {} })), '/anything'), 3],
  ]
  // When the check runs in each session.
  const statuses = cases.map(([sessionEnv]) => spawnSync(process.execPath, [agentCheck], { env: sessionEnv }).status)
  // Then only the directory the launch file configures is the agent's; without
  // a usable launch file no session is.
  assert.deepEqual(statuses, cases.map(([, status]) => status))
})

function stateDir(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-hook-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  return dir
}
function call(state, session, name) {
  const event = session === undefined ? { tool_name: name } : { session_id: session, tool_name: name }
  return spawnSync(process.execPath, [hook], {
    input: JSON.stringify(event), encoding: 'utf8', env: { ...process.env, DAYTONA_AX_STATE: state },
  }).status
}

test('MCP-only hook fails closed when input is malformed or names no session', (t) => {
  // Given unexpected hook payloads, including valid JSON with the wrong shape.
  const inputs = ['', '{', 'null', '[]', '"tool"', '{}', '{"tool_name":"Bash"}', '{"session_id":"","tool_name":"Bash"}',
    '{"session_id":12,"tool_name":"Bash"}', '{"session_id":"agent","tool_name":null}', '{"session_id":"agent","tool_name":12}']
  const state = stateDir(t)
  // When the real hook receives each event.
  const statuses = inputs.map((input) => spawnSync(process.execPath, [hook], {
    input, encoding: 'utf8', env: { ...process.env, DAYTONA_AX_STATE: state },
  }).status)
  // Then every event explicitly blocks; none crash with the nonblocking status 1.
  assert.deepEqual(statuses, inputs.map(() => 2))
})

test('MCP-only hook restricts the first session to call a tool and leaves later sessions alone', (t) => {
  // Given the agent's session, which calls tools first, and the session that
  // grades the run afterwards.
  const state = stateDir(t)
  // When both call tools.
  const statuses = [
    call(state, 'agent', 'Bash'), call(state, 'agent', 'mcp__daytona__sandbox_exec'), call(state, 'agent', 'WaitForMcpServers'),
    call(state, 'grader', 'Read'), call(state, 'grader', 'Bash'), call(state, 'grader', 'StructuredOutput'),
    call(state, 'agent', 'StructuredOutput'), call(state, 'agent', 'Agent'),
  ]
  // Then only the agent's session is held to the Daytona tools.
  assert.deepEqual(statuses, [2, 0, 0, 0, 0, 0, 2, 2])
})

test('MCP-only hook lets a later session that cannot write the record keep its tools', (t) => {
  // Given the agent's recorded session, and a state directory the grading
  // session, which runs as another user, cannot write to.
  const state = stateDir(t)
  assert.equal(call(state, 'agent', 'Bash'), 2)
  fs.chmodSync(state, 0o555)
  let statuses
  try {
    // When the grading session, and the agent again, call tools.
    statuses = [call(state, 'grader', 'Read'), call(state, 'grader', 'StructuredOutput'), call(state, 'agent', 'Bash')]
  } finally {
    fs.chmodSync(state, 0o755)
  }
  // Then the grader only reads the record and keeps its tools; the agent stays restricted.
  assert.deepEqual(statuses, [0, 0, 2])
})

test('MCP-only hook makes its record readable by other users whatever the umask', (t) => {
  // Given a hook started with umask 077, which would create its files 0600.
  const state = stateDir(t)
  // The hook inherits this process's umask.
  const previous = process.umask(0o077)
  let result
  try {
    result = spawnSync(process.execPath, [hook], {
      input: JSON.stringify({ session_id: 'agent', tool_name: 'Bash' }), encoding: 'utf8', env: { ...process.env, DAYTONA_AX_STATE: state },
    })
  } finally {
    process.umask(previous)
  }
  // When the agent's first call records its session.
  assert.equal(result.status, 2, result.stderr)
  // Then the record is readable by the grading session's user.
  assert.equal(fs.statSync(path.join(state, 'agent-session')).mode & 0o777, 0o644)
})

test('MCP-only hook lets WaitForMcpServers through without recording its session', (t) => {
  // Given a session that only waits for the server before any tool call.
  const state = stateDir(t)
  // When it waits, and then the agent and that session call tools.
  const waited = call(state, 'grader', 'WaitForMcpServers')
  const recordedAfterWait = fs.existsSync(path.join(state, 'agent-session'))
  const statuses = [call(state, 'agent', 'Bash'), call(state, 'grader', 'Read')]
  // Then the wait passes and records nothing, so the agent's first tool call
  // makes it the restricted session.
  assert.equal(waited, 0)
  assert.equal(recordedAfterWait, false)
  assert.deepEqual(statuses, [2, 0])
})

test('MCP-only hook records one session when several call tools at once', async (t) => {
  // Given ten sessions whose first tool calls race.
  const state = stateDir(t)
  const run = (session) => new Promise((resolve) => {
    const child = spawn(process.execPath, [hook], { env: { ...process.env, DAYTONA_AX_STATE: state } })
    child.on('close', resolve)
    child.stdin.end(JSON.stringify({ session_id: session, tool_name: 'Bash' }))
  })
  // When they all call Bash.
  const statuses = await Promise.all(Array.from({ length: 10 }, (_, i) => run(`session-${i}`)))
  // Then exactly one session is the agent's, and no claim file is left behind.
  assert.equal(statuses.filter((status) => status === 2).length, 1)
  assert.equal(statuses.filter((status) => status === 0).length, 9)
  assert.deepEqual(fs.readdirSync(state), ['agent-session'])
})

test('MCP-only hook fails closed when it cannot record the session', (t) => {
  // Given a state directory that does not exist.
  const state = path.join(stateDir(t), 'missing')
  // When a session calls a tool, even one the eval allows.
  const statuses = [call(state, 'agent', 'Bash'), call(state, 'agent', 'mcp__daytona__sandbox_exec')]
  // Then the hook blocks rather than letting the call through unrestricted.
  assert.deepEqual(statuses, [2, 2])
})
