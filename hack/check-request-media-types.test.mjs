// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0
//
// Run: node --test hack/check-request-media-types.test.mjs

import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { test } from 'node:test'

import { checkSpec, pointerTokens } from './request-media-types.mjs'

const CLI = resolve('hack/check-request-media-types.mjs')

const swagger2 = (extra) => ({ swagger: '2.0', info: {}, ...extra })
const openapi3 = (extra) => ({ openapi: '3.0.0', info: {}, ...extra })
const bodyParam = { name: 'request', in: 'body', required: true, schema: { type: 'object' } }
const jsonContent = { 'application/json': { schema: { type: 'object' } } }

test('every vendored spec declares its request media types', () => {
  for (const name of readdirSync('openapi-specs').filter((n) => n.endsWith('.json'))) {
    const file = join('openapi-specs', name)
    assert.deepEqual(checkSpec(JSON.parse(readFileSync(file, 'utf8')), file), [], file)
  }
})

test('swagger 2: inline body without consumes is caught', () => {
  const spec = swagger2({ paths: { '/env': { post: { parameters: [bodyParam] } } } })
  assert.deepEqual(checkSpec(spec, 's'), ['s: POST /env has a request body but no "consumes"'])
})

test('swagger 2: operation or global consumes satisfies the check', () => {
  const op = swagger2({ paths: { '/env': { post: { consumes: ['application/json'], parameters: [bodyParam] } } } })
  const global = swagger2({ consumes: ['application/json'], paths: { '/env': { post: { parameters: [bodyParam] } } } })
  assert.deepEqual(checkSpec(op, 's'), [])
  assert.deepEqual(checkSpec(global, 's'), [])
})

test('swagger 2: referenced body and formData parameters are resolved', () => {
  const parameters = { Body: bodyParam, Upload: { name: 'file', in: 'formData', type: 'file' } }
  const missing = swagger2({
    parameters,
    paths: {
      '/env': { post: { parameters: [{ $ref: '#/parameters/Body' }] } },
      '/upload': { parameters: [{ $ref: '#/parameters/Upload' }], post: {} },
    },
  })
  assert.deepEqual(checkSpec(missing, 's'), [
    's: POST /env has a request body but no "consumes"',
    's: POST /upload has a request body but no "consumes"',
  ])

  const declared = swagger2({
    parameters,
    paths: { '/env': { post: { consumes: ['application/json'], parameters: [{ $ref: '#/parameters/Body' }] } } },
  })
  assert.deepEqual(checkSpec(declared, 's'), [])
})

test('swagger 2: referenced query parameters are not bodies', () => {
  const spec = swagger2({
    parameters: { Q: { name: 'q', in: 'query', type: 'string' } },
    paths: { '/search': { get: { parameters: [{ $ref: '#/parameters/Q' }] } } },
  })
  assert.deepEqual(checkSpec(spec, 's'), [])
})

test('openapi 3: referenced request bodies are resolved', () => {
  const components = { requestBodies: { Ok: { content: jsonContent }, Empty: { required: true } } }
  const ok = openapi3({
    components,
    paths: { '/env': { post: { requestBody: { $ref: '#/components/requestBodies/Ok' } } } },
  })
  const empty = openapi3({
    components,
    paths: { '/env': { post: { requestBody: { $ref: '#/components/requestBodies/Empty' } } } },
  })
  assert.deepEqual(checkSpec(ok, 'o'), [])
  assert.deepEqual(checkSpec(empty, 'o'), ['o: POST /env has a requestBody without "content"'])
})

test('openapi 3: inline request body without content is caught', () => {
  const spec = openapi3({ paths: { '/env': { post: { requestBody: { required: true } } } } })
  assert.deepEqual(checkSpec(spec, 'o'), ['o: POST /env has a requestBody without "content"'])
})

test('referenced path items are walked', () => {
  const spec = openapi3({
    components: { pathItems: { Env: { post: { requestBody: { required: true } } } } },
    paths: { '/env': { $ref: '#/components/pathItems/Env' } },
  })
  assert.deepEqual(checkSpec(spec, 'o'), ['o: POST /env has a requestBody without "content"'])

  const escaped = swagger2({
    'x-paths': { '/env': { post: { parameters: [bodyParam] } } },
    paths: { '/env': { $ref: '#/x-paths/~1env' } },
  })
  assert.deepEqual(checkSpec(escaped, 's'), ['s: POST /env has a request body but no "consumes"'])
})

test('unresolvable references are reported instead of skipped', () => {
  const spec = openapi3({
    paths: {
      '/external': { $ref: 'other.json#/paths/~1x' },
      '/dangling': { post: { requestBody: { $ref: '#/components/requestBodies/Missing' } } },
      '/cycle': { post: { requestBody: { $ref: '#/components/requestBodies/A' } } },
    },
    components: {
      requestBodies: { A: { $ref: '#/components/requestBodies/B' }, B: { $ref: '#/components/requestBodies/A' } },
    },
  })
  assert.deepEqual(checkSpec(spec, 'o'), [
    'o: /external: unsupported $ref other.json#/paths/~1x',
    'o: POST /dangling: unresolved $ref #/components/requestBodies/Missing',
    'o: POST /cycle: cyclic $ref #/components/requestBodies/A',
  ])
})

test('JSON Pointer fragments are percent-decoded before splitting, then ~1 and ~0 unescaped in that order', () => {
  assert.deepEqual(pointerTokens('#/paths/~1env/post'), ['paths', '/env', 'post'])
  assert.deepEqual(pointerTokens('#%2Fpaths%2F~1env'), ['paths', '/env'])
  assert.deepEqual(pointerTokens('#/a%25b/c%20d'), ['a%b', 'c d'])
  assert.deepEqual(pointerTokens('#/~01'), ['~1'])
  assert.deepEqual(pointerTokens('#/%7E1x'), ['/x'])
  assert.deepEqual(pointerTokens('#'), [])
  assert.throws(() => pointerTokens('#paths'), /invalid \$ref #paths/)
})

test('percent-encoded refs resolve to the same target', () => {
  const spec = openapi3({
    components: { requestBodies: { 'Env Body': { required: true } } },
    paths: {
      '/a': { post: { requestBody: { $ref: '#%2Fcomponents%2FrequestBodies%2FEnv%20Body' } } },
      '/b': { post: { requestBody: { $ref: '#/components/requestBodies/Env%20Body' } } },
    },
  })
  assert.deepEqual(checkSpec(spec, 'o'), [
    'o: POST /a has a requestBody without "content"',
    'o: POST /b has a requestBody without "content"',
  ])
})

test('a malformed percent-encoding is reported', () => {
  const spec = openapi3({ paths: { '/a': { post: { requestBody: { $ref: '#/components/%E0%A4%A' } } } } })
  assert.equal(checkSpec(spec, 'o').length, 1)
})

test('the CLI runs when invoked directly or through a symlink', () => {
  const dir = mkdtempSync(join(tmpdir(), 'media-types-'))
  try {
    const bad = join(dir, 'bad.json')
    const good = join(dir, 'good.json')
    writeFileSync(bad, JSON.stringify(swagger2({ paths: { '/env': { post: { parameters: [bodyParam] } } } })))
    writeFileSync(good, JSON.stringify(swagger2({ consumes: ['application/json'], paths: {} })))
    const link = join(dir, 'check.mjs')
    symlinkSync(CLI, link)

    for (const script of [CLI, link]) {
      const failed = spawnSync(process.execPath, [script, bad], { encoding: 'utf8' })
      assert.equal(failed.status, 1, `${script}: ${failed.stderr}`)
      assert.match(failed.stderr, /POST \/env has a request body but no "consumes"/)

      const passed = spawnSync(process.execPath, [script, good], { encoding: 'utf8' })
      assert.equal(passed.status, 0, `${script}: ${passed.stderr}`)
      assert.equal(passed.stdout, `Request media types declared in ${good}\n`)
    }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('the CLI fails when there are no specs to check', () => {
  const dir = mkdtempSync(join(tmpdir(), 'media-types-'))
  try {
    const noDir = spawnSync(process.execPath, [CLI], { cwd: dir, encoding: 'utf8' })
    assert.equal(noDir.status, 1, noDir.stderr)
    assert.match(noDir.stderr, /^No OpenAPI specs to check/)
    assert.equal(noDir.stdout, '')

    mkdirSync(join(dir, 'openapi-specs'))
    writeFileSync(join(dir, 'openapi-specs', 'README.md'), 'not a spec')
    const emptyDir = spawnSync(process.execPath, [CLI], { cwd: dir, encoding: 'utf8' })
    assert.equal(emptyDir.status, 1, emptyDir.stderr)
    assert.match(emptyDir.stderr, /^No OpenAPI specs to check/)
    assert.equal(emptyDir.stdout, '')

    writeFileSync(join(dir, 'openapi-specs', 'api.json'), JSON.stringify(swagger2({ paths: {} })))
    const withSpec = spawnSync(process.execPath, [CLI], { cwd: dir, encoding: 'utf8' })
    assert.equal(withSpec.status, 0, withSpec.stderr)
    assert.equal(withSpec.stdout, `Request media types declared in ${join('openapi-specs', 'api.json')}\n`)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})
