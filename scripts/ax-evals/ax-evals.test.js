// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Run with: node --test scripts/ax-evals/ax-evals.test.js
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { test } = require('node:test')
const plan = require('./plan.js')
const { render } = require('./report.js')
const { upsertComment } = require('./comment.js')
const config = require('./evals.json')

const BOT = { login: 'github-actions[bot]' }
const SHA = 'c8114371cbfae6ee7ffce6aea618f8de7f161c91'
const REPO = { owner: 'daytona', repo: 'clients' }
const ALL = plan.evalsOf(config).map((e) => e.name)
const TASKS = ['run-python', 'custom-image', 'file-roundtrip', 'git-commit', 'preview-url']

function mockGithub({
  role = 'write',
  fork = false,
  base = 'main',
  files = [{ filename: 'cli/cmd/root.go' }],
  comments = [],
} = {}) {
  const calls = []
  const asked = []
  return {
    calls,
    asked,
    paginate: async (fn, args) => (await fn(args)).data,
    rest: {
      repos: {
        getCollaboratorPermissionLevel: async ({ username }) => {
          asked.push(username)
          return { data: { permission: role, role_name: role === 'write' ? 'custom-writer' : role } }
        },
      },
      pulls: {
        get: async () => ({
          data: {
            state: 'open',
            base: { ref: base },
            head: { sha: SHA, ref: 'feature/x', repo: { full_name: fork ? 'someone/clients' : 'daytona/clients' } },
          },
        }),
        listFiles: async () => ({ data: files }),
      },
      issues: {
        listComments: async () => ({ data: comments }),
        createComment: async ({ body }) => calls.push(['create', body]),
        updateComment: async ({ comment_id, body }) => calls.push(['update', comment_id, body]),
        deleteComment: async ({ comment_id }) => calls.push(['delete', comment_id]),
      },
    },
  }
}

function mockCore() {
  const outputs = {}
  return {
    outputs,
    setOutput: (k, v) => (outputs[k] = v),
    info() {},
    notice: (m) => (outputs.notice = m),
    warning: (m) => (outputs.warning = m),
    setFailed: (m) => (outputs.failed = m),
  }
}

function dispatchContext(evals, actor = 'dev', pr = '7') {
  return {
    eventName: 'workflow_dispatch',
    repo: REPO,
    serverUrl: 'https://github.com',
    runId: 100,
    payload: { inputs: { pr, evals }, sender: { login: actor } },
  }
}

async function runPlan(github, context) {
  const core = mockCore()
  await plan({ github, context, core, config: { ...config, promptIds: Object.fromEntries(ALL.map((name) => [name, config.promptIds[name] || 'test-prompt'])) } })
  return core.outputs
}

const names = (outputs) => JSON.parse(outputs.matrix).map((entry) => entry.name)
const onSurface = (surface) => TASKS.map((task) => `${surface}-${task}`)

test('evals.json: legacy prompts stay provisioned and stored ids are unique and known', () => {
  for (const surface of ['python', 'typescript', 'cli', 'go']) for (const name of onSurface(surface)) assert.ok(config.promptIds[name])
  assert.ok(Object.keys(config.promptIds).every((name) => ALL.includes(name)))
  assert.equal(new Set(Object.values(config.promptIds)).size, Object.keys(config.promptIds).length, 'every stored eval has its own prompt')
  for (const id of Object.values(config.promptIds)) assert.match(id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/)
  for (const surface of Object.keys(config.surfaces)) {
    assert.ok(fs.existsSync(path.join(__dirname, 'setup', `${surface}.sh`)), `setup/${surface}.sh`)
  }
})

test('parseEvals', () => {
  assert.deepEqual(plan.parseEvals(''), [])
  assert.deepEqual(plan.parseEvals(undefined), [])
  assert.deepEqual(plan.parseEvals(' python, TS  cli-preview-url'), ['python', 'ts', 'cli-preview-url'])
})

test('selectByTokens: surfaces, tasks, single evals, aliases and all', () => {
  assert.deepEqual(plan.selectByTokens(config, ['all']).names, ALL)
  assert.deepEqual(plan.selectByTokens(config, ['py']).names, onSurface('python'))
  assert.deepEqual(plan.selectByTokens(config, ['preview-url']).names, ['python-preview-url', 'typescript-preview-url', 'cli-preview-url', 'go-preview-url'])
  assert.deepEqual(plan.selectByTokens(config, ['cli-git-commit', 'ts']).names, [...onSurface('typescript'), 'cli-git-commit'])
  assert.deepEqual(plan.selectByTokens(config, ['go']).names, onSurface('go'))
  assert.deepEqual(plan.selectByTokens(config, ['rust']), { unknown: 'rust' })
})

test('selectByPaths', () => {
  assert.deepEqual(plan.selectByPaths(config, ['sdk-python/src/x.py', 'README.md']), onSurface('python'))
  assert.deepEqual(plan.selectByPaths(config, ['cli/main.go', 'sdk-typescript/src/a.ts']), [...onSurface('typescript'), ...onSurface('cli')])
  assert.deepEqual(plan.selectByPaths(config, ['sdk-go/sandbox.go']), onSurface('go'))
  assert.deepEqual(plan.selectByPaths(config, ['docs/x.md', 'examples/a.py']), [])
  assert.deepEqual(plan.selectByPaths(config, ['contract/api-openapi.json']), ALL)
  assert.deepEqual(plan.selectByPaths(config, ['scripts/ax-evals/evals.json']), [])
  assert.deepEqual(plan.selectByPaths(config, ['.github/workflows/ax_evals.yaml']), [])
  assert.deepEqual(plan.selectByPaths(config, ['contracts/x']), [])
  const synthetic = { ...config, sharedPaths: ['a/b.json', 'dir/'] }
  assert.deepEqual(plan.selectByPaths(synthetic, ['a/b.json']), ALL)
  assert.deepEqual(plan.selectByPaths(synthetic, ['dir/x/y.md']), ALL)
  assert.deepEqual(plan.selectByPaths(synthetic, ['a/b.json.bak', 'dirx/y']), [])
})

test('plan: changed surfaces for a write user', async () => {
  const github = mockGithub()
  const outputs = await runPlan(github, dispatchContext(''))
  assert.deepEqual(names(outputs), onSurface('cli'))
  assert.equal(JSON.parse(outputs.matrix)[0].title, 'CLI: Run Python')
  assert.equal(JSON.parse(outputs.matrix)[0].promptId, config.promptIds['cli-run-python'])
  assert.equal(outputs.sha, SHA)
  assert.equal(outputs.pr, '7')
  assert.match(github.calls[0][1], /Running 5 evals/)
})

test('plan: label trigger', async () => {
  const context = {
    ...dispatchContext(''),
    eventName: 'pull_request_target',
    payload: { pull_request: { number: 7 }, sender: { login: 'dev' } },
  }
  assert.deepEqual(names(await runPlan(mockGithub(), context)), onSurface('cli'))
})

test('plan: rejects triage users and non-collaborators', async () => {
  for (const role of ['triage', 'read', 'none']) {
    const blocked = mockGithub({ role })
    assert.equal((await runPlan(blocked, dispatchContext('all'))).matrix, '[]', role)
  }
  let github = mockGithub({ role: 'read' })
  assert.equal((await runPlan(github, dispatchContext('all'))).matrix, '[]')
  assert.deepEqual(github.calls, [])
  assert.deepEqual(github.asked, ['dev'])
  const custom = mockGithub()
  assert.equal(JSON.parse((await runPlan(custom, dispatchContext('all', 'stranger'))).matrix).length, ALL.length)
  assert.deepEqual(custom.asked, ['stranger'])
  github = mockGithub()
  github.rest.repos.getCollaboratorPermissionLevel = async () => {
    throw Object.assign(new Error('Not Found'), { status: 404 })
  }
  assert.equal((await runPlan(github, dispatchContext('all', 'stranger'))).matrix, '[]')
  assert.deepEqual(github.calls, [])
})

test('plan: forks, other bases, unknown evals, selection, renames, nothing changed', async () => {
  assert.match((await runPlan(mockGithub({ fork: true }), dispatchContext('all'))).notice, /forks/)
  const toV0 = await runPlan(mockGithub({ base: 'release/v0' }), dispatchContext('all'))
  assert.match(toV0.notice, /targets release\/v0/)
  assert.equal(toV0.matrix, '[]')
  assert.match((await runPlan(mockGithub(), dispatchContext('rust'))).failed, /Unknown eval 'rust'/)
  assert.deepEqual(names(await runPlan(mockGithub(), dispatchContext('preview-url, cli-preview-url'))), [
    'python-preview-url', 'typescript-preview-url', 'cli-preview-url', 'go-preview-url',
  ])
  assert.equal(JSON.parse((await runPlan(mockGithub(), dispatchContext('all'))).matrix).length, ALL.length)
  const renamed = mockGithub({ files: [{ filename: 'legacy/x.py', previous_filename: 'sdk-python/x.py' }] })
  assert.deepEqual(names(await runPlan(renamed, dispatchContext(''))), onSurface('python'))
  const huge = mockGithub({ files: Array.from({ length: 3000 }, (_, i) => ({ filename: `docs/${i}.md` })) })
  assert.equal(names(await runPlan(huge, dispatchContext(''))).length, ALL.length)
  const docsOnly = mockGithub({ files: [{ filename: 'README.md' }] })
  assert.equal((await runPlan(docsOnly, dispatchContext(''))).matrix, '[]')
  assert.match(docsOnly.calls[0][1], /nothing was evaluated/)
  assert.match(docsOnly.calls[0][1], /--ref main -f pr=7 -f evals=all/)
  assert.doesNotMatch(docsOnly.calls[0][1], /workflow or scripts|only when a merge/)
  const harnessOnly = mockGithub({ files: [{ filename: 'scripts/ax-evals/plan.js' }] })
  assert.equal((await runPlan(harnessOnly, dispatchContext(''))).matrix, '[]')
  assert.match(harnessOnly.calls[0][1], /dispatch with `--ref feature\/x` instead/)
  assert.doesNotMatch(harnessOnly.calls[0][1], /only when a merge/)
  const mixed = mockGithub({ files: [{ filename: 'cli/main.go' }, { filename: 'scripts/ax-evals/report.js' }] })
  assert.deepEqual(names(await runPlan(mixed, dispatchContext(''))), onSurface('cli'))
  assert.match(mixed.calls[0][1], /Running 5 evals[\s\S]*dispatch with `--ref feature\/x` instead/)
  const mixedCore = mockCore()
  await plan({ github: mockGithub({ files: [{ filename: 'cli/main.go' }, { filename: 'scripts/ax-evals/report.js' }] }), context: dispatchContext(''), core: mixedCore })
  const notes = JSON.parse(mixedCore.outputs.notes)
  assert.equal(notes.length, 1)
  assert.ok(render({ sha: SHA, runUrl: 'u', results: [], notes }).join('\n').includes('dispatch with `--ref feature/x` instead'))
  const setupOnly = mockGithub({ files: [{ filename: 'scripts/ax-evals/setup/typescript.sh' }] })
  await runPlan(setupOnly, dispatchContext(''))
  assert.match(setupOnly.calls[0][1], /change only when a merge to `main` syncs them/)
  assert.doesNotMatch(setupOnly.calls[0][1], /--ref feature/)
  const moved = mockGithub({ files: [{ filename: 'legacy/plan.js', previous_filename: 'scripts/ax-evals/plan.js' }] })
  await runPlan(moved, dispatchContext(''))
  assert.match(moved.calls[0][1], /workflow or scripts/)
  const odd = mockGithub({ files: [{ filename: 'scripts/ax-evals/plan.js' }] })
  const get = odd.rest.pulls.get
  odd.rest.pulls.get = async (args) => {
    const r = await get(args)
    r.data.head.ref = "x';rm -rf ~;`@team`$HOME"
    return r
  }
  await runPlan(odd, dispatchContext(''))
  assert.ok(odd.calls[0][1].includes("`--ref <this PR's branch>`"))
  assert.ok(!odd.calls[0][1].includes('@team'))
  const failing = mockGithub({ files: [{ filename: 'README.md' }] })
  failing.rest.issues.createComment = async () => { throw new Error('secondary rate limit') }
  const quiet = await runPlan(failing, dispatchContext(''))
  assert.equal(quiet.matrix, '[]')
  assert.equal(quiet.failed, undefined)
  assert.match(quiet.warning, /secondary rate limit/)
})

test('plan: manual runs need a pull request number', async () => {
  for (const pr of ['', '0', '-3', '1.5', 'abc']) {
    const github = mockGithub()
    const outputs = await runPlan(github, dispatchContext('all', 'dev', pr))
    assert.match(outputs.failed, /Not a pull request number/)
    assert.equal(outputs.matrix, '[]')
    assert.deepEqual(github.calls, [])
  }
})

test('upsertComment: newest run wins, spoofed and duplicate markers', async () => {
  const comments = [
    { id: 5, user: { login: 'mallory' }, body: '<!-- ax-evals -->\n<!-- ax-evals-run:999999 -->' },
    { id: 6, user: BOT, body: '<!-- ax-evals -->\n<!-- ax-evals-run:200 -->' },
    { id: 7, user: BOT, body: '<!-- ax-evals -->\n<!-- ax-evals-run:150 -->' },
  ]
  let github = mockGithub({ comments })
  assert.equal(await upsertComment(github, REPO, 7, 100, ['older']), false)
  assert.deepEqual(github.calls, [['delete', 7]])
  github = mockGithub({ comments: comments.slice(0, 2) })
  assert.equal(await upsertComment(github, REPO, 7, 300, ['newer']), true)
  assert.equal(github.calls[0][1], 6)
  github = mockGithub({ comments: [comments[2], comments[1]] })
  assert.equal(await upsertComment(github, REPO, 7, 100, ['older']), false)
  assert.deepEqual(github.calls, [['delete', 7]])
  github = mockGithub({ comments: comments.slice(1) })
  github.rest.issues.deleteComment = async () => { throw Object.assign(new Error('Not Found'), { status: 404 }) }
  assert.equal(await upsertComment(github, REPO, 7, 300, ['x']), true)
})

require('./report.cases.js')
require('./redact.cases.js')
require('./setup.cases.js')
