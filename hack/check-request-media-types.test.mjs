// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0
//
// Run: node --test hack/check-request-media-types.test.mjs

import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { test } from 'node:test'

import { checkSpec } from './check-request-media-types.mjs'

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
