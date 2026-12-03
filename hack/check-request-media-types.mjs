#!/usr/bin/env node
// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0
//
// Fails when an operation in a vendored OpenAPI spec takes a request body but
// declares no request media type. Generated clients then send the body without
// a Content-Type, and the Java client refuses to serialize it at all.
//
// Usage: node hack/check-request-media-types.mjs [spec ...]
// Defaults to every spec under openapi-specs/. Prints a summary line on success
// and exits 1 when there is nothing to check.

import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

import { checkSpec } from './request-media-types.mjs'

const SPEC_DIR = 'openapi-specs'

const specs = process.argv.slice(2)
if (specs.length === 0 && existsSync(SPEC_DIR)) {
  for (const name of readdirSync(SPEC_DIR).sort()) {
    if (name.endsWith('.json')) specs.push(join(SPEC_DIR, name))
  }
}
if (specs.length === 0) {
  console.error(`No OpenAPI specs to check (none given and no *.json in ${SPEC_DIR}/)`)
  process.exit(1)
}

const problems = specs.flatMap((file) => checkSpec(JSON.parse(readFileSync(file, 'utf8')), file))
if (problems.length > 0) {
  for (const problem of problems) console.error(problem)
  process.exit(1)
}
console.log(`Request media types declared in ${specs.join(', ')}`)
