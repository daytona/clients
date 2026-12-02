// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Install the eval's Claude Code configuration where the harness reads it. The
// harness may point Claude Code's user configuration elsewhere
// (CLAUDE_CONFIG_DIR), so the server is also registered in the project's
// .mcp.json, and its approval, the tool restrictions and the environment go to
// managed settings: Claude Code reads both wherever its user configuration is.
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const project = process.env.DAYTONA_AX_PROJECT || '/app'
const managedPath = process.env.DAYTONA_AX_MANAGED_SETTINGS || '/etc/claude-code/managed-settings.json'
const userConfigPath = path.join(os.homedir(), '.claude.json')

/** @param {string} file */
const read = (file) => {
  const text = fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : ''
  return text.trim() === '' ? {} : JSON.parse(text)
}
/** @param {string} file @param {unknown} value @param {number} mode */
const write = (file, value, mode) => {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  fs.writeFileSync(file, JSON.stringify(value, null, 2) + '\n', { mode })
  fs.chmodSync(file, mode)
}

let timeout
if (process.argv[2] === '--timeout') {
  timeout = Number(process.argv[3])
  if (!Number.isSafeInteger(timeout) || timeout <= 0) throw new RangeError('MCP timeout must be a positive integer')
}
const server = { type: 'stdio', command: '/opt/daytona-mcp/launch.sh', args: [], ...(timeout && { timeout }) }

// The server, in the project and for a harness that reads the user's file.
const projectConfigPath = path.join(project, '.mcp.json')
const projectConfig = read(projectConfigPath)
projectConfig.mcpServers = { ...projectConfig.mcpServers, daytona: server }
write(projectConfigPath, projectConfig, 0o644)
const userConfig = read(userConfigPath)
userConfig.mcpServers = { ...userConfig.mcpServers, daytona: server }
write(userConfigPath, userConfig, 0o600)

// Its approval, the tool restrictions and the environment, merged into what
// the image's managed settings already hold.
const settings = read(managedPath)
const builtins = [
  'Bash', 'Read', 'Write', 'Edit', 'MultiEdit', 'Glob', 'Grep', 'LS',
  'WebFetch', 'WebSearch', 'NotebookEdit', 'NotebookRead', 'Task', 'Agent',
  'TaskOutput', 'TaskStop', 'Skill', 'ToolSearch', 'EnterPlanMode', 'ExitPlanMode',
]
settings.enabledMcpjsonServers = [...new Set([...(settings.enabledMcpjsonServers || []), 'daytona'])]
settings.permissions = {
  ...settings.permissions,
  allow: ['mcp__daytona__*'],
  deny: [...new Set([...(settings.permissions?.deny || []), ...builtins])],
}
// Bare-name deny rules remove built-ins from the model's tool list. The hook
// closes the allowlist for new built-ins or MCP servers added by the harness.
const hook = { matcher: '.*', hooks: [{ type: 'command', command: 'node /opt/daytona-mcp/mcp-only.cjs' }] }
const preToolUse = (settings.hooks?.PreToolUse || []).filter((entry) => JSON.stringify(entry) !== JSON.stringify(hook))
settings.hooks = { ...settings.hooks, PreToolUse: [...preToolUse, hook] }
settings.disableClaudeAiConnectors = true
settings.env = { ...settings.env, ENABLE_TOOL_SEARCH: 'false', MCP_TIMEOUT: '120000', ...(timeout && { MCP_TOOL_TIMEOUT: String(timeout) }) }
write(managedPath, settings, 0o644)
