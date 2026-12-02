// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Tells the evaluated agent's Claude Code session from the session Firegoat
// grades the run with, which starts in the same project and reads the same
// .mcp.json and settings. The harness launches the agent through the project's
// .acpxrc.json, which gives it its own CLAUDE_CONFIG_DIR; another session has
// another one. When the launch file names none, every session counts as the
// agent's, so the restrictions fail closed. Exits 0 for the agent's session.
const fs = require('node:fs')
const path = require('node:path')

/** @param {string} project */
function agentConfigDir(project) {
  let launch
  try {
    launch = JSON.parse(fs.readFileSync(path.join(project, '.acpxrc.json'), 'utf8'))
  } catch {
    // An absent, unreadable or invalid launch file names no directory.
    return undefined
  }
  const args = launch?.agents?.[launch?.defaultAgent]?.args
  const setting = Array.isArray(args) ? args.find((arg) => typeof arg === 'string' && arg.startsWith('CLAUDE_CONFIG_DIR=')) : undefined
  return setting ? setting.slice('CLAUDE_CONFIG_DIR='.length) : undefined
}

function isAgentSession(env = process.env) {
  const expected = agentConfigDir(env.CLAUDE_PROJECT_DIR || env.DAYTONA_AX_PROJECT || '/app')
  if (!expected) return true
  return Boolean(env.CLAUDE_CONFIG_DIR) && path.resolve(env.CLAUDE_CONFIG_DIR) === path.resolve(expected)
}

module.exports = { isAgentSession }
if (require.main === module) process.exit(isAgentSession() ? 0 : 3)
