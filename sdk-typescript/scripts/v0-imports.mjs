/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// The package specifiers one v0 source file loads at run time, for the
// dependency set bundle-v0.mjs merges into package.json. Tested by
// scripts/v0-imports.test.mjs.

const IMPORT_PATTERNS = [
  /\bimport\s+(?!type\b)(?:[^'"]*?\s+from\s+)?['"]([^'"]+)['"]/g,
  /\bexport\s+(?!type\b)[^'"]*?\s+from\s+['"]([^'"]+)['"]/g,
  /\brequire\(\s*['"]([^'"]+)['"]\s*\)/g,
  /\bimport\(\s*['"]([^'"]+)['"]\s*\)/g,
]

// v0 (from 0.234.1) loads the OpenTelemetry SDK through requireUntraced('…'),
// which no import form above matches; from 0.241.0 the call also takes the
// lookup options: requireUntraced('…', options).
const UNTRACED_LITERAL = /\brequireUntraced\(\s*['"]([^'"]+)['"]\s*[,)]/g
// Every call, but not the function's own declaration.
const UNTRACED_CALL = /(?<!function\s+)\brequireUntraced\(/g

/**
 * The specifiers `source` imports, requires or loads through requireUntraced,
 * as written (relative and built-in ones included).
 *
 * @throws {Error} When a requireUntraced call does not name its package as a
 * string literal: the scan could not see that package, and the published
 * manifest would silently miss it.
 */
export function sourceSpecifiers(source, file = '<source>') {
  const calls = [...source.matchAll(UNTRACED_CALL)].length
  const read = [...source.matchAll(UNTRACED_LITERAL)].length
  if (calls !== read) {
    throw new Error(
      `${file} calls requireUntraced ${calls} time(s), but only ${read} name a package as a string literal; ` +
        'update the dependency scan',
    )
  }
  const specifiers = []
  for (const pattern of [...IMPORT_PATTERNS, UNTRACED_LITERAL]) {
    for (const match of source.matchAll(pattern)) if (match[1]) specifiers.push(match[1])
  }
  return specifiers
}
