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
// lookup options: requireUntraced('…', options). Calls are found in code only
// (not in comments, strings or regular expressions), and the function's own
// declaration is not one.
const UNTRACED_CALL = /(?<!function\s+)(?<![\w$])requireUntraced\s*\(/g
const UNTRACED_LITERAL = /requireUntraced\s*\(\s*(['"])([^'"\n]+)\1\s*[,)]/y

// Keywords after which a `/` starts a regular expression, not a division.
const REGEX_AFTER_WORD = new Set(['return', 'typeof', 'instanceof', 'in', 'of', 'new', 'delete', 'void', 'throw', 'case', 'do', 'else', 'yield', 'await'])

/**
 * Blanks `source` to the same length in UTF-16 code units (the unit of every
 * index and match offset here): `stripped` replaces comments with
 * spaces; `code` also blanks the contents of strings, template text and
 * regular expressions, so only code is left where it was. Line breaks are kept.
 */
export function lexSource(source) {
  const stripped = source.split('')
  const code = source.split('')
  const blank = (array, from, to) => {
    for (let index = from; index < to; index++) if (array[index] !== '\n') array[index] = ' '
  }
  // Brace depth of each `${` the scan is inside, innermost last.
  const templates = []
  let last = '' // the last significant code token: a punctuator character or a word
  let index = 0
  const length = source.length

  const skipString = (quote) => {
    let end = index + 1
    while (end < length && source[end] !== quote && source[end] !== '\n') end += source[end] === '\\' ? 2 : 1
    blank(code, index + 1, Math.min(end, length))
    index = end + 1
    last = 'literal'
  }
  // Template text from `index` (just after a backtick or a closing `}`) to the
  // closing backtick or the next `${`.
  const skipTemplateText = () => {
    let end = index
    while (end < length && source[end] !== '`' && !(source[end] === '$' && source[end + 1] === '{')) {
      end += source[end] === '\\' ? 2 : 1
    }
    blank(code, index, Math.min(end, length))
    if (source[end] === '`') {
      index = end + 1
      last = 'literal'
    } else {
      templates.push(0)
      index = end + 2
      last = '{'
    }
  }
  const regexAllowed = () => last === '' || REGEX_AFTER_WORD.has(last) || (last.length === 1 && /[(,=:[!&|?{};+\-*%<>~^]/.test(last))

  while (index < length) {
    const char = source[index]
    const next = source[index + 1]
    if (char === '/' && next === '/') {
      let end = source.indexOf('\n', index)
      if (end === -1) end = length
      blank(stripped, index, end)
      blank(code, index, end)
      index = end
    } else if (char === '/' && next === '*') {
      let end = source.indexOf('*/', index + 2)
      end = end === -1 ? length : end + 2
      blank(stripped, index, end)
      blank(code, index, end)
      index = end
    } else if (char === '"' || char === "'") {
      skipString(char)
    } else if (char === '`') {
      index += 1
      skipTemplateText()
    } else if (char === '/' && regexAllowed()) {
      let end = index + 1
      let inClass = false
      while (end < length && source[end] !== '\n' && (inClass || source[end] !== '/')) {
        if (source[end] === '\\') end += 1
        else if (source[end] === '[') inClass = true
        else if (source[end] === ']') inClass = false
        end += 1
      }
      blank(code, index + 1, Math.min(end, length))
      index = end + 1
      while (index < length && /[a-z]/i.test(source[index])) index += 1
      last = 'literal'
    } else if (char === '{') {
      if (templates.length > 0) templates[templates.length - 1] += 1
      last = char
      index += 1
    } else if (char === '}') {
      if (templates.length > 0 && templates[templates.length - 1] === 0) {
        templates.pop()
        index += 1
        skipTemplateText()
      } else {
        if (templates.length > 0) templates[templates.length - 1] -= 1
        last = char
        index += 1
      }
    } else if (/[\w$]/.test(char)) {
      let end = index + 1
      while (end < length && /[\w$]/.test(source[end])) end += 1
      last = source.slice(index, end)
      index = end
    } else {
      if (!/\s/.test(char)) last = char
      index += 1
    }
  }
  return { stripped: stripped.join(''), code: code.join('') }
}

/**
 * The specifiers `source` imports, requires or loads through requireUntraced,
 * as written (relative and built-in ones included).
 *
 * @throws {Error} When a requireUntraced call does not name its package as a
 * string literal: the scan could not see that package, and the published
 * manifest would silently miss it.
 */
export function sourceSpecifiers(source, file = '<source>') {
  const specifiers = []
  for (const pattern of IMPORT_PATTERNS) {
    for (const match of source.matchAll(pattern)) if (match[1]) specifiers.push(match[1])
  }
  const { stripped, code } = lexSource(source)
  let calls = 0
  let read = 0
  for (const call of code.matchAll(UNTRACED_CALL)) {
    calls += 1
    UNTRACED_LITERAL.lastIndex = call.index
    const literal = UNTRACED_LITERAL.exec(stripped)
    if (literal) {
      read += 1
      specifiers.push(literal[2])
    }
  }
  if (calls !== read) {
    throw new Error(
      `${file} calls requireUntraced ${calls} time(s), but only ${read} name a package as a string literal; ` +
        'update the dependency scan',
    )
  }
  return specifiers
}
