#!/usr/bin/env node
// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0
//
// Fails when an operation in a vendored OpenAPI spec takes a request body but
// declares no request media type. Generated clients then send the body without
// a Content-Type, and the Java client refuses to serialize it at all.
//
// Local `$ref`s (path items, parameters, request bodies) are resolved before
// checking. A `$ref` that cannot be resolved is reported, so nothing is skipped.
//
// Usage: node hack/check-request-media-types.mjs [spec ...]
// Defaults to every spec under openapi-specs/.

import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'

const METHODS = ['get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace']

/** Follows local `$ref` chains (`#/...`) to the referenced object. Throws on external, dangling or cyclic refs. */
function deref(spec, value) {
  const seen = new Set()
  let current = value
  while (current && typeof current === 'object' && typeof current.$ref === 'string') {
    const ref = current.$ref
    if (!ref.startsWith('#/')) throw new Error(`unsupported $ref ${ref}`)
    if (seen.has(ref)) throw new Error(`cyclic $ref ${ref}`)
    seen.add(ref)
    current = ref
      .slice(2)
      .split('/')
      .map((token) => decodeURIComponent(token).replace(/~1/g, '/').replace(/~0/g, '~'))
      .reduce((node, token) => (node && typeof node === 'object' ? node[token] : undefined), spec)
    if (current === undefined) throw new Error(`unresolved $ref ${ref}`)
  }
  return current
}

export function checkSpec(spec, label) {
  const problems = []
  const swagger2 = typeof spec.swagger === 'string'
  const resolve = (value, where) => {
    try {
      return deref(spec, value)
    } catch (err) {
      problems.push(`${where}: ${err.message}`)
      return undefined
    }
  }

  for (const [path, rawItem] of Object.entries(spec.paths ?? {})) {
    const item = resolve(rawItem, `${label}: ${path}`)
    if (!item) continue
    for (const method of METHODS) {
      const op = item[method]
      if (!op) continue
      const where = `${label}: ${method.toUpperCase()} ${path}`
      if (swagger2) {
        const params = [...(item.parameters ?? []), ...(op.parameters ?? [])].map((p) => resolve(p, where))
        const hasBody = params.some((p) => p?.in === 'body' || p?.in === 'formData')
        const consumes = op.consumes ?? spec.consumes ?? []
        if (hasBody && consumes.length === 0) problems.push(`${where} has a request body but no "consumes"`)
      } else if (op.requestBody) {
        const body = resolve(op.requestBody, where)
        if (body && Object.keys(body.content ?? {}).length === 0) {
          problems.push(`${where} has a requestBody without "content"`)
        }
      }
    }
  }
  return problems
}

function main(args) {
  const specs = [...args]
  if (specs.length === 0) {
    for (const name of readdirSync('openapi-specs').sort()) {
      if (name.endsWith('.json')) specs.push(join('openapi-specs', name))
    }
  }

  const problems = specs.flatMap((file) => checkSpec(JSON.parse(readFileSync(file, 'utf8')), file))
  if (problems.length > 0) {
    for (const problem of problems) console.error(problem)
    process.exit(1)
  }
  console.log(`Request media types declared in ${specs.join(', ')}`)
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main(process.argv.slice(2))
