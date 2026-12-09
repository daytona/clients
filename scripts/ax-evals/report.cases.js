// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { test } = require('node:test')
const { render, loadResults } = require('./report.js')
const SHA = 'c8114371cbfae6ee7ffce6aea618f8de7f161c91'

test('loadResults: an unreadable result reads as did not finish', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-results-bad-'))
  fs.writeFileSync(path.join(dir, 'cli-run-python.json'), '{"a":"\\u001R"}')
  const [result] = loadResults(dir, [{ name: 'cli-run-python', title: 'CLI: Run Python' }])
  assert.ok(render({ sha: SHA, runUrl: 'u', results: [result] }).join('\n').includes('| CLI: Run Python | ⏹️ Did not finish |'))
})

test('loadResults: a results directory that was never created reads as not started', () => {
  const results = loadResults(path.join(os.tmpdir(), 'ax-results-missing-' + process.pid), [{ name: 'cli-run-python', title: 'CLI: Run Python' }])
  assert.deepEqual(results.map((r) => [r.title, r.finalStatus]), [['CLI: Run Python', '']])
})

test('loadResults: reads <eval>.json from one directory, missing ones as not started', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ax-results-'))
  fs.writeFileSync(
    path.join(dir, 'cli-preview-url.json'),
    JSON.stringify({ name: 'cli-preview-url', finalStatus: 'completed', outcome: 'succeeded' }),
  )
  const results = loadResults(dir, [
    { name: 'cli-preview-url', title: 'CLI: Preview URL' },
    { name: 'python-git-commit', title: 'Python SDK: Git commit' },
  ])
  assert.deepEqual(
    results.map((r) => [r.title, r.finalStatus, r.outcome]),
    [
      ['CLI: Preview URL', 'completed', 'succeeded'],
      ['Python SDK: Git commit', '', undefined],
    ],
  )
})

test('render: every status label', () => {
  const checklist = (values) => JSON.stringify({ reward: { checklist: values } })
  const out = render({
    sha: SHA,
    runUrl: 'u',
    results: [
      { title: 'A', finalStatus: 'completed', outcome: 'goal_not_met' },
      { title: 'B', finalStatus: 'failed' },
      { title: 'C', finalStatus: 'superseded' },
      { title: 'D', finalStatus: 'running' },
      { title: 'E', finalStatus: '' },
      { title: 'F', finalStatus: 'completed', outcome: 'succeeded', reportJson: checklist({ a: 1, b: 0 }) },
      { title: 'G', finalStatus: 'completed', outcome: 'succeeded', reportJson: checklist({ a: 1 }) },
      { title: 'H', finalStatus: 'completed', outcome: 'succeeded', reportJson: '' },
      { title: 'I', finalStatus: '', failureReason: 'failed to start eval: 401' },
      { title: 'J', finalStatus: '', runId: 'r1', failureReason: 'fatal error during polling (404)' },
      { title: 'K', finalStatus: '', runId: 'r2' },
    ],
  }).join('\n')
  const expected = {
    A: '❌ goal\\_not\\_met',
    B: '💥 Failed',
    C: '↪️ Superseded',
    D: '⏱️ Timed out',
    E: '⚠️ Not started',
    F: '⚠️ Succeeded, checks failed',
    I: '💥 Could not start',
    J: '⏹️ Did not finish',
    K: '⏹️ Did not finish',
    G: '✅ Succeeded',
    H: '⚠️ Succeeded, checks missing',
  }
  for (const [title, label] of Object.entries(expected))
    assert.ok(out.includes(`| ${title} | ${label} |`), `${title}: ${label}`)
  assert.doesNotMatch(out, /All evals succeeded/)
  assert.match(out, /^### AX evals \(Firegoat\)$/m)
})

test('render: a nulled score explains itself when there is no key finding', () => {
  const reportJson = JSON.stringify({ reward: { checklist: { a: 1 } }, nullNotice: 'Score nulled: the session ended early' })
  const out = render({ sha: SHA, runUrl: 'u', results: [{ title: 'Py', finalStatus: 'completed', outcome: 'goal_not_met', reportJson }] })
  assert.ok(out.includes('- **Py:** Score nulled: the session ended early'))
})

test('render: friction points without a finding, and an empty checklist', () => {
  const out = render({
    sha: SHA,
    runUrl: 'u',
    results: [
      { title: 'Ts', finalStatus: 'completed', outcome: 'succeeded', reportJson: JSON.stringify({ reward: { checklist: {} } }), frictionPoints: [{ severity: 'minor', text: 'slow docs' }] },
    ],
  }).join('\n')
  assert.ok(out.includes('| Ts | ⚠️ Succeeded, checks missing | – |'))
  assert.ok(out.includes('- **Ts:** friction points\n  - _minor_: slow docs'))
})

test('render: report fields cannot break the table or link elsewhere', () => {
  const reportJson = JSON.stringify({ reward: { checklist: { 'a|b': 0, ok: 1 } }, metrics: { time: '1m|2', cost: '$1\n| x', errors: 0 } })
  const out = render({
    sha: SHA,
    runUrl: 'u',
    results: [
      { title: 'A', finalStatus: 'completed', outcome: 'succeeded', reportJson, reportUrl: 'https://evil.example/r' },
      { title: 'B', finalStatus: 'completed', outcome: 'goal|not', reportUrl: 'https://firegoat.ai/evals/daytona.io/reports/x(1)' },
    ],
  })
  const rowA = out.find((l) => l.startsWith('| A |'))
  assert.equal(rowA.split(/(?<!\\)\|/).length, 9)
  assert.ok(rowA.endsWith('| – |'))
  assert.ok(rowA.includes('| 0 |'))
  const rowB = out.find((l) => l.startsWith('| B |'))
  assert.equal(rowB.split(/(?<!\\)\|/).length, 9)
  assert.ok(rowB.includes('[report](https://firegoat.ai/evals/daytona.io/reports/x%281%29)'))
  const piped = render({ sha: SHA, runUrl: 'u', results: [{ title: 'P', finalStatus: 'failed', reportUrl: 'https://firegoat.ai/r/x|https://evil.example/|y' }] })
  const rowP = piped.find((l) => l.startsWith('| P |'))
  assert.equal(rowP.split(/(?<!\\)\|/).length, 9)
  assert.ok(rowP.includes('[report](https://firegoat.ai/r/x%7Chttps://evil.example/%7Cy)'))
})

test('render: agent text cannot autolink or cross-reference', () => {
  const out = render({
    sha: SHA,
    runUrl: 'u',
    results: [{ title: 'Py', finalStatus: 'failed', failureReason: 'see daytona/clients#609, GH-5, https://e.example/x and www.e.example' }],
  }).join('\n')
  const line = out.split('\n').find((l) => l.startsWith('- **Py'))
  for (const live of ['clients\\#609', 'clients#609', 'GH-5', 'https://', 'www.']) assert.ok(!line.includes(live), live)
  const refs = render({
    sha: SHA,
    runUrl: 'u',
    results: [{ title: 'Ts', finalStatus: 'failed', failureReason: `ping &commat;octocat, see &num;1, dtn&lowbar;${'c3'.repeat(16)}` }],
  }).join('\n')
  assert.ok(refs.includes('\\&commat;octocat') && refs.includes('\\&num;1') && refs.includes('REDACTED') && !refs.includes('c3c3'))
})

test('render: agent text cannot render as math', () => {
  const out = render({ sha: SHA, runUrl: 'u', results: [{ title: 'Py', finalStatus: 'failed', failureReason: 'is $O(n^2)$ and $\\Huge{x}$, cost $0.25' }] }).join('\n')
  const line = out.split('\n').find((l) => l.startsWith('- **Py'))
  assert.equal(line.replace(/<span>\$<\/span>/g, '').includes('$'), false)
  assert.equal((line.match(/<span>\$<\/span>/g) || []).length, 5)
})

test('render: the comment stays under GitHub\'s limit even when escaping grows the text', () => {
  const dollars = '$'.repeat(600)
  const results = Array.from({ length: 15 }, (_, i) => ({
    title: `E${i}`,
    finalStatus: 'failed',
    failureReason: dollars,
    frictionPoints: [1, 2, 3].map(() => ({ severity: 'minor', text: '$'.repeat(240) })),
  }))
  const out = render({ sha: SHA, runUrl: 'u', results }).join('\n')
  assert.ok(out.length < 65536, String(out.length))
  assert.ok(out.includes('| E14 |'))
  const huge = { reward: { checklist: { a: 1 } }, metrics: { time: 'x'.repeat(1000), cost: '$'.repeat(1000), errors: '$'.repeat(1000) } }
  const table = render({ sha: SHA, runUrl: 'u', results: Array.from({ length: 15 }, (_, i) => ({ title: `T${i}`, finalStatus: 'completed', outcome: '$'.repeat(1000), reportJson: JSON.stringify(huge) })) }).join('\n')
  assert.ok(table.length < 65536, String(table.length))
  const many = { reward: { checklist: Object.fromEntries(Array.from({ length: 30 }, (_, i) => [`${'$'.repeat(40)}${i}`, 0])) } }
  const checks = render({ sha: SHA, runUrl: 'u', results: Array.from({ length: 15 }, (_, i) => ({ title: `M${i}`, finalStatus: 'completed', outcome: 'succeeded', reportJson: JSON.stringify(many) })) }).join('\n')
  assert.ok(checks.length < 65536, String(checks.length))
  assert.ok(checks.includes('+27 more'))
  const cost = render({ sha: SHA, runUrl: 'u', results: [{ title: 'C', finalStatus: 'completed', outcome: 'succeeded', reportJson: JSON.stringify({ reward: { checklist: { a: 1 } }, metrics: { cost: '$0.46' } }) }] }).join('\n')
  assert.ok(cost.includes('| $0.46 |'))
})

test('render: long agent text is capped', () => {
  const out = render({ sha: SHA, runUrl: 'u', results: [{ title: 'Ts', finalStatus: 'failed', failureReason: 'x'.repeat(20000) }] }).join('\n')
  assert.ok(out.length < 2000)
})

test('render: re-run hint names the PR and main', () => {
  const out = render({ sha: SHA, runUrl: 'u', pr: '42', results: [] }).join('\n')
  assert.match(out, /gh workflow run ax_evals\.yaml --repo daytona\/clients --ref main -f pr=42 -f evals=all/)
})

test('render: escapes agent text', () => {
  const out = render({
    sha: SHA,
    runUrl: 'u',
    results: [{ title: 'CLI', finalStatus: 'failed', failureReason: 'ping @daytona/team a\\|b | c' }],
  }).join('\n')
  const line = out.split('\n').find((l) => l.startsWith('- **CLI'))
  assert.ok(line.includes('@\u200bdaytona/team'))
  assert.ok(line.includes('a\\\\\\|b \\| c'))
  const md = render({
    sha: SHA,
    runUrl: 'u',
    results: [{ title: 'Py', finalStatus: 'failed', failureReason: '![x](https://e.example/i.png) [click](https://e.example) <img src=x> **bold** `code`' }],
  }).join('\n')
  const mdLine = md.split('\n').find((l) => l.startsWith('- **Py'))
  assert.equal(
    mdLine,
    '- **Py:** \\!\\[x\\]\\(https:\u200b//e.example/i.png\\) \\[click\\]\\(https:\u200b//e.example\\) \\<img src=x\\> \\*\\*bold\\*\\* \\`code\\`',
  )
})
