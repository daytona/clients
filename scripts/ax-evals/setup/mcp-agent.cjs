// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Exits 0 in the evaluated agent's session, the one /app/.acpxrc.json gives
// its CLAUDE_CONFIG_DIR (README.md); without that file, in none.
const fs = require('node:fs')
const path = require('node:path')

function agentConfigDir(project) {
  let launch
  try {
    launch = JSON.parse(fs.readFileSync(path.join(project, '.acpxrc.json'), 'utf8'))
  } catch {
    return undefined
  }
  const args = launch?.agents?.[launch?.defaultAgent]?.args
  const setting = Array.isArray(args) ? args.find((arg) => typeof arg === 'string' && arg.startsWith('CLAUDE_CONFIG_DIR=')) : undefined
  return setting ? setting.slice('CLAUDE_CONFIG_DIR='.length) : undefined
}

function isAgentSession(env = process.env) {
  const expected = agentConfigDir(env.CLAUDE_PROJECT_DIR || env.DAYTONA_AX_PROJECT || '/app')
  return Boolean(expected && env.CLAUDE_CONFIG_DIR) && path.resolve(env.CLAUDE_CONFIG_DIR) === path.resolve(expected)
}

module.exports = { isAgentSession }
if (require.main === module) process.exit(isAgentSession() ? 0 : 3)
