#!/usr/bin/env node
// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0
//
// Fails when an operation in a vendored OpenAPI spec takes a request body but
// declares no request media type. Generated clients then send the body without
// a Content-Type, and the Java client refuses to serialize it at all.
//
// Usage: node hack/check-request-media-types.mjs [spec ...]
// Defaults to every spec under openapi-specs/.

import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

const specs = process.argv.slice(2)
if (specs.length === 0) {
  for (const name of readdirSync('openapi-specs').sort()) {
    if (name.endsWith('.json')) specs.push(join('openapi-specs', name))
  }
}

const METHODS = ['get', 'put', 'post', 'delete', 'options', 'head', 'patch']
const problems = []

for (const file of specs) {
  const spec = JSON.parse(readFileSync(file, 'utf8'))
  const swagger2 = typeof spec.swagger === 'string'
  for (const [path, item] of Object.entries(spec.paths ?? {})) {
    for (const method of METHODS) {
      const op = item?.[method]
      if (!op) continue
      const where = `${file}: ${method.toUpperCase()} ${path}`
      if (swagger2) {
        const params = [...(item.parameters ?? []), ...(op.parameters ?? [])]
        const hasBody = params.some((p) => p.in === 'body' || p.in === 'formData')
        const consumes = op.consumes ?? spec.consumes ?? []
        if (hasBody && consumes.length === 0) problems.push(`${where} has a request body but no "consumes"`)
      } else if (op.requestBody && Object.keys(op.requestBody.content ?? {}).length === 0) {
        problems.push(`${where} has a requestBody without "content"`)
      }
    }
  }
}

if (problems.length > 0) {
  for (const problem of problems) console.error(problem)
  process.exit(1)
}
console.log(`Request media types declared in ${specs.join(', ')}`)
