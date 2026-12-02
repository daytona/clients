// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Install user-scoped configuration, independent of the harness's working directory.
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const home = os.homedir()
const configPath = path.join(home, '.claude.json')
const settingsPath = path.join(home, '.claude', 'settings.json')
/** @param {string} file */
const read = (file) => fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : {}
const config = read(configPath)
config.mcpServers = { daytona: { type: 'stdio', command: '/opt/daytona-mcp/launch.sh', args: [] } }

const settings = read(settingsPath)
const builtins = [
  'Bash', 'Read', 'Write', 'Edit', 'MultiEdit', 'Glob', 'Grep', 'LS',
  'WebFetch', 'WebSearch', 'NotebookEdit', 'NotebookRead', 'Task', 'Agent',
  'TaskOutput', 'TaskStop', 'Skill', 'ToolSearch', 'EnterPlanMode', 'ExitPlanMode',
]
settings.permissions = {
  ...settings.permissions,
  allow: ['mcp__daytona__*'],
  deny: [...new Set([...(settings.permissions?.deny || []), ...builtins])],
}
// Bare-name deny rules remove built-ins from the model's tool list. The hook
// closes the allowlist for new built-ins or MCP servers added by the harness.
settings.hooks = {
  ...settings.hooks,
  PreToolUse: [{
    matcher: '.*',
    hooks: [{ type: 'command', command: 'node /opt/daytona-mcp/mcp-only.cjs' }],
  }],
}
settings.disableClaudeAiConnectors = true
settings.env = { ...settings.env, ENABLE_TOOL_SEARCH: 'false', MCP_TIMEOUT: '120000' }
if (process.argv[2] === '--timeout') {
  const timeout = Number(process.argv[3])
  if (!Number.isSafeInteger(timeout) || timeout <= 0) throw new RangeError('MCP timeout must be a positive integer')
  settings.env = { ...settings.env, MCP_TOOL_TIMEOUT: String(timeout) }
  config.mcpServers.daytona.timeout = timeout
}
fs.writeFileSync(configPath, JSON.stringify(config, null, 2) + '\n', { mode: 0o600 })
fs.chmodSync(configPath, 0o600)
fs.mkdirSync(path.dirname(settingsPath), { recursive: true })
fs.writeFileSync(settingsPath, JSON.stringify(settings, null, 2) + '\n', { mode: 0o600 })
fs.chmodSync(settingsPath, 0o600)
