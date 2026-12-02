// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Install the eval's Claude Code configuration in the project the agent's
// session starts in (/app). The harness points that session's user
// configuration elsewhere (CLAUDE_CONFIG_DIR) and rewrites it, and the session
// that grades the run also starts in the project and reads every file there,
// managed settings included, so nothing here may take its tools away. The
// project's .mcp.json registers the server, and its .claude/settings.json adds
// the hook (mcp-only.cjs), which restricts only the coding agent's session, and
// the environment; a `claude -p` or SDK session applies both without workspace
// trust. Managed settings hold the grants an untrusted project file cannot
// give: the server's approval and its tools' permission, which do nothing in a
// session without the server.
const fs = require('node:fs')
const path = require('node:path')

const project = process.env.DAYTONA_AX_PROJECT || '/app'
const managedPath = process.env.DAYTONA_AX_MANAGED_SETTINGS || '/etc/claude-code/managed-settings.json'

/** @param {string} file */
const read = (file) => {
  const text = fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : ''
  return text.trim() === '' ? {} : JSON.parse(text)
}
/** @param {string} file @param {unknown} value */
const write = (file, value) => {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  fs.writeFileSync(file, JSON.stringify(value, null, 2) + '\n', { mode: 0o644 })
  fs.chmodSync(file, 0o644)
}
/** @param {string[] | undefined} list @param {string[]} values */
const union = (list, values) => [...new Set([...(list || []), ...values])]

let timeout
if (process.argv[2] === '--timeout') {
  timeout = Number(process.argv[3])
  if (!Number.isSafeInteger(timeout) || timeout <= 0) throw new RangeError('MCP timeout must be a positive integer')
}

// The server.
const serversPath = path.join(project, '.mcp.json')
const servers = read(serversPath)
servers.mcpServers = {
  ...servers.mcpServers,
  daytona: { type: 'stdio', command: '/opt/daytona-mcp/launch.sh', args: [], ...(timeout && { timeout }) },
}
write(serversPath, servers)

// The grants, merged into what the image's managed settings already hold.
const managed = read(managedPath)
managed.enabledMcpjsonServers = union(managed.enabledMcpjsonServers, ['daytona'])
if (managed.disabledMcpjsonServers) {
  managed.disabledMcpjsonServers = managed.disabledMcpjsonServers.filter((/** @type {string} */ name) => name !== 'daytona')
}
managed.permissions = { ...managed.permissions, allow: union(managed.permissions?.allow, ['mcp__daytona__*']) }
write(managedPath, managed)

// The hook and the environment.
const settingsPath = path.join(project, '.claude', 'settings.json')
const settings = read(settingsPath)
const hook = { matcher: '.*', hooks: [{ type: 'command', command: 'node /opt/daytona-mcp/mcp-only.cjs' }] }
const preToolUse = (settings.hooks?.PreToolUse || []).filter((entry) => JSON.stringify(entry) !== JSON.stringify(hook))
settings.hooks = { ...settings.hooks, PreToolUse: [...preToolUse, hook] }
settings.disableClaudeAiConnectors = true
settings.env = { ...settings.env, ENABLE_TOOL_SEARCH: 'false', MCP_TIMEOUT: '120000', ...(timeout && { MCP_TOOL_TIMEOUT: String(timeout) }) }
write(settingsPath, settings)
