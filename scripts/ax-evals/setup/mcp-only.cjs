// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// PreToolUse hook: in the evaluated agent's session, the first here to call a
// tool, reject every tool outside this eval's server (README.md).
const fs = require('node:fs')
const path = require('node:path')

const record = path.join(process.env.DAYTONA_AX_STATE || __dirname, 'agent-session')

const recorded = () => {
  try {
    return fs.readFileSync(record, 'utf8')
  } catch (error) {
    if (error.code === 'ENOENT') return undefined
    throw error
  }
}

// Whether session is the agent's, recording it when no session is.
function agentSession(session) {
  // A later session (the grader's, as another user) only reads.
  let agent = recorded()
  if (agent === undefined) {
    const claim = `${record}.${process.pid}`
    fs.writeFileSync(claim, session)
    try {
      // Readable by the grader's user whatever the umask.
      fs.chmodSync(claim, 0o644)
      fs.linkSync(claim, record)
    } catch (error) {
      if (error.code !== 'EEXIST') throw error
    } finally {
      fs.rmSync(claim, { force: true })
    }
    agent = fs.readFileSync(record, 'utf8')
  }
  return agent === session
}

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
  const object = event !== null && typeof event === 'object'
  const session = object ? event.session_id : undefined
  const name = object ? event.tool_name : undefined
  if (typeof session !== 'string' || session === '') {
    process.stderr.write('Invalid evaluation hook input.\n')
    process.exitCode = 2
    return
  }
  // Waiting for the server is no tool use: it records no session.
  if (name === 'WaitForMcpServers') return
  let agent
  try {
    agent = agentSession(session)
  } catch (error) {
    process.stderr.write(`Could not record the evaluated session: ${error}\n`)
    process.exitCode = 2
    return
  }
  if (!agent) return
  if (typeof name === 'string' && /^mcp__daytona__[A-Za-z0-9_.-]+$/.test(name)) return
  process.stderr.write('This evaluation permits only tools from the Daytona MCP server.\n')
  process.exitCode = 2
})
