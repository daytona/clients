// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Claude Code PreToolUse boundary: in the evaluated agent's session, reject
// every tool outside this eval's server; the session that grades the run keeps
// its own tools (mcp-agent.cjs tells them apart). WaitForMcpServers only waits
// for MCP servers to connect.
const { isAgentSession } = require('./mcp-agent.cjs')

if (!isAgentSession()) process.exit(0)

let input = ''
process.stdin.setEncoding('utf8')
process.stdin.on('data', (chunk) => {
  input += chunk
  if (input.length > 1024 * 1024) process.exit(2)
})
process.stdin.on('end', () => {
  let event
  try {
    event = JSON.parse(input)
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error
    process.stderr.write('Invalid evaluation hook input.\n')
    process.exitCode = 2
    return
  }
  const name = event !== null && typeof event === 'object' ? event.tool_name : undefined
  if (name === 'WaitForMcpServers') return
  if (typeof name === 'string' && /^mcp__daytona__[A-Za-z0-9_.-]+$/.test(name)) return
  process.stderr.write('This evaluation permits only tools from the Daytona MCP server.\n')
  process.exitCode = 2
})
