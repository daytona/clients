/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Run with `node --test scripts/v0-imports.test.mjs` (`npm test` runs it as
// `pretest`). The dependency scan bundle-v0.mjs runs over the v0 sources.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { lexSource, sourceSpecifiers } from './v0-imports.mjs'

test('reads the import, export, require and dynamic import forms', () => {
  const source = [
    "import axios from 'axios'",
    "import { a } from './local'",
    "import type { T } from 'types-only'",
    "export { b } from 'tslib'",
    "const ws = require('ws')",
    "const glob = await import('tinyglobby')",
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source).sort(), ['./local', 'axios', 'tinyglobby', 'tslib', 'ws'])
})

test('reads requireUntraced calls with and without lookup options', () => {
  const source = [
    "const api = requireUntraced('@opentelemetry/api')",
    "const sdk = requireUntraced('@opentelemetry/sdk-node', options)",
    "const http = requireUntraced(\n  '@opentelemetry/instrumentation-http',\n  options,\n)",
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source).sort(), [
    '@opentelemetry/api',
    '@opentelemetry/instrumentation-http',
    '@opentelemetry/sdk-node',
  ])
})

test("does not count requireUntraced's own declaration as a call", () => {
  const source = [
    'export function requireUntraced(id: string, options?: UntracedRequireOptions): unknown {',
    '  return undefined',
    '}',
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source), [])
})

for (const [label, call] of [
  ['a variable', 'requireUntraced(name, options)'],
  ['a template literal', 'requireUntraced(`@opentelemetry/${name}`)'],
  ['a concatenation', "requireUntraced('@opentelemetry/' + name)"],
]) {
  test(`fails on a requireUntraced call naming its package through ${label}`, () => {
    const source = `const ok = requireUntraced('@opentelemetry/api')\nconst missed = ${call}\n`
    assert.throws(
      () => sourceSpecifiers(source, 'utils/Import.ts'),
      /utils\/Import\.ts calls requireUntraced 2 time\(s\), but only 1 name a package as a string literal/,
    )
  })
}

test('ignores requireUntraced text in comments, strings, templates and regular expressions', () => {
  const source = [
    '// requireUntraced(name) is how the packages load',
    '/* requireUntraced(`x`) */',
    '/** See {@link requireUntraced}: requireUntraced(id, options). */',
    "const hint = 'call requireUntraced(name) yourself'",
    'const doc = `requireUntraced(${"name"})`',
    'const pattern = /requireUntraced\\(name\\)/',
    "const api = requireUntraced('@opentelemetry/api')",
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source), ['@opentelemetry/api'])
})

test('reads a requireUntraced call with a comment inside its arguments', () => {
  const source = [
    "const a = requireUntraced(/* the API */ '@opentelemetry/api')",
    "const b = requireUntraced(\n  // the SDK\n  '@opentelemetry/sdk-node', /* where */ options)",
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source).sort(), ['@opentelemetry/api', '@opentelemetry/sdk-node'])
})

test('still fails on a non-literal call inside a template expression', () => {
  const source = 'const loaded = `${requireUntraced(name)}`\n'
  assert.throws(() => sourceSpecifiers(source), /calls requireUntraced 1 time\(s\), but only 0/)
})

test('keeps quotes in regular expressions and divisions from opening a string', () => {
  const source = [
    "const encoded = value.replace(/[!'()*]/g, (char) => char)",
    'const half = total / 2 / 1',
    "const api = requireUntraced('@opentelemetry/api')",
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source), ['@opentelemetry/api'])
  const { code } = lexSource(source)
  assert.equal(code.length, source.length)
  assert.match(code, /total \/ 2 \/ 1/)
})

test('keeps UTF-16 offsets when astral characters come before a call', () => {
  const source = [
    "const banner = '🚀 ready'",
    'const shown = `📦 ${count} packages`',
    'const emoji = /😀/u',
    '// 🎉 comment',
    "const api = requireUntraced('@opentelemetry/api')",
    "const sdk = requireUntraced('@opentelemetry/sdk-node', options)",
  ].join('\n')
  assert.deepEqual(sourceSpecifiers(source).sort(), ['@opentelemetry/api', '@opentelemetry/sdk-node'])
  const { code, stripped } = lexSource(source)
  assert.equal(code.length, source.length)
  assert.equal(stripped.length, source.length)
})
