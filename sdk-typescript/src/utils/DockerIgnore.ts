/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * Filtering of Docker build contexts with `.dockerignore` rules.
 *
 * Matching follows Docker's own rules (moby/patternmatcher and the BuildKit context walker), not
 * `.gitignore` rules: every pattern is anchored at the context root, `*` and `?` never cross a `/`,
 * `**` spans any number of directories, a later `!` rule re-includes what an earlier rule excluded,
 * and a rule that matches a directory excludes everything below it. A pattern Docker rejects fails
 * the upload instead of being skipped.
 *
 * Docker turns a pattern into a Go regexp, and some regexp syntax reaches it unescaped: brackets,
 * escapes, `|`, `{n,m}` and `^`. That is translated to the JavaScript equivalent. Unicode classes
 * (`\p`) are not supported, so a pattern using one fails the upload.
 *
 * @module DockerIgnore
 */

import type * as NodeFs from 'fs'
import * as pathe from 'pathe'
import { DaytonaInvalidArgumentError } from '../errors/DaytonaError'

/** The `fs` functions the build context filter uses. */
export type DockerIgnoreFs = Pick<
  typeof NodeFs,
  'existsSync' | 'statSync' | 'lstatSync' | 'readFileSync' | 'readdirSync' | 'readlinkSync' | 'realpathSync'
>

// Regexp metacharacters Docker escapes so that they match literally. Its escape table is meant to
// cover "{", "|" and "}" too but overflows for them, so those reach the regexp unescaped.
const LITERAL_REGEX_CHARS = new Set(['.', '+', '(', ')', '$'])
// A Go regexp repetition; any other "{" is a literal.
const REPEAT = /^\{([0-9]+)(,([0-9]*))?\}/
// Go's limit on repetition counts.
const MAX_REPEAT = 1000
// Characters that make a pattern more than a plain path prefix.
const WILDCARD_CHARS = /[*[\]?^\\]/
// Escapes that mean a character class in Go's regexp.
const PERL_CLASS_ESCAPES = new Set(['d', 'D', 's', 'S', 'w', 'W'])
// Go's \s, which is narrower than JavaScript's.
const GO_SPACE = '\\t\\n\\f\\r '
// POSIX classes Go's regexp accepts in brackets, as JavaScript class ranges.
const POSIX_CLASSES: Record<string, string> = {
  alnum: '0-9A-Za-z',
  alpha: 'A-Za-z',
  ascii: '\\x00-\\x7f',
  blank: '\\t ',
  cntrl: '\\x00-\\x1f\\x7f',
  digit: '0-9',
  graph: '!-~',
  lower: 'a-z',
  print: ' -~',
  punct: '!-\\/:-@\\[-`{-~',
  space: '\\t\\n\\v\\f\\r ',
  upper: 'A-Z',
  word: '0-9A-Za-z_',
  xdigit: '0-9A-Fa-f',
}
const CONTROL_ESCAPES: Record<string, string> = { a: '\x07', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v' }
// Go's assertions, as JavaScript spells them without the multiline flag.
const ASSERTION_ESCAPES: Record<string, string> = { A: '^', b: '\\b', B: '\\B', z: '$' }
const HEX_DIGITS = /^[0-9a-fA-F]+$/
const OCTAL_DIGITS = new Set(['0', '1', '2', '3', '4', '5', '6', '7'])
// Go's unicode.IsSpace, which strings.TrimSpace strips.
const SPACE = '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000'
const TRIM_SPACE = new RegExp(`^[${SPACE}]+|[${SPACE}]+$`, 'gu')

class PatternError extends Error {}

type MatchType = 'exact' | 'prefix' | 'suffix' | 'regex'

interface Pattern {
  readonly cleaned: string
  readonly exclusion: boolean
  readonly matchType: MatchType
  readonly regex?: RegExp
}

function matchPattern(pattern: Pattern, path: string): boolean {
  switch (pattern.matchType) {
    case 'exact':
      return path === pattern.cleaned
    case 'prefix':
      return path.startsWith(pattern.cleaned.slice(0, -2))
    case 'suffix': {
      const suffix = pattern.cleaned.slice(2)
      return path.endsWith(suffix) || (suffix.startsWith('/') && path === suffix.slice(1))
    }
    case 'regex':
      // Like Go's MatchString, the regexp may match anywhere; its own anchors decide.
      return pattern.regex?.test(path) ?? false
  }
}

function withoutTrailingGlob(pattern: Pattern): string {
  let text = pattern.cleaned
  if (text.endsWith('/**')) text = text.slice(0, -3)
  if (text.endsWith('/*')) text = text.slice(0, -2)
  return text
}

function trimSpace(text: string): string {
  return text.replace(TRIM_SPACE, '')
}

/** Lexically clean a pattern the way Go's `filepath.Clean` does. */
function clean(path: string): string {
  if (path === '') return '.'
  const rooted = path.startsWith('/')
  const parts: string[] = []
  for (const part of path.split('/')) {
    if (part === '' || part === '.') continue
    if (part === '..') {
      if (parts.length > 0 && parts[parts.length - 1] !== '..') parts.pop()
      else if (!rooted) parts.push(part)
      continue
    }
    parts.push(part)
  }
  const cleaned = (rooted ? '/' : '') + parts.join('/')
  return cleaned || (rooted ? '/' : '.')
}

/** Split a pattern at unbracketed stars, as Go's `filepath.Match` scans it. */
function* globChunks(pattern: readonly string[]): Generator<readonly string[]> {
  let rest = pattern
  while (rest.length > 0) {
    let start = 0
    while (start < rest.length && rest[start] === '*') start++
    rest = rest.slice(start)
    let inRange = false
    let index = 0
    while (index < rest.length) {
      const char = rest[index]
      if (char === '\\') {
        if (index + 1 < rest.length) index++
      } else if (char === '[') {
        inRange = true
      } else if (char === ']') {
        inRange = false
      } else if (char === '*' && !inRange) {
        break
      }
      index++
    }
    yield rest.slice(0, index)
    rest = rest.slice(index)
  }
}

/** Step over one bracket expression character the way Go's `filepath.Match` reads it. */
function skipGlobClassChar(chunk: readonly string[], index: number): number {
  if (index >= chunk.length || chunk[index] === '-' || chunk[index] === ']') {
    throw new PatternError('syntax error in pattern')
  }
  if (chunk[index] === '\\') {
    index++
    if (index >= chunk.length) throw new PatternError('syntax error in pattern')
  }
  index++
  if (index >= chunk.length) throw new PatternError('syntax error in pattern')
  return index
}

/** Reject a pattern that Go's `filepath.Match` reports as malformed, as Docker does. */
function checkGlobSyntax(pattern: readonly string[]): void {
  for (const chunk of globChunks(pattern)) {
    let index = 0
    while (index < chunk.length) {
      const char = chunk[index]
      index++
      if (char === '[') {
        if (index < chunk.length && chunk[index] === '^') index++
        let ranges = 0
        while (!(index < chunk.length && chunk[index] === ']' && ranges > 0)) {
          index = skipGlobClassChar(chunk, index)
          if (chunk[index] === '-') index = skipGlobClassChar(chunk, index + 1)
          ranges++
        }
        index++
      } else if (char === '\\') {
        if (index >= chunk.length) throw new PatternError('syntax error in pattern')
        index++
      }
    }
  }
}

function escapeLiteral(char: string): string {
  return /[\^$\\.*+?()[\]{}|/]/.test(char) ? `\\${char}` : char
}

function escapeClassChar(char: string): string {
  return /[\\\]^[-]/.test(char) ? `\\${char}` : char
}

function indexOf(regex: readonly string[], search: string, from: number): number {
  for (let index = from; index + search.length <= regex.length; index++) {
    if (regex.slice(index, index + search.length).join('') === search) return index
  }
  return -1
}

/**
 * Read the character a Go regexp escape at `regex[index]` stands for. Returns `undefined` for an
 * escape that is not a single character, such as a class or assertion.
 */
function escapedChar(regex: readonly string[], index: number): readonly [string, number] | undefined {
  if (index + 1 >= regex.length) throw new PatternError('trailing backslash')
  const char = regex[index + 1]
  if (char in CONTROL_ESCAPES) return [CONTROL_ESCAPES[char], index + 2]
  if (char === 'x') {
    if (regex[index + 2] === '{') {
      const end = indexOf(regex, '}', index + 3)
      const digits = end === -1 ? '' : regex.slice(index + 3, end).join('')
      if (!HEX_DIGITS.test(digits) || parseInt(digits, 16) > 0x10ffff) throw new PatternError('invalid escape \\x{...}')
      return [String.fromCodePoint(parseInt(digits, 16)), end + 1]
    }
    const digits = regex.slice(index + 2, index + 4).join('')
    if (digits.length !== 2 || !HEX_DIGITS.test(digits)) throw new PatternError('invalid escape \\x')
    return [String.fromCodePoint(parseInt(digits, 16)), index + 4]
  }
  if (OCTAL_DIGITS.has(char)) {
    // A single non-zero digit would be a backreference, which Go does not support.
    let end = index + 2
    while (end < index + 4 && end < regex.length && OCTAL_DIGITS.has(regex[end])) end++
    if (char !== '0' && end === index + 2) throw new PatternError(`invalid escape \\${char}`)
    return [String.fromCodePoint(parseInt(regex.slice(index + 1, end).join(''), 8)), end]
  }
  if (/^[0-9A-Za-z]$/.test(char)) return undefined
  if ((char.codePointAt(0) ?? 0) > 0x7f) throw new PatternError(`invalid escape \\${char}`)
  return [char, index + 2]
}

/** Read one literal character of a Go regexp class as a JavaScript class fragment. */
function regexClassChar(regex: readonly string[], index: number): readonly [string, number, number] {
  if (regex[index] !== '\\') return [escapeClassChar(regex[index]), regex[index].codePointAt(0) ?? 0, index + 1]
  const escaped = escapedChar(regex, index)
  if (escaped === undefined) throw new PatternError(`unsupported escape \\${regex[index + 1]} in a character class`)
  const [char, next] = escaped
  return [escapeClassChar(char), char.codePointAt(0) ?? 0, next]
}

/**
 * A class holding `body` plus the complement of each set in `complements` (Go's `\S` and
 * `[:^name:]`), negated when `negated` is set. A JavaScript class cannot hold a negated set, so a
 * class with complements becomes an alternation, or a lookahead when negated.
 */
function classUnion(body: string, complements: readonly string[], negated: boolean): string {
  if (complements.length === 0) return `[${negated ? '^' : ''}${body}]`
  if (!body && complements.length === 1) return negated ? `[${complements[0]}]` : `[^${complements[0]}]`
  if (!negated) return `(?:${[...(body ? [`[${body}]`] : []), ...complements.map((set) => `[^${set}]`)].join('|')})`
  // Outside body and inside every complemented set
  return `(?:${body ? `(?![${body}])` : ''}${complements.map((set) => `(?=[${set}])`).join('')}[\\s\\S])`
}

/** Translate a Go regexp bracket expression starting after its `[`. */
function translateRegexClass(regex: readonly string[], start: number): readonly [string, number] {
  let index = start
  let translated = ''
  const negated = regex[index] === '^'
  if (negated) index++
  const complements: string[] = []
  let first = true
  for (;;) {
    if (index >= regex.length) throw new PatternError('missing closing ]')
    if (regex[index] === ']' && !first) return [classUnion(translated, complements, negated), index + 1]
    first = false
    if (regex[index] === '[' && regex[index + 1] === ':') {
      const end = indexOf(regex, ':]', index + 2)
      if (end !== -1) {
        const name = regex.slice(index + 2, end).join('')
        const complemented = name.startsWith('^')
        const className = complemented ? name.slice(1) : name
        const set = Object.prototype.hasOwnProperty.call(POSIX_CLASSES, className)
          ? POSIX_CLASSES[className]
          : undefined
        if (set === undefined) throw new PatternError(`unsupported character class [:${name}:]`)
        if (complemented) complements.push(set)
        else translated += set
        index = end + 2
        continue
      }
    }
    if (regex[index] === '\\' && PERL_CLASS_ESCAPES.has(regex[index + 1])) {
      if (regex[index + 1] === 'S') complements.push(GO_SPACE)
      else translated += regex[index + 1] === 's' ? GO_SPACE : `\\${regex[index + 1]}`
      index += 2
      continue
    }
    const [lowFragment, low, afterLow] = regexClassChar(regex, index)
    index = afterLow
    if (index + 1 < regex.length && regex[index] === '-' && regex[index + 1] !== ']') {
      const [highFragment, high, afterHigh] = regexClassChar(regex, index + 1)
      index = afterHigh
      if (high < low) throw new PatternError('invalid character class range')
      translated += `${lowFragment}-${highFragment}`
    } else {
      translated += lowFragment
    }
  }
}

/** Translate a Go regexp escape outside a character class. */
function translateEscape(regex: readonly string[], index: number): readonly [string, number] {
  const escaped = escapedChar(regex, index)
  if (escaped !== undefined) return [escapeLiteral(escaped[0]), escaped[1]]
  const char = regex[index + 1]
  if (char === 's') return [`[${GO_SPACE}]`, index + 2]
  if (char === 'S') return [`[^${GO_SPACE}]`, index + 2]
  if (PERL_CLASS_ESCAPES.has(char)) return [`\\${char}`, index + 2]
  if (char in ASSERTION_ESCAPES) return [ASSERTION_ESCAPES[char], index + 2]
  if (char === 'Q') {
    // Everything up to \E, or the end, is literal text.
    const end = indexOf(regex, '\\E', index + 2)
    const literal = regex.slice(index + 2, end === -1 ? regex.length : end)
    return [literal.map(escapeLiteral).join(''), end === -1 ? regex.length : end + 2]
  }
  throw new PatternError(`unsupported escape \\${char}`)
}

/** Translate the Go regexp Docker builds for a pattern into the JavaScript equivalent. */
function translateRegex(source: string): string {
  const regex = Array.from(source)
  let translated = ''
  let index = 0
  while (index < regex.length) {
    const char = regex[index]
    if (char === '[') {
      const [fragment, next] = translateRegexClass(regex, index + 1)
      translated += fragment
      index = next
    } else if (char === '\\') {
      const [fragment, next] = translateEscape(regex, index)
      translated += fragment
      index = next
    } else if (char === '{') {
      const repeat = REPEAT.exec(regex.slice(index).join(''))
      if (repeat === null) {
        translated += '\\{'
        index++
        continue
      }
      const low = Number(repeat[1])
      const high = repeat[3] ? Number(repeat[3]) : undefined
      if (low > MAX_REPEAT || (high !== undefined && (high > MAX_REPEAT || high < low))) {
        throw new PatternError(`invalid repeat count ${repeat[0]}`)
      }
      translated += repeat[0]
      index += repeat[0].length
    } else if (char === '}' || char === ']') {
      translated += `\\${char}`
      index++
    } else if (char === '.') {
      // Only Docker's own ".*" reaches here unescaped; Go's "." does not match a newline only.
      translated += '[^\\n]'
      index++
    } else {
      translated += char
      index++
    }
  }
  return translated
}

/** Translate one pattern into a matcher, throwing `PatternError` if Docker would reject it. */
function compile(cleaned: string, exclusion: boolean): Pattern {
  const chars = Array.from(cleaned)
  checkGlobSyntax(chars)
  let regex = '^'
  let matchType: MatchType = 'exact'
  let position = 0
  let index = 0
  while (position < chars.length) {
    const char = chars[position]
    position++
    if (char === '*') {
      if (chars[position] === '*') {
        position++
        // "**/" behaves like "**".
        if (chars[position] === '/') position++
        if (position === chars.length) {
          if (matchType === 'exact') {
            matchType = 'prefix'
          } else {
            regex += '.*'
            matchType = 'regex'
          }
        } else {
          regex += '(.*/)?'
          matchType = 'regex'
        }
        if (index === 0) matchType = 'suffix'
      } else {
        regex += '[^/]*'
        matchType = 'regex'
      }
    } else if (char === '?') {
      regex += '[^/]'
      matchType = 'regex'
    } else if (LITERAL_REGEX_CHARS.has(char)) {
      regex += `\\${char}`
    } else if (char === '\\') {
      if (position < chars.length) {
        regex += `\\${chars[position]}`
        position++
        matchType = 'regex'
      } else {
        regex += '\\'
      }
    } else if (char === '[' || char === ']') {
      regex += char
      matchType = 'regex'
    } else {
      regex += char
    }
    index++
  }

  if (matchType !== 'regex') return { cleaned, exclusion, matchType }
  // Docker's regexp is a Go one. Translate it so that it matches the same paths in JavaScript.
  try {
    return { cleaned, exclusion, matchType, regex: new RegExp(translateRegex(`${regex}$`), 'u') }
  } catch (error) {
    if (error instanceof SyntaxError) throw new PatternError(error.message)
    throw error
  }
}

/**
 * Parse `.dockerignore` content into patterns, in file order.
 *
 * @throws {DaytonaInvalidArgumentError} If a line holds a pattern Docker rejects.
 */
export function parseDockerIgnore(
  content: string,
  source: string,
  windows = typeof process !== 'undefined' && process.platform === 'win32',
): Pattern[] {
  const patterns: Pattern[] = []
  content.split('\n').forEach((rawLine, lineNumber) => {
    let line = rawLine.endsWith('\r') ? rawLine.slice(0, -1) : rawLine
    if (lineNumber === 0 && line.startsWith('\ufeff')) line = line.slice(1)
    if (line.startsWith('#')) return
    line = trimSpace(line)
    if (!line) return
    // On Windows a backslash is a path separator, never an escape.
    if (windows) line = line.split('\\').join('/')
    const exclusion = line.startsWith('!')
    if (exclusion) line = trimSpace(line.slice(1))
    if (line) {
      line = clean(line)
      // A leading slash is redundant: every pattern is relative to the context root.
      if (line.length > 1 && line.startsWith('/')) line = line.slice(1)
    }
    try {
      if (exclusion && !line) throw new PatternError('illegal exclusion pattern: "!"')
      patterns.push(compile(line, exclusion))
    } catch (error) {
      if (!(error instanceof PatternError)) throw error
      throw new DaytonaInvalidArgumentError(
        `${source}:${lineNumber + 1}: invalid pattern ${JSON.stringify(trimSpace(rawLine))}: ${error.message}`,
      )
    }
  })
  return patterns
}

/** The `.dockerignore` rules of one build context. */
export class DockerIgnore {
  private readonly hasExclusions: boolean
  private readonly onlyPrefixExclusions: boolean

  constructor(
    readonly contextRoot: string,
    private readonly patterns: readonly Pattern[],
    private readonly realContextRoot: string = contextRoot,
  ) {
    const exclusions = patterns.filter((pattern) => pattern.exclusion)
    this.hasExclusions = exclusions.length > 0
    this.onlyPrefixExclusions = !exclusions.some((pattern) => WILDCARD_CHARS.test(withoutTrailingGlob(pattern)))
  }

  /**
   * Read the rules at `dockerignorePath`. Returns `undefined` when there is no such file or it has no
   * rules, so that callers keep the unfiltered behaviour for contexts without a `.dockerignore`.
   *
   * @throws {DaytonaInvalidArgumentError} If the file holds a pattern Docker rejects.
   */
  static load(fs: DockerIgnoreFs, dockerignorePath: string | undefined): DockerIgnore | undefined {
    if (!dockerignorePath || !fs.existsSync(dockerignorePath) || !fs.statSync(dockerignorePath).isFile()) {
      return undefined
    }
    const patterns = parseDockerIgnore(fs.readFileSync(dockerignorePath, 'utf8'), dockerignorePath)
    if (patterns.length === 0) return undefined
    const contextRoot = pathe.dirname(pathe.resolve(dockerignorePath))
    return new DockerIgnore(contextRoot, patterns, realPath(fs, contextRoot))
  }

  /**
   * Return `path` relative to the context root, or `undefined` if it lies outside it.
   *
   * Links in the parent directories of `path` are resolved first and the result is taken against
   * the resolved context root, so a path that reaches a file through a linked directory gets the
   * name the file has in the context. The last element is not resolved: a link is named by itself.
   */
  relative(
    path: string,
    fs?: Pick<DockerIgnoreFs, 'realpathSync' | 'lstatSync' | 'statSync' | 'readdirSync'>,
  ): string | undefined {
    const absolute = pathe.resolve(path)
    if (!fs) return relativeTo(absolute, this.contextRoot)
    if (absolute === this.contextRoot) return '.'
    return relativeTo(
      pathe.join(realPath(fs, pathe.dirname(absolute)), pathe.basename(absolute)),
      this.realContextRoot,
      fs,
    )
  }

  /**
   * Every name `path` has in the context: the one `relative` returns with links resolved and the one
   * it is written with. A source is left out when the rules exclude either name, since Docker sends
   * it under neither. Empty when `path` lies outside the context.
   */
  relatives(
    fs: Pick<DockerIgnoreFs, 'realpathSync' | 'lstatSync' | 'statSync' | 'readdirSync'>,
    path: string,
  ): string[] {
    const names = [this.relative(path, fs), relativeTo(pathe.resolve(path), this.contextRoot, fs)]
    return [...new Set(names.filter((name): name is string => name !== undefined))]
  }

  /**
   * Match a context-relative path the way BuildKit does while it walks the context.
   *
   * `parent` holds, per pattern, whether it matched the parent directory (`undefined` for an entry
   * at the context root). Returns whether the path is excluded and the per-pattern results to pass
   * on to its children. A pattern that matched a parent applies to every entry below it, and one
   * skipped at the parent is checked against the entry itself only.
   */
  match(relative: string, parent: readonly boolean[] | undefined): readonly [boolean, readonly boolean[]] {
    let excluded = false
    const results: boolean[] = []
    this.patterns.forEach((pattern, index) => {
      let matched = parent !== undefined && parent[index]
      if (!matched) {
        // An exclusion can only change an excluded path, an inclusion an included one.
        if (pattern.exclusion !== excluded) {
          results.push(false)
          return
        }
        matched = matchPattern(pattern, relative)
      }
      results.push(matched)
      if (matched) excluded = !pattern.exclusion
    })
    return [excluded, results]
  }

  /** Whether a context-relative path is excluded, given the directories above it. */
  excludes(relative: string): boolean {
    // Docker never excludes the context root itself.
    if (relative === '.') return false
    const parts = relative.split('/')
    let parent: readonly boolean[] | undefined
    for (let depth = 1; depth < parts.length; depth++) {
      parent = this.match(parts.slice(0, depth).join('/'), parent)[1]
    }
    return this.match(relative, parent)[0]
  }

  /** Whether a later `!` rule could re-include something inside an excluded directory. */
  mayIncludeBelow(relativeDir: string): boolean {
    if (!this.hasExclusions) return false
    if (!this.onlyPrefixExclusions) return true
    const dirSlash = `${relativeDir}/`
    return this.patterns.some((pattern) => pattern.exclusion && `${withoutTrailingGlob(pattern)}/`.startsWith(dirSlash))
  }
}

type ListingFs = Pick<DockerIgnoreFs, 'lstatSync' | 'statSync' | 'readdirSync' | 'realpathSync'>

function relativeTo(absolute: string, root: string, fs?: ListingFs): string | undefined {
  let relative: string | undefined = pathe.relative(root, absolute)
  if (pathe.isAbsolute(relative) || relative === '..' || relative.startsWith('../')) {
    // On a case-insensitive file system the two can name the same directory in different cases, for
    // example through a link whose target spells the context in another case.
    relative = fs ? relativeBySameFile(fs, absolute, root) : undefined
    if (relative === undefined) return undefined
  }
  if (!relative || relative === '.') return '.'
  return fs ? onDiskRelative(fs, root, relative) : relative
}

// The file ID Windows reports for a file it cannot name by one.
const WINDOWS_NO_FILE_ID = 0xffff_ffff_ffff_ffffn

/**
 * Whether an inode number or Windows file ID names a single file. A file system without them reports
 * 0, and Windows reports all ones for a file whose ID it cannot give.
 */
export function isKnownFileId(fileId: bigint, windows = process.platform === 'win32'): boolean {
  return fileId !== 0n && !(windows && fileId === WINDOWS_NO_FILE_ID)
}

/**
 * Whether two paths are the same file. Their device and inode decide when both name a single file;
 * otherwise the paths are compared with every link resolved, and two entries of which one is a link,
 * compared without following it, are never the same.
 */
function sameFile(fs: ListingFs, first: string, second: string, follow = true): boolean {
  let a, b
  try {
    a = follow ? fs.statSync(first, { bigint: true }) : fs.lstatSync(first, { bigint: true })
    b = follow ? fs.statSync(second, { bigint: true }) : fs.lstatSync(second, { bigint: true })
  } catch {
    return false
  }
  if (!a || !b) return false
  if (isKnownFileId(a.ino) && isKnownFileId(b.ino)) return a.dev === b.dev && a.ino === b.ino
  if (!follow && (a.isSymbolicLink() || b.isSymbolicLink())) return false
  try {
    return canonicalPath(fs, first) === canonicalPath(fs, second)
  } catch {
    return false
  }
}

/**
 * The path with every link resolved, spelled as the file system names it where the platform can say:
 * the native realpath gives the long name, its case and no trailing dot or space on Windows, which the
 * JavaScript one keeps as given. Both sides of a comparison use the same one.
 */
function canonicalPath(fs: Pick<DockerIgnoreFs, 'realpathSync'>, path: string): string {
  const native = (fs.realpathSync as { native?: (path: string) => string }).native
  return pathe.normalize(typeof native === 'function' ? native(path) : fs.realpathSync(path))
}

/** A name as Windows opens it: without trailing dots and spaces. */
function withoutTrailingDotsAndSpaces(name: string): string {
  return name.replace(/[. ]+$/, '')
}

/**
 * Whether the entry `other` may be the one `path` opens, for finding the name a directory lists.
 * Links are compared, not followed. Without usable file IDs on both, two entries whose names differ
 * only in case count as the same: a name that opens an entry but is not listed can only be such an
 * alias. Any other pair is compared as `sameFile` does.
 */
function mayBeSameEntry(fs: ListingFs, path: string, other: string, sameCase: boolean): boolean {
  let a, b
  try {
    a = fs.lstatSync(path, { bigint: true })
    b = fs.lstatSync(other, { bigint: true })
  } catch {
    return false
  }
  if (!a || !b) return false
  if (isKnownFileId(a.ino) && isKnownFileId(b.ino)) return a.dev === b.dev && a.ino === b.ino
  if (sameCase) return true
  // Windows drops trailing dots and spaces when it opens a name; when unsure, take them as the same
  const name = pathe.basename(path)
  if (process.platform === 'win32' && withoutTrailingDotsAndSpaces(name) !== name) {
    if (withoutTrailingDotsAndSpaces(name).toLowerCase() === pathe.basename(other).toLowerCase()) return true
  }
  return sameFile(fs, path, other, false)
}

/**
 * Whether `root`, or a directory that is the same file, is `path` or one of its parents. On a
 * case-insensitive file system the two can spell the same directory in different cases.
 */
export function isWithinBySameFile(fs: ListingFs, path: string, root: string): boolean {
  return relativeBySameFile(fs, path, root) !== undefined
}

/**
 * Find `root` among `absolute` and its parent directories by file identity, and return `absolute`
 * relative to it. `absolute` itself is not followed if it is a link.
 */
function relativeBySameFile(fs: ListingFs, absolute: string, root: string): string | undefined {
  try {
    if (!fs.statSync(root).isDirectory()) return undefined
  } catch {
    return undefined
  }
  let isLink = false
  try {
    isLink = fs.lstatSync(absolute).isSymbolicLink()
  } catch {
    // missing: compared by its parents only
  }
  if (!isLink && sameFile(fs, absolute, root)) return '.'
  for (let directory = pathe.dirname(absolute); ; directory = pathe.dirname(directory)) {
    if (sameFile(fs, directory, root)) return pathe.relative(directory, absolute) || '.'
    if (pathe.dirname(directory) === directory) return undefined
  }
}

/**
 * Spell each element of `relative` as its directory lists it. On a case-insensitive file system a
 * path written in another case opens the same file, and the rules must see the name Docker's walk
 * would. An element that does not exist is left as written.
 */
function onDiskRelative(fs: ListingFs, root: string, relative: string): string {
  const parts = relative.split('/')
  let current = root
  parts.forEach((part, index) => {
    parts[index] = listedName(fs, current, part)
    current = pathe.join(current, parts[index])
  })
  return parts.join('/')
}

/**
 * The name `directory` lists for its entry `name`: `name` itself when it is listed, else the listed
 * entry that is the same file (another case, a Windows short name or another Unicode form), else
 * `name`. Links are compared, not followed.
 */
function listedName(fs: ListingFs, directory: string, name: string): string {
  const path = pathe.join(directory, name)
  try {
    if (!fs.lstatSync(path) || !mayBeAlias(fs, directory, name)) return name
    const entries = fs.readdirSync(directory)
    if (entries.includes(name)) return name
    const folded = name.toLowerCase()
    const ordered = [
      ...entries.filter((e) => e.toLowerCase() === folded),
      ...entries.filter((e) => e.toLowerCase() !== folded),
    ]
    return (
      ordered.find((entry) => mayBeSameEntry(fs, path, pathe.join(directory, entry), entry.toLowerCase() === folded)) ??
      name
    )
  } catch {
    return name
  }
}

/**
 * Whether `name` may open an entry `directory` lists under another name. That needs a
 * case-insensitive file system, a Windows short name (which holds a `~`) or a non-ASCII name; an
 * ASCII name whose other case is not the same entry is the listed name.
 */
function mayBeAlias(fs: ListingFs, directory: string, name: string): boolean {
  // eslint-disable-next-line no-control-regex
  if (/[^\x00-\x7f]|~/.test(name)) return true
  // Windows drops a trailing dot or space when it opens a name.
  if (process.platform === 'win32' && /[. ]$/.test(name)) return true
  const swapped = [...name].map((c) => (c === c.toUpperCase() ? c.toLowerCase() : c.toUpperCase())).join('')
  if (swapped === name) return false
  return mayBeSameEntry(fs, pathe.join(directory, name), pathe.join(directory, swapped), true)
}

function realPath(fs: Pick<DockerIgnoreFs, 'realpathSync'>, path: string): string {
  try {
    return pathe.normalize(fs.realpathSync(path))
  } catch {
    return pathe.resolve(path)
  }
}

/**
 * The context-relative name of an entry and, per pattern, whether it matched the entry's parent
 * directory (`undefined` at the context root).
 */
type View = readonly [string, readonly boolean[] | undefined]

/** An excluded directory that is archived only if something below it is re-included. */
interface PendingDir {
  readonly localPath: string
  readonly archivePath: string
  emitted: boolean
}

function* walk(
  fs: DockerIgnoreFs,
  localPath: string,
  archivePath: string,
  views: readonly View[],
  dockerignore: DockerIgnore,
  pending: readonly PendingDir[],
): Generator<readonly [string, string]> {
  const isDir = fs.lstatSync(localPath).isDirectory()
  // An entry is kept only when the rules keep it under each of its names.
  let excluded = false
  let mayIncludeBelow = true
  const childViews: View[] = []
  for (const [relative, parent] of views) {
    if (relative === '.') {
      childViews.push([relative, undefined])
      continue
    }
    const [viewExcluded, results] = dockerignore.match(relative, parent)
    childViews.push([relative, results])
    if (viewExcluded) {
      excluded = true
      mayIncludeBelow = mayIncludeBelow && dockerignore.mayIncludeBelow(relative)
    }
  }
  if (excluded) {
    if (!isDir || !mayIncludeBelow) return
    pending = [...pending, { localPath, archivePath, emitted: false }]
  } else {
    for (const directory of pending) {
      if (!directory.emitted) {
        directory.emitted = true
        yield [directory.localPath, directory.archivePath]
      }
    }
    pending = []
    yield [localPath, archivePath]
  }

  if (!isDir) return
  // Directory order as read, the same order the tar packer adds a directory's entries in, so an
  // archive that excludes nothing is unchanged.
  for (const name of fs.readdirSync(localPath)) {
    yield* walk(
      fs,
      pathe.join(localPath, name),
      archivePath.endsWith('/') ? `${archivePath}${name}` : `${archivePath}/${name}`,
      childViews.map(([relative, results]): View => [relative === '.' ? name : `${relative}/${name}`, results]),
      dockerignore,
      pending,
    )
  }
}

/**
 * Yield `[local path, archive path]` for every entry of a source that the rules keep, parents
 * before children. Symlinks are kept as links and never followed, and a source outside the context
 * root is not filtered at all. A source reached through a linked directory is matched by the name of
 * what it reaches as well as by its own (see `DockerIgnore.relatives`), and left out when either is
 * excluded, as a directory walk leaves out an excluded entry.
 */
export function* iterContextEntries(
  fs: DockerIgnoreFs,
  sourcePath: string,
  archiveBasePath: string,
  dockerignore: DockerIgnore,
): Generator<readonly [string, string]> {
  const views: View[] = []
  for (const relative of dockerignore.relatives(fs, sourcePath)) {
    let parent: readonly boolean[] | undefined
    if (relative !== '.') {
      // Match the directories above the source as BuildKit's walk from the context root would.
      const parts = relative.split('/')
      for (let depth = 1; depth < parts.length; depth++) {
        const ancestor = parts.slice(0, depth).join('/')
        let excluded: boolean
        ;[excluded, parent] = dockerignore.match(ancestor, parent)
        if (excluded && !dockerignore.mayIncludeBelow(ancestor)) return
      }
    }
    views.push([relative, parent])
  }
  yield* walk(fs, sourcePath, archiveBasePath, views, dockerignore, [])
}
