// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { execFileSync, spawnSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { test } = require('node:test')
const plan = require('./plan.js')
const config = require('./evals.json')
const setup = path.join(__dirname, 'setup')
const legacy = ['run-python', 'custom-image', 'file-roundtrip', 'git-commit', 'preview-url']
const sandboxTasks = ['repository-tests', 'edit-bug', 'long-build', 'background-server']

test('eval routing retains legacy tasks and isolates project and one-sandbox tasks', () => {
  // Given the real per-surface configuration.
  const expected = { python: legacy, typescript: legacy, cli: legacy, go: legacy, mcp: [
    'repository-tests', 'registry-python', 'web-link', 'csv-chart', 'edit-bug',
    'long-build', 'background-server', 'newest-image', 'cleanup', 'lifetime',
  ], 'mcp-sandbox': sandboxTasks }
  // When the planner enumerates runnable evals.
  const evals = plan.evalsOf(config)
  // Then only each surface's declared task list is runnable.
  for (const [surface, tasks] of Object.entries(expected)) {
    assert.deepEqual(evals.filter((entry) => entry.surface === surface).map((entry) => entry.task), tasks)
  }
  assert.equal(evals.length, 34)
})

test('task selection excludes unsupported surface-task combinations', () => {
  // Given a task supported by the project MCP alone.
  const selection = ['mcp-registry-python']
  // When selecting it by task name.
  const result = plan.selectByTokens(config, ['registry-python'])
  // Then neither legacy nor one-sandbox evals leak into the matrix.
  assert.deepEqual(result.names, selection)
  assert.deepEqual(plan.selectByTokens(config, ['mcp-sandbox-registry-python']), { unknown: 'mcp-sandbox-registry-python' })
})

test('MCP source changes select both MCP modes', () => {
  // Given changes to the shared MCP module, but no SDK or CLI code.
  const files = ['mcp/sandboxtools/exec.go']
  // When selecting evals from source paths.
  const result = plan.selectByPaths(config, files)
  // Then all fourteen MCP evals and no legacy evals run.
  assert.deepEqual(result, plan.evalsOf(config).filter((entry) => entry.surface.startsWith('mcp')).map((entry) => entry.name))
})

test('CLI implementation changes select MCP modes alongside the legacy CLI surface', () => {
  // Given a tool change in the CLI's MCP server package.
  const files = ['cli/internal/mcp/server.go']
  // When selecting evals from its path.
  const result = plan.selectByPaths(config, files)
  // Then both MCP modes run with the CLI's existing five tasks.
  assert.deepEqual(result, plan.evalsOf(config)
    .filter((entry) => ['cli', 'mcp', 'mcp-sandbox'].includes(entry.surface))
    .map((entry) => entry.name))
})

test('planner refuses explicitly requested unprovisioned prompts', async () => {
  // Given a permitted manual run with no Firegoat ID for its selected eval.
  const outputs = {}
  const github = { rest: {
    repos: { getCollaboratorPermissionLevel: async () => ({ data: { permission: 'write' } }) },
    pulls: { get: async () => ({ data: {
      state: 'open', base: { ref: 'main' }, head: { sha: 'a'.repeat(40), ref: 'feature', repo: { full_name: 'daytona/clients' } },
    } }) },
  } }
  const context = {
    eventName: 'workflow_dispatch', repo: { owner: 'daytona', repo: 'clients' },
    payload: { sender: { login: 'dev' }, inputs: { pr: '1', evals: 'mcp-cleanup' } },
  }
  const core = { setOutput: (key, value) => { outputs[key] = value }, setFailed: (value) => { outputs.failed = value } }
  // When planning the selected eval.
  await plan({ github, context, core, config: { ...config, promptIds: {} } })
  // Then no run starts with a missing prompt.
  assert.equal(outputs.matrix, '[]')
  assert.match(outputs.failed, /mcp-cleanup/)
})

test('sync resolves hyphenated surfaces and composes task-specific setup', () => {
  // Given one one-sandbox task with a timeout-specific setup.
  const name = 'mcp-sandbox-long-build'
  // When composing its stored Firegoat configuration.
  const prompt = JSON.parse(execFileSync('python3', [path.join(__dirname, 'sync.py'), '--dry-run', '--only', name], {
    env: { ...process.env, EVALS_API_KEY: '' }, encoding: 'utf8',
  }))
  // Then machine-consumed checks and the complete setup are present.
  assert.equal(prompt.eval, name)
  // The launcher deletes the sandbox, so the default check is left out (Firegoat
  // refuses a null for a check of ours).
  assert.equal('sandbox-deleted' in prompt.checks, false)
  for (const key of ['client-timeout', 'running-recovery', 'finished-recovery', 'exactly-once', 'surface']) {
    assert.equal(typeof prompt.checks[key], 'string')
  }
  execFileSync('bash', ['-n'], { input: prompt.setupCommand })
  assert.ok(prompt.setupCommand.includes('node /opt/daytona-mcp/mcp-config.cjs --timeout 10000'))
  assert.ok(prompt.setupCommand.includes('cat > /opt/daytona-mcp/mcp-only.cjs'))
  // The grading session, another user, can traverse the directory and read the helpers.
  assert.ok(prompt.setupCommand.includes('chmod 0755 /opt/daytona-mcp\n'))
  for (const file of config.surfaces['mcp-sandbox'].setupFiles) {
    assert.ok(prompt.setupCommand.includes(`chmod 0644 /opt/daytona-mcp/${file}\n`), file)
  }
  assert.ok(!prompt.setupCommand.includes('source /opt/clients/scripts/ax-evals/'))
})

test('Python sync enumeration agrees with the planner for every surface', () => {
  // Given the same configuration used by GitHub planning.
  const script = `
import importlib.util, json
spec = importlib.util.spec_from_file_location("ax_sync", ${JSON.stringify(path.join(__dirname, 'sync.py'))})
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
config = json.loads(module.CONFIG.read_text())
print(json.dumps(module.eval_names(config)))
`
  // When the sync entrypoint enumerates stored prompts.
  const names = JSON.parse(execFileSync('python3', ['-c', script], { encoding: 'utf8' }))
  // Then sync cannot create the old Cartesian product.
  assert.deepEqual(names, plan.evalsOf(config).map((entry) => entry.name))
})

test('MCP-only hook accepts Daytona tools and rejects all alternative execution surfaces', (t) => {
  // Given names from the allowed server, another server, and built-in tools.
  const cases = [
    ['mcp__daytona__sandbox_exec', 0], ['mcp__daytona__daytona_api_read', 0],
    ['mcp__daytona__Sandbox.Exec-v2', 0], ['mcp__daytona__', 2], ['WaitForMcpServers', 0],
    ['Bash', 2], ['Agent', 2], ['Read', 2], ['WebFetch', 2], ['StructuredOutput', 2],
    ['mcp__other__sandbox_exec', 2], ['mcp__daytona_evil__sandbox_exec', 2], ['UnknownFutureTool', 2],
  ]
  // When the actual PreToolUse program receives each call in the agent's
  // session, the first to call a tool.
  const state = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-only-'))
  t.after(() => fs.rmSync(state, { recursive: true, force: true }))
  const statuses = cases.map(([name]) => spawnSync(process.execPath, [path.join(setup, 'mcp-only.cjs')], {
    input: JSON.stringify({ session_id: 'agent', tool_name: name }), encoding: 'utf8', env: { ...process.env, DAYTONA_AX_STATE: state },
  }).status)
  // Then only the configured server can execute tools; waiting for it to
  // connect is allowed.
  assert.deepEqual(statuses, cases.map(([, status]) => status))
})

test('configuration sets up the project, hooks and grants in managed settings, and leaves the user configuration alone', (t) => {
  // Given existing project, managed and user configuration with unrelated
  // harness settings.
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-config-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  const home = path.join(root, 'home')
  const project = path.join(root, 'app')
  const managed = path.join(root, 'etc', 'managed-settings.json')
  for (const dir of [home, path.join(project, '.claude'), path.dirname(managed)]) fs.mkdirSync(dir, { recursive: true })
  const user = JSON.stringify({ onboarding: true, mcpServers: { other: {} } })
  fs.writeFileSync(path.join(home, '.claude.json'), user)
  fs.writeFileSync(path.join(project, '.mcp.json'), JSON.stringify({ mcpServers: { harness: { command: 'harness' } } }))
  const harnessHook = { matcher: 'Bash', hooks: [{ type: 'command', command: 'harness-hook' }] }
  fs.writeFileSync(path.join(project, '.claude', 'settings.json'), JSON.stringify({
    env: { EXISTING: 'preserved', MCP_TOOL_TIMEOUT: '1' }, hooks: { PreToolUse: [harnessHook] }, permissions: { deny: ['Bash'] },
  }))
  const imageHook = { matcher: 'Read', hooks: [{ type: 'command', command: 'image-hook' }] }
  fs.writeFileSync(managed, JSON.stringify({
    enabledMcpjsonServers: ['harness'], disabledMcpjsonServers: ['daytona', 'other'], permissions: { allow: ['Read(/logs/**)'] },
    hooks: { PreToolUse: [imageHook] },
  }), { mode: 0o640 })
  // When installing the MCP-only configuration for the long-build task, twice.
  const env = { ...process.env, HOME: home, DAYTONA_AX_PROJECT: project, DAYTONA_AX_MANAGED_SETTINGS: managed }
  for (let i = 0; i < 2; i++) {
    execFileSync(process.execPath, [path.join(setup, 'mcp-config.cjs'), '--timeout', '10000'], { env })
  }
  // Then the project registers the server and sets the environment, adding no
  // deny rule, which would also bind the session that grades the run; managed
  // settings approve the server, permit its tools and hold the hook, beside
  // what they held; the user configuration is untouched.
  const servers = JSON.parse(fs.readFileSync(path.join(project, '.mcp.json'), 'utf8'))
  const settings = JSON.parse(fs.readFileSync(path.join(project, '.claude', 'settings.json'), 'utf8'))
  const grants = JSON.parse(fs.readFileSync(managed, 'utf8'))
  assert.deepEqual(servers.mcpServers, {
    harness: { command: 'harness' },
    daytona: { type: 'stdio', command: '/opt/daytona-mcp/launch.sh', args: [], timeout: 10000 },
  })
  assert.deepEqual(settings.permissions, { deny: ['Bash'] })
  assert.deepEqual(settings.hooks.PreToolUse, [harnessHook])
  assert.equal(settings.disableClaudeAiConnectors, undefined)
  assert.deepEqual(settings.env, { EXISTING: 'preserved', ENABLE_TOOL_SEARCH: 'false', MCP_TIMEOUT: '420000', MCP_TOOL_TIMEOUT: '10000' })
  assert.deepEqual(grants, {
    enabledMcpjsonServers: ['harness', 'daytona'], disabledMcpjsonServers: ['other'],
    permissions: { allow: ['Read(/logs/**)', 'mcp__daytona__*'] },
    hooks: { PreToolUse: [imageHook, { matcher: '.*', hooks: [{ type: 'command', command: 'node /opt/daytona-mcp/mcp-only.cjs' }] }] },
  })
  assert.equal(fs.readFileSync(path.join(home, '.claude.json'), 'utf8'), user)
  // Existing files keep their modes; nothing widens access to them.
  assert.equal(fs.statSync(managed).mode & 0o777, 0o640)
  for (const file of [path.join(project, '.mcp.json'), path.join(project, '.claude', 'settings.json')]) {
    assert.equal(fs.statSync(file).mode & 0o777, 0o644)
  }
  // And a later run without a timeout removes the tool timeout it set.
  execFileSync(process.execPath, [path.join(setup, 'mcp-config.cjs')], { env })
  const rerun = JSON.parse(fs.readFileSync(path.join(project, '.claude', 'settings.json'), 'utf8'))
  assert.equal(rerun.env.MCP_TOOL_TIMEOUT, undefined)
  assert.equal(JSON.parse(fs.readFileSync(path.join(project, '.mcp.json'), 'utf8')).mcpServers.daytona.timeout, undefined)
})

test('configuration accepts an empty managed settings file', (t) => {
  // Given the empty file the setup creates before running the helper.
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-config-empty-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  const managed = path.join(root, 'managed-settings.json')
  fs.writeFileSync(managed, '')
  // When.
  execFileSync(process.execPath, [path.join(setup, 'mcp-config.cjs')], {
    env: { ...process.env, HOME: root, DAYTONA_AX_PROJECT: path.join(root, 'app'), DAYTONA_AX_MANAGED_SETTINGS: managed },
  })
  // Then.
  assert.deepEqual(JSON.parse(fs.readFileSync(managed, 'utf8')), {
    enabledMcpjsonServers: ['daytona'], permissions: { allow: ['mcp__daytona__*'] },
    hooks: { PreToolUse: [{ matcher: '.*', hooks: [{ type: 'command', command: 'node /opt/daytona-mcp/mcp-only.cjs' }] }] },
  })
  const settings = JSON.parse(fs.readFileSync(path.join(root, 'app', '.claude', 'settings.json'), 'utf8'))
  assert.equal(settings.env.MCP_TOOL_TIMEOUT, undefined)
})

test('the installed helpers run under a parent package.json of type module', (t) => {
  // Given the helpers installed as the stored setup writes them, below a
  // directory whose package.json declares ES modules, as on the eval image.
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-esm-'))
  t.after(() => fs.rmSync(root, { recursive: true, force: true }))
  fs.writeFileSync(path.join(root, 'package.json'), JSON.stringify({ type: 'module' }))
  const installed = path.join(root, 'daytona-mcp')
  fs.mkdirSync(installed)
  for (const file of config.surfaces.mcp.setupFiles.filter((name) => name.endsWith('js'))) {
    fs.copyFileSync(path.join(setup, file), path.join(installed, file))
  }
  const home = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-esm-home-'))
  t.after(() => fs.rmSync(home, { recursive: true, force: true }))
  // When the configuration helper and the hook run there.
  const configured = spawnSync(process.execPath, [path.join(installed, 'mcp-config.cjs')], {
    env: { ...process.env, HOME: home, DAYTONA_AX_PROJECT: path.join(home, 'app'), DAYTONA_AX_MANAGED_SETTINGS: path.join(home, 'managed-settings.json') },
    encoding: 'utf8',
  })
  const allowed = spawnSync(process.execPath, [path.join(installed, 'mcp-only.cjs')], {
    input: JSON.stringify({ session_id: 'agent', tool_name: 'mcp__daytona__sandbox_list' }), encoding: 'utf8', env: { ...process.env, DAYTONA_AX_STATE: installed },
  })
  // Then both run as CommonJS: the helper configures Claude Code, and the hook
  // allows a Daytona tool.
  assert.equal(configured.status, 0, configured.stderr)
  assert.ok(fs.existsSync(path.join(home, 'managed-settings.json')))
  assert.ok(fs.existsSync(path.join(home, 'app', '.claude', 'settings.json')))
  assert.equal(allowed.status, 0, allowed.stderr)
})

for (const [mode, serverStatus] of [['project', 0], ['sandbox', 0], ['csv', 0], ['sandbox', 7]]) {
  test(`launcher preserves stdio and cleans ${mode} mode resources after server exit ${serverStatus}`, (t) => {
    // Given a wire-level CLI stand-in in an isolated launcher directory.
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-launch-'))
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
    const binary = path.join(dir, 'daytona')
    fs.writeFileSync(path.join(dir, 'mode'), mode)
    fs.copyFileSync(path.join(setup, 'mcp-agent.cjs'), path.join(dir, 'mcp-agent.cjs'))
    fs.writeFileSync(path.join(dir, '.acpxrc.json'), JSON.stringify({
      agents: { target: { args: ['CLAUDE_CONFIG_DIR=/logs/agent/sessions'] } }, defaultAgent: 'target',
    }))
    fs.writeFileSync(binary, `#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "$AX_CALLS"
case "$1 \${2:-}" in
  "sandbox create") touch "$AX_OWNED"; printf '{"id":"sb_eval"}\\n' ;;
  "sandbox wait") touch "$AX_OWNED.ready" ;;
  "sandbox cp") cat > "$AX_UPLOAD"; echo "upload complete" ;;
  "sandbox exec") test -f "$AX_OWNED.ready"; echo "directory created" ;;
  "sandbox delete")
    [[ " $* " == *" --yes "* ]] || exit 2
    rm "$AX_OWNED"
    echo "deleted" ;;
  mcp*) cat; exit "\${AX_SERVER_STATUS:-0}" ;;
  *) exit 99 ;;
esac
`, { mode: 0o755 })
    const protocol = '{"jsonrpc":"2.0","id":1,"method":"initialize"}\n'
    // When connecting the MCP client and then disconnecting.
    const result = spawnSync('bash', [path.join(setup, 'mcp-launch.sh')], {
      env: { ...process.env, DAYTONA_AX_BINARY: binary, DAYTONA_AX_STATE: dir, CLAUDE_PROJECT_DIR: dir,
        CLAUDE_CONFIG_DIR: '/logs/agent/sessions', AX_CALLS: path.join(dir, 'calls'), AX_UPLOAD: path.join(dir, 'upload'),
        AX_OWNED: path.join(dir, 'owned'), AX_SERVER_STATUS: String(serverStatus) },
      input: protocol, encoding: 'utf8',
    })
    // Then stdout carries only the protocol and every launcher-owned sandbox is cleaned.
    assert.equal(result.status, serverStatus, result.stderr)
    assert.equal(result.stdout, protocol)
    const calls = fs.readFileSync(path.join(dir, 'calls'), 'utf8').trim().split('\n')
    if (mode === 'project') {
      assert.deepEqual(calls, ['mcp'])
    } else {
      assert.match(calls[0], /^sandbox create --no-wait --output json /)
      assert.equal(fs.existsSync(path.join(dir, 'owned')), false)
      assert.ok(calls[0].includes('--lifecycle-timeout 30m --on-lifecycle-timeout delete'))
      assert.ok(calls[0].includes(mode === 'csv' ? '--label ax_eval_input=true' : '--label ax_eval_fixture=sandbox'))
      assert.ok(calls.includes(mode === 'sandbox' ? 'mcp --sandbox sb_eval' : 'mcp'))
      assert.equal(calls.at(-1), 'sandbox delete sb_eval --no-wait --yes')
      if (mode === 'csv') {
        assert.ok(calls.includes('sandbox cp - sb_eval:/tmp/ax-eval/sales.csv'))
        assert.equal(fs.readFileSync(path.join(dir, 'upload'), 'utf8').trim().split('\n').length, 5)
      }
    }
  })
}

for (const mode of ['project', 'sandbox', 'csv']) {
  test(`launcher serves no other session than the agent's in ${mode} mode`, (t) => {
    // Given the session that grades the run: the harness launch file gives the
    // agent another configuration directory.
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-mcp-launch-grader-'))
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
    fs.writeFileSync(path.join(dir, 'mode'), mode)
    fs.copyFileSync(path.join(setup, 'mcp-agent.cjs'), path.join(dir, 'mcp-agent.cjs'))
    fs.writeFileSync(path.join(dir, '.acpxrc.json'), JSON.stringify({
      agents: { target: { args: ['CLAUDE_CONFIG_DIR=/logs/agent/sessions'] } }, defaultAgent: 'target',
    }))
    const binary = path.join(dir, 'daytona')
    fs.writeFileSync(binary, '#!/usr/bin/env bash\nprintf "%s\\n" "$*" >> "$AX_CALLS"\n', { mode: 0o755 })
    // When it connects.
    const result = spawnSync('bash', [path.join(setup, 'mcp-launch.sh')], {
      env: { ...process.env, DAYTONA_AX_BINARY: binary, DAYTONA_AX_STATE: dir, CLAUDE_PROJECT_DIR: dir,
        CLAUDE_CONFIG_DIR: '/logs/verifier/claude', AX_CALLS: path.join(dir, 'calls') },
      input: '{"jsonrpc":"2.0","id":1,"method":"initialize"}\n', encoding: 'utf8',
    })
    // Then the launcher refuses before creating a fixture or starting a server.
    assert.equal(result.status, 1)
    assert.equal(result.stdout, '')
    assert.match(result.stderr, /serves only the evaluated agent's session/)
    assert.equal(fs.existsSync(path.join(dir, 'calls')), false)
  })
}
