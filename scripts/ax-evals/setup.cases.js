// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { test } = require('node:test')
const WORKFLOW = path.join(__dirname, '..', '..', '.github', 'workflows', 'ax_evals.yaml')
const SHA = 'c8114371cbfae6ee7ffce6aea618f8de7f161c91'

test('workflow: the report renders even when no eval saved an artifact', () => {
  const workflow = fs.readFileSync(WORKFLOW, 'utf8')
  const download = workflow.slice(workflow.indexOf('actions/download-artifact'), workflow.indexOf('merge-multiple'))
  assert.match(download, /continue-on-error: true/)
})

test('workflow: results are written and downloaded as <eval>.json in one directory', () => {
  const workflow = fs.readFileSync(WORKFLOW, 'utf8')
  const evalJob = workflow.slice(workflow.indexOf('  eval:'), workflow.indexOf('  report:'))
  const reportJob = workflow.slice(workflow.indexOf('  report:'))
  assert.match(evalJob, /save-result\.js "result\/\$\{NAME\}\.json"/)
  assert.match(evalJob, /path: result\/\$\{\{ matrix\.eval\.name \}\}\.json/)
  assert.match(evalJob, /EVALS_API_BASE_URL: https:\/\/firegoat\.ai\/evals/)
  assert.match(reportJob, /merge-multiple: true/)
})

test('workflow: plan only starts for the ax-eval label, and for manual runs', () => {
  const workflow = fs.readFileSync(WORKFLOW, 'utf8')
  const planJob = workflow.slice(workflow.indexOf('  plan:'), workflow.indexOf('    steps:'))
  const condition = /if: >-\n([\s\S]*?)\n    [a-z]/.exec(planJob)[1].replace(/\s+/g, ' ').trim()
  assert.equal(
    condition,
    "(github.event_name == 'pull_request_target' && github.event.label.name == 'ax-eval' && github.event.pull_request.head.repo.full_name == github.repository) || github.event_name == 'workflow_dispatch'",
  )
  assert.match(workflow, /pull_request_target:\n    types: \[labeled\]\n    branches: \[main\]/)
  const triggers = workflow.slice(workflow.indexOf('\non:\n'), workflow.indexOf('\npermissions:'))
  const keys = triggers.split('\n').filter((line) => /^  [a-z_]+:/.test(line)).map((line) => line.trim())
  assert.deepEqual(keys, ['pull_request_target:', 'workflow_dispatch:'])
})

test('workflow: fork PRs never run PR-controlled code on label events', () => {
  const workflow = fs.readFileSync(WORKFLOW, 'utf8')
  const planJob = workflow.slice(workflow.indexOf('  plan:'), workflow.indexOf('    steps:'))
  const labelClause = /github\.event_name == 'pull_request_target'[^|]*\)/.exec(planJob)
  assert.ok(labelClause, 'plan job has a pull_request clause')
  assert.match(labelClause[0], /github\.event\.pull_request\.head\.repo\.full_name == github\.repository/)
})

test('setup: commit under test is parsed from URL_MAP, never silently main', () => {
  const common = fs.readFileSync(path.join(__dirname, 'setup', '_common.sh'), 'utf8')
  const snippet = common.slice(common.indexOf('REF=$('), common.indexOf('esac') + 'esac'.length)
  const ref = (urlMap) => {
    try {
      return execFileSync('bash', ['-c', `set -euo pipefail\n${snippet}\necho "$REF"`], {
        env: { ...process.env, URL_MAP: urlMap },
        stdio: ['ignore', 'pipe', 'ignore'],
      }).toString().trim()
    } catch {
      return 'ERROR'
    }
  }
  assert.equal(ref(`git-ref.invalid=https://${SHA}.invalid`), SHA)
  assert.equal(ref(`x.com=https://a.b,git-ref.invalid=https://${SHA.toUpperCase()}.invalid`), SHA)
  assert.equal(ref('git-ref.invalid=https://abc1234.invalid'), 'ERROR')
  assert.equal(ref(''), 'main')
  assert.equal(ref('docs.example.com=https://preview.example.com'), 'main')
  assert.equal(ref('{"git-ref.invalid":"https://abc1234.invalid"}'), 'ERROR')
  assert.equal(ref('git-ref.invalid=https://not-a-sha.invalid'), 'ERROR')
})

test('sync: legacy checks and build setup survive prompt composition', () => {
  const out = execFileSync('python3', [path.join(__dirname, 'sync.py'), '--dry-run', '--only', 'cli-preview-url'], {
    env: { ...process.env, EVALS_API_KEY: '' },
  }).toString()
  const prompt = JSON.parse(out)
  assert.equal(prompt.eval, 'cli-preview-url')
  assert.ok(prompt.checks['opens-without-credential'] && prompt.checks.surface && prompt.checks['sandbox-deleted'])
  assert.match(prompt.setupCommand, /install_go\n/)
})

test('setup: node_satisfies compares the node on PATH with an engines floor', () => {
  const common = fs.readFileSync(path.join(__dirname, 'setup', '_common.sh'), 'utf8')
  const fn = common.slice(common.indexOf('node_satisfies() {'), common.indexOf('install_node() {'))
  const ok = (floor) => {
    try {
      execFileSync('bash', ['-c', `${fn}\nnode_satisfies "$1"`, 'x', floor], { stdio: 'ignore' })
      return true
    } catch {
      return false
    }
  }
  const [major, minor] = process.versions.node.split('.').map(Number)
  assert.equal(ok(`>=${major}.${minor}.0`), true)
  assert.equal(ok(`>= ${major - 1}`), true)
  assert.equal(ok(`>=${major + 1}.0.0`), false)
  assert.equal(ok(`>=${major}.${minor + 1}.0`), false)
})

function saveResult(report, env = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-save-'))
  const out = path.join(dir, 'r.json')
  execFileSync(process.execPath, [path.join(__dirname, 'save-result.js'), out], {
    env: { ...process.env, NAME: 'cli-run-python', REPORT_JSON: JSON.stringify(report), ...env },
  })
  return JSON.parse(fs.readFileSync(out, 'utf8'))
}

test('save-result: the top-level narrative wins, legacy is the fallback, credentials are redacted', () => {
  const legacy = { keyFinding: 'legacy', frictionPoints: [{ severity: 'minor', desc: 'old' }] }
  const top = saveResult({ keyFinding: 'top', frictionPoints: [{ severity: 'major', desc: 'new' }], legacy })
  assert.equal(top.keyFinding, 'top')
  assert.deepEqual(top.frictionPoints, [{ severity: 'major', text: 'new' }])
  const fallback = saveResult({ keyFinding: null, frictionPoints: [], legacy })
  assert.equal(fallback.keyFinding, 'legacy')
  assert.deepEqual(fallback.frictionPoints, [{ severity: 'minor', text: 'old' }])
  const key = `dtn_${'b2'.repeat(16)}`
  const leaked = saveResult({ keyFinding: `ran env:\n${key}` }, { FAILURE_REASON: `also ${key}` })
  assert.ok(!JSON.stringify(leaked).includes(key))
  assert.equal(leaked.keyFinding, 'ran env:\nREDACTED')
  assert.ok(saveResult({ keyFinding: 'x'.repeat(5000) }).keyFinding.length <= 600)
  const odd = saveResult({ frictionPoints: [null, 'x', { severity: '@team **bold**', desc: 'd' }] })
  assert.deepEqual(odd.frictionPoints, [{ severity: 'other', text: 'd' }])
})

test('workflow: the harness comes from the base branch tip, and every job uses the commit plan used', () => {
  const workflow = fs.readFileSync(WORKFLOW, 'utf8')
  const refs = [...workflow.matchAll(/^\s+ref: (.+)$/gm)].map((m) => m[1].trim())
  assert.deepEqual(refs.filter((ref) => !ref.startsWith('18bd03')), [
    '${{ github.sha }}',
    '${{ needs.plan.outputs.harness }}',
    '${{ needs.plan.outputs.harness }}',
  ])
  assert.ok(refs.every((ref) => !/pull_request\.(base\.sha|head)/.test(ref)))
  const planJob = workflow.slice(workflow.indexOf('  plan:'), workflow.indexOf('  eval:'))
  assert.match(planJob, /harness: \$\{\{ steps\.harness\.outputs\.sha \}\}/)
  assert.match(planJob, /- id: harness\n\s+run: echo "sha=\$\(git rev-parse HEAD\)" >> "\$GITHUB_OUTPUT"/)
  assert.ok(planJob.indexOf('- id: harness') > planJob.indexOf('actions/checkout'), 'records the commit after the checkout')
  const save = workflow.slice(workflow.indexOf('- name: Save result'), workflow.indexOf('upload-artifact'))
  assert.doesNotMatch(save, /EVALS_API_KEY/)
})

test('workflow: the eval step redacts everything the evals action logs or outputs', () => {
  const workflow = fs.readFileSync(WORKFLOW, 'utf8')
  const step = workflow.slice(workflow.indexOf('      - id: eval'), workflow.indexOf('- name: Save result'))
  assert.match(step, /require\(`\$\{process\.env\.GITHUB_WORKSPACE\}\/scripts\/ax-evals\/redact\.js`\)/)
  for (const method of ['setOutput', 'setFailed', 'warning', 'notice', 'info']) {
    assert.match(step, new RegExp(`${method}: \\([^)]*\\) => (\\{[^}]*)?core\\.${method}\\([^\\n]*redact\\(`), method)
  }
  assert.match(step, /await run\(\{ core: redacting,/)
})
