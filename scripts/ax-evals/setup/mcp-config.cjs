// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Install the eval's Claude Code configuration (README.md, MCP setup).
const fs = require('node:fs')
const path = require('node:path')

const project = process.env.DAYTONA_AX_PROJECT || '/app'
const managedPath = process.env.DAYTONA_AX_MANAGED_SETTINGS || '/etc/claude-code/managed-settings.json'

const read = (file) => {
  const text = fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : ''
  return text.trim() === '' ? {} : JSON.parse(text)
}
// An existing file keeps its mode: every session reads managed settings.
const write = (file, value) => {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  const mode = fs.existsSync(file) ? fs.statSync(file).mode & 0o777 : 0o644
  fs.writeFileSync(file, JSON.stringify(value, null, 2) + '\n', { mode })
  fs.chmodSync(file, mode)
}
const union = (list, values) => [...new Set([...(list || []), ...values])]

let timeout
if (process.argv[2] === '--timeout') {
  timeout = Number(process.argv[3])
  if (!Number.isSafeInteger(timeout) || timeout <= 0) throw new RangeError('MCP timeout must be a positive integer')
}

const serversPath = path.join(project, '.mcp.json')
const servers = read(serversPath)
servers.mcpServers = {
  ...servers.mcpServers,
  daytona: { type: 'stdio', command: '/opt/daytona-mcp/launch.sh', args: [], ...(timeout && { timeout }) },
}
write(serversPath, servers)

// Merged into what the image's managed settings hold.
const managed = read(managedPath)
managed.enabledMcpjsonServers = union(managed.enabledMcpjsonServers, ['daytona'])
if (managed.disabledMcpjsonServers) {
  managed.disabledMcpjsonServers = managed.disabledMcpjsonServers.filter((name) => name !== 'daytona')
}
managed.permissions = { ...managed.permissions, allow: union(managed.permissions?.allow, ['mcp__daytona__*']) }
const hook = { matcher: '.*', hooks: [{ type: 'command', command: 'node /opt/daytona-mcp/mcp-only.cjs' }] }
const preToolUse = (managed.hooks?.PreToolUse || []).filter((entry) => JSON.stringify(entry) !== JSON.stringify(hook))
managed.hooks = { ...managed.hooks, PreToolUse: [...preToolUse, hook] }
write(managedPath, managed)

const settingsPath = path.join(project, '.claude', 'settings.json')
const settings = read(settingsPath)
// MCP_TIMEOUT covers the launcher's fixture setup (up to five minutes).
settings.env = { ...settings.env, ENABLE_TOOL_SEARCH: 'false', MCP_TIMEOUT: '420000' }
if (timeout) settings.env.MCP_TOOL_TIMEOUT = String(timeout)
else delete settings.env.MCP_TOOL_TIMEOUT
write(settingsPath, settings)
