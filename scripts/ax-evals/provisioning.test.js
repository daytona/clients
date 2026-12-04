// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { execFileSync } = require('node:child_process')
const path = require('node:path')
const { test } = require('node:test')
const plan = require('./plan.js')
const config = require('./evals.json')

for (const selection of [null, '', 'all', 'mcp', 'mcp-cleanup']) {
  test(`planner isolates unprovisioned evals for selection ${JSON.stringify(selection)}`, async () => {
    // Given: the other surfaces have IDs and the MCP surfaces, in this copy of
    // the configuration, have none.
    const unprovisioned = {
      ...config,
      promptIds: Object.fromEntries(Object.entries(config.promptIds).filter(([name]) => !name.startsWith('mcp'))),
    }
    const outputs = {}
    const core = {
      setOutput: (key, value) => { outputs[key] = value },
      setFailed: (value) => { outputs.failed = value },
      notice: (value) => { outputs.notice = value },
      warning() {},
    }
    const github = {
      paginate: async (fn, args) => (await fn(args)).data,
      rest: {
        repos: { getCollaboratorPermissionLevel: async () => ({ data: { permission: 'write' } }) },
        pulls: {
          get: async () => ({ data: { state: 'open', base: { ref: 'main' },
            head: { sha: 'a'.repeat(40), ref: 'feature', repo: { full_name: 'daytona/clients' } } } }),
          listFiles: async () => ({ data: [{ filename: 'contract/api-openapi.json' }] }),
        },
        issues: { listComments: async () => ({ data: [] }), createComment: async () => {} },
      },
    }
    const context = {
      eventName: selection === null ? 'pull_request' : 'workflow_dispatch',
      repo: { owner: 'daytona', repo: 'clients' }, serverUrl: 'https://github.com', runId: 1,
      payload: { sender: { login: 'dev' }, pull_request: { number: 1 }, inputs: { pr: '1', evals: selection } },
    }
    // When.
    await plan({ github, context, core, config: unprovisioned })
    // Then: broad runs keep existing tasks, explicit MCP selections fail.
    if (selection === 'mcp' || selection === 'mcp-cleanup') {
      assert.equal(outputs.matrix, '[]')
      assert.ok(outputs.failed)
    } else {
      assert.equal(outputs.failed, undefined)
      assert.ok(outputs.notice)
      assert.equal(JSON.parse(outputs.matrix).length, 20)
      assert.ok(JSON.parse(outputs.matrix).every((entry) => entry.promptId))
    }
  })
}

for (const only of [false, true]) {
  test(`sync handles missing prompt credentials for explicit selection ${only}`, () => {
    // Given: no network or production credential is needed by this local driver.
    const script = `
import contextlib, importlib.util, io, json, os, sys, tempfile
from pathlib import Path
spec = importlib.util.spec_from_file_location("ax_sync", ${JSON.stringify(path.join(__dirname, 'sync.py'))})
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
config = json.loads(module.CONFIG.read_text())
config["promptIds"] = {"python-run-python": "stored-prompt"}
calls = []
def call_tool(key, tool, arguments):
    calls.append(tool)
    return {}
module.call_tool = call_tool
os.environ["EVALS_API_KEY"] = "local-fixture"
os.environ.pop("DAYTONA_API_KEY", None)
sys.argv = ["sync.py"] + ${only ? '["--only", "mcp"]' : '[]'}
with tempfile.TemporaryDirectory(prefix="ax-sync-test-") as directory:
    module.CONFIG = Path(directory) / "evals.json"
    module.CONFIG.write_text(json.dumps(config))
    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
        code = module.main()
print(json.dumps({"code": code, "calls": calls}))
`
    // When the actual sync entrypoint updates the fixture configuration.
    const result = JSON.parse(execFileSync('python3', ['-c', script], { encoding: 'utf8' }))
    // Then broad automatic sync updates existing IDs, but explicit creation requires credentials.
    assert.equal(result.code, only ? 1 : 0)
    assert.deepEqual(result.calls, only ? [] : ['update_prompt_config', 'update_prompt'])
  })
}

test('every prompt sends only checks with text', () => {
  // Given every eval, including a surface that turns off a default check with null.
  const script = `
import importlib.util, json
spec = importlib.util.spec_from_file_location("ax_sync", ${JSON.stringify(path.join(__dirname, 'sync.py'))})
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
config = json.loads(module.CONFIG.read_text())
checks = {name: module.prompt_fields(config, name)[1]["checks"] for name in module.eval_names(config)}
print(json.dumps(checks))
`
  // When composing the prompts sync.py sends.
  const checks = JSON.parse(execFileSync('python3', ['-c', script], { encoding: 'utf8' }))
  // Then Firegoat receives no null check (it refuses one for a custom check), and the
  // one-sandbox surface, whose launcher deletes the sandbox, leaves that check out.
  for (const [name, map] of Object.entries(checks)) {
    for (const [check, text] of Object.entries(map)) {
      assert.equal(typeof text, 'string', `${name}: check ${check}`)
    }
  }
  assert.equal('sandbox-deleted' in checks['mcp-sandbox-long-build'], false)
  assert.equal(typeof checks['mcp-long-build']['sandbox-deleted'], 'string')
})

test('every stored setup command fits Firegoat\'s limit', () => {
  // Given every eval's composed setup command.
  const script = `
import importlib.util, json
spec = importlib.util.spec_from_file_location("ax_sync", ${JSON.stringify(path.join(__dirname, 'sync.py'))})
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
config = json.loads(module.CONFIG.read_text())
print(json.dumps({name: len(module.prompt_fields(config, name)[1]["setupCommand"]) for name in module.eval_names(config)}))
`
  // When measuring them.
  const lengths = JSON.parse(execFileSync('python3', ['-c', script], { encoding: 'utf8' }))
  // Then each is within the 16,384 characters Firegoat accepts.
  for (const [name, length] of Object.entries(lengths)) assert.ok(length <= 16384, `${name}: ${length}`)
})

test('legacy setup commands retain their original shell composition', () => {
  // Given the same source scripts used before adding task-specific MCP setup.
  const script = `
import importlib.util, json
spec = importlib.util.spec_from_file_location("ax_sync", ${JSON.stringify(path.join(__dirname, 'sync.py'))})
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
config = json.loads(module.CONFIG.read_text())
matches = []
for surface in ["python", "typescript", "cli", "go"]:
    _, prompt = module.prompt_fields(config, surface + "-run-python")
    expected = (module.ROOT / "setup/_common.sh").read_text() + "\\n" + (module.ROOT / "setup" / (surface + ".sh")).read_text()
    matches.append(prompt["setupCommand"] == expected)
print(json.dumps(matches))
`
  // When assembling the stored shell programs.
  const matches = JSON.parse(execFileSync('python3', ['-c', script], { encoding: 'utf8' }))
  // Then adding MCP setup does not rewrite existing surfaces.
  assert.deepEqual(matches, [true, true, true, true])
})
