/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createDaytonaError, DaytonaError, errorOptionsFromEnvelope, isJsonMediaType } from './errors/DaytonaError.js'
import type { BulkReadError, BulkReadResult } from './types.js'
import { malformedResponse, optional, record, str } from './toolboxModels.js'
import { deepFrozen } from './frozen.js'
import { nestedDeeperThan } from './jsonDepth.js'

const DAYTONA_FILE_BOUNDARY = 'DAYTONA-FILE-BOUNDARY'
const MULTIPART_BOUNDARY_RE = /\bboundary\s*=\s*(?:"([^"]+)"|([^;]+))/i
const HEADER_DECODER = new TextDecoder('latin1')
const BODY_DECODER = new TextDecoder()
const ENCODER = new TextEncoder()

/**
 * The answer to a bulk download of `paths`: one `file` or `error` part per
 * requested path, keyed (`files`) and named (`errors[].path`) by the path as
 * it was requested. A part for a path that was not requested, a second part
 * for a path, a missing path, a part without a name and data after the
 * closing delimiter are the malformed-response error; a named part of another
 * kind is skipped. An `error` part right after the `file` part of the same
 * path is a failure while that file was sent: the error is reported and the
 * incomplete file is not.
 */
export function parseBulkReadResult(body: Uint8Array, paths: readonly string[], contentType?: string): BulkReadResult {
  const matcher = new BulkReadMatcher(paths)
  const files = new Map<string, Uint8Array>()
  const errors: BulkReadError[] = []
  let previousFile: string | undefined
  for (const part of parseMultipart(body, multipartBoundary(contentType))) {
    const disposition = part.headers['content-disposition'] ?? ''
    const params = disposition === '' ? new Map<string, string>() : contentDispositionParams(disposition)
    const name = params.get('name') ?? ''
    if (name === '') {
      // No version of the response has one: file content cut the part short.
      throw bulkDownloadMismatch('a part without a name')
    }
    if (name === 'file') {
      const path = contentDispositionFilename(params)
      if (path === undefined) {
        throw createDaytonaError('multipart file part missing filename', 400, 'BAD_REQUEST', 'SDK')
      }
      previousFile = matcher.take(path)
      files.set(previousFile, part.body)
      continue
    }
    if (name === 'error') {
      const entry = bulkReadErrorFromPart(part.body)
      let requested: string
      if (previousFile !== undefined && BulkReadMatcher.names(entry.path, previousFile)) {
        files.delete(previousFile)
        requested = previousFile
      } else {
        requested = matcher.take(entry.path)
      }
      errors.push({ ...entry, path: requested })
    }
    previousFile = undefined
  }
  matcher.finish()
  const record: Record<string, Uint8Array> = {}
  for (const [path, data] of files) {
    // An own data property even for a file named `__proto__` (plain
    // assignment would set the object's prototype instead).
    Object.defineProperty(record, path, { value: data, enumerable: true, writable: true, configurable: true })
  }
  return deepFrozen({ files: record, errors })
}

function bulkDownloadMismatch(problem: string): DaytonaError {
  return createDaytonaError(`bulk download response has ${problem}`, 400, 'BAD_REQUEST', 'SDK')
}

/**
 * Pairs each part of a bulk download response with one requested path. A part
 * names its path as requested, or, from a Windows sandbox, with every `/`
 * written as a backslash.
 */
class BulkReadMatcher {
  private readonly unanswered: Set<string>
  private readonly windows = new Map<string, string[]>()
  private readonly known: Set<string>

  constructor(paths: readonly string[]) {
    this.unanswered = new Set(paths)
    for (const path of this.unanswered) {
      const spelling = path.replaceAll('/', '\\')
      if (spelling !== path) {
        const list = this.windows.get(spelling)
        if (list === undefined) this.windows.set(spelling, [path])
        else list.push(path)
      }
    }
    this.known = new Set([...this.unanswered, ...this.windows.keys()])
  }

  static names(spelling: string, requested: string): boolean {
    return spelling === requested || spelling === requested.replaceAll('/', '\\')
  }

  /** The requested path `spelling` answers, marked answered. */
  take(spelling: string): string {
    for (const path of [spelling, ...(this.windows.get(spelling) ?? [])]) {
      if (this.unanswered.delete(path)) return path
    }
    if (this.known.has(spelling)) {
      throw bulkDownloadMismatch(`a second part for ${spelling}`)
    }
    throw bulkDownloadMismatch(`a part for ${spelling}, which was not requested`)
  }

  finish(): void {
    for (const path of this.unanswered) {
      throw bulkDownloadMismatch(`no part for ${path}`)
    }
  }
}

function multipartBoundary(contentType?: string): string {
  const match = contentType?.match(MULTIPART_BOUNDARY_RE)
  return match?.[1]?.trim() || match?.[2]?.trim() || DAYTONA_FILE_BOUNDARY
}

export function toUint8Array(value: ArrayBuffer | Uint8Array): Uint8Array {
  return value instanceof Uint8Array ? value : new Uint8Array(value)
}

export function copyArrayBuffer(value: Uint8Array): ArrayBuffer {
  const copy = new Uint8Array(value.byteLength)
  copy.set(value)
  return copy.buffer
}

function parseMultipart(body: Uint8Array, boundary: string): ReadonlyArray<{ readonly headers: Record<string, string>; readonly body: Uint8Array }> {
  const marker = asciiBytes(`--${boundary}`)
  if (!startsWithBytes(body, marker, 0)) {
    throw createDaytonaError('invalid multipart response boundary', 400, 'BAD_REQUEST', 'SDK')
  }
  const parts: Array<{ readonly headers: Record<string, string>; readonly body: Uint8Array }> = []
  let position = marker.length
  while (position < body.length) {
    if (startsWithBytes(body, asciiBytes('--'), position)) {
      let rest = position + 2
      while (body[rest] === 0x20 || body[rest] === 0x09) rest += 1
      if (rest !== body.length && !(rest + 2 === body.length && startsWithBytes(body, asciiBytes('\r\n'), rest))) {
        throw bulkDownloadMismatch('data after the closing delimiter')
      }
      return parts
    }
    if (!startsWithBytes(body, asciiBytes('\r\n'), position)) {
      throw createDaytonaError('invalid multipart response delimiter', 400, 'BAD_REQUEST', 'SDK')
    }
    const headerStart = position + 2
    const headerEnd = indexOfBytes(body, asciiBytes('\r\n\r\n'), headerStart)
    if (headerEnd < 0) {
      throw createDaytonaError('invalid multipart response headers', 400, 'BAD_REQUEST', 'SDK')
    }
    const headers = parseMultipartHeaders(body.slice(headerStart, headerEnd))
    const bodyStart = headerEnd + 4
    const nextBoundary = indexOfDelimiter(body, marker, bodyStart)
    if (nextBoundary < 0) {
      throw createDaytonaError('unterminated multipart response', 400, 'BAD_REQUEST', 'SDK')
    }
    parts.push({ headers, body: body.slice(bodyStart, nextBoundary) })
    position = nextBoundary + 2 + marker.length
  }
  throw createDaytonaError('unterminated multipart response', 400, 'BAD_REQUEST', 'SDK')
}

function parseMultipartHeaders(rawHeaders: Uint8Array): Record<string, string> {
  // No prototype: a part header named `__proto__` is an ordinary entry.
  const headers = Object.create(null) as Record<string, string>
  for (const line of HEADER_DECODER.decode(rawHeaders).split('\r\n')) {
    if (line === '') {
      continue
    }
    const separator = line.indexOf(':')
    if (separator < 0) {
      // As in Go's reader: a delimiter line inside file content is followed by content, not headers.
      throw createDaytonaError('invalid multipart response headers', 400, 'BAD_REQUEST', 'SDK')
    }
    headers[line.slice(0, separator).trim().toLowerCase()] = line.slice(separator + 1).trim()
  }
  return headers
}

const MIME_TSPECIALS = '()<>@,;:\\"/[]?='
const MIME_SPACE = /^[ \t\r\n\v\f]+/

function invalidDisposition(): DaytonaError {
  return createDaytonaError('invalid multipart content disposition', 400, 'BAD_REQUEST', 'SDK')
}

function trimMimeSpace(text: string): string {
  return text.replace(MIME_SPACE, '')
}

/** A leading RFC 2045 token and the rest, as Go's `mime` package reads it. */
function mimeToken(text: string): readonly [string, string] {
  let end = 0
  while (end < text.length && text[end]! > ' ' && text[end]! < '\x7f' && !MIME_TSPECIALS.includes(text[end]!)) end += 1
  return [text.slice(0, end), text.slice(end)]
}

/** A token or quoted-string parameter value and the rest; `undefined` when malformed. */
function mimeValue(text: string): readonly [string, string] | undefined {
  if (!text.startsWith('"')) {
    const [token, rest] = mimeToken(text)
    return token === '' ? undefined : [token, rest]
  }
  let value = ''
  for (let index = 1; index < text.length; index += 1) {
    const char = text[index]!
    if (char === '"') return [value, text.slice(index + 1)]
    // A backslash escapes only a tspecial; before anything else it is a literal backslash.
    if (char === '\\' && index + 1 < text.length && MIME_TSPECIALS.includes(text[index + 1]!)) {
      value += text[index + 1]
      index += 1
      continue
    }
    if (char === '\r' || char === '\n') return undefined
    value += char
  }
  return undefined
}

/**
 * The parameters of a Content-Disposition header (lower-case names), read as
 * Go's `mime.ParseMediaType` reads them; `filename*` is kept raw.
 */
function contentDispositionParams(header: string): Map<string, string> {
  const semicolon = header.indexOf(';')
  const base = semicolon < 0 ? header : header.slice(0, semicolon)
  let [disposition, rest] = mimeToken(trimMimeSpace(base).replace(/[ \t\r\n\v\f]+$/, ''))
  if (rest.startsWith('/')) {
    const [subtype, after] = mimeToken(rest.slice(1))
    rest = subtype === '' ? '/' : after
  }
  if (disposition === '' || rest !== '') throw invalidDisposition()
  const params = new Map<string, string>()
  let text = header.slice(base.length)
  while (trimMimeSpace(text) !== '') {
    text = trimMimeSpace(text)
    if (!text.startsWith(';')) throw invalidDisposition()
    text = trimMimeSpace(text.slice(1))
    if (text === '') break
    const [name, afterName] = mimeToken(text)
    text = trimMimeSpace(afterName)
    if (name === '' || !text.startsWith('=')) throw invalidDisposition()
    const parsed = mimeValue(trimMimeSpace(text.slice(1)))
    if (parsed === undefined) throw invalidDisposition()
    const [value, afterValue] = parsed
    text = afterValue
    const key = name.toLowerCase()
    const existing = params.get(key)
    if (existing !== undefined && existing !== value) throw invalidDisposition()
    params.set(key, value)
  }
  return params
}

function contentDispositionFilename(params: ReadonlyMap<string, string>): string | undefined {
  const raw = params.get('filename*')
  if (raw === undefined) return params.get('filename')
  if (!raw.toLowerCase().startsWith("utf-8''")) {
    throw malformedResponse('bulk download file part: filename* must use UTF-8')
  }
  try {
    return decodeURIComponent(raw.slice("utf-8''".length))
  } catch {
    // Bad percent-encoding or invalid UTF-8: malformed, as in the Python and Go SDKs.
    throw malformedResponse('bulk download file part: filename* is not valid percent-encoded UTF-8')
  }
}

const ERROR_PART = 'bulk download error part'

/** One error part: a JSON object with string `path` and `message` (`code` / `source` strings when present). */
function bulkReadErrorFromPart(body: Uint8Array): BulkReadError {
  let parsed: unknown
  try {
    // Fatal: invalid UTF-8 is malformed, never replaced by U+FFFD (as in Python).
    // ignoreBOM keeps a leading byte-order mark, so JSON.parse refuses it (as Python does).
    parsed = JSON.parse(new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(body))
  } catch {
    throw malformedResponse(`${ERROR_PART}: the data is not JSON`)
  }
  if (nestedDeeperThan(parsed)) throw malformedResponse(`${ERROR_PART}: the JSON is nested too deeply`)
  const payload = record(parsed, ERROR_PART)
  const path = str(payload, 'path', ERROR_PART)
  const message = str(payload, 'message', ERROR_PART)
  const code = optional(payload, 'code', str, ERROR_PART)
  const source = optional(payload, 'source', str, ERROR_PART)
  return {
    path,
    message,
    ...(code === undefined ? {} : { code }),
    ...(source === undefined ? {} : { source }),
  }
}

function asciiBytes(value: string): Uint8Array {
  return ENCODER.encode(value)
}

function startsWithBytes(haystack: Uint8Array, needle: Uint8Array, position: number): boolean {
  if (position + needle.length > haystack.length) {
    return false
  }
  for (let index = 0; index < needle.length; index += 1) {
    if (haystack[position + index] !== needle[index]) {
      return false
    }
  }
  return true
}

// A part body may legitimately contain "\r\n--<boundary>" followed by ordinary
// data. RFC 2046 only recognises the delimiter when it is followed by CRLF
// (next part) or "--" (close); anything else is payload and the scan continues.
function indexOfDelimiter(body: Uint8Array, marker: Uint8Array, start: number): number {
  const delimiter = new Uint8Array(2 + marker.length)
  delimiter.set(asciiBytes('\r\n'), 0)
  delimiter.set(marker, 2)
  let candidate = indexOfBytes(body, delimiter, start)
  while (candidate >= 0) {
    const after = candidate + delimiter.length
    if (startsWithBytes(body, asciiBytes('\r\n'), after) || startsWithBytes(body, asciiBytes('--'), after)) {
      return candidate
    }
    candidate = indexOfBytes(body, delimiter, candidate + 1)
  }
  return -1
}

function indexOfBytes(haystack: Uint8Array, needle: Uint8Array, start: number): number {
  if (needle.length === 0) {
    return start
  }
  for (let index = start; index <= haystack.length - needle.length; index += 1) {
    if (startsWithBytes(haystack, needle, index)) {
      return index
    }
  }
  return -1
}

export function bulkReadHttpError(status: number, body: Uint8Array, contentType: string | undefined): DaytonaError {
  const text = BODY_DECODER.decode(body)
  let envelope: Record<string, unknown> | undefined
  // Only a body declared as application/json carries a code.
  if (isJsonMediaType(contentType)) {
    try {
      const parsed: unknown = JSON.parse(text)
      if (parsed && typeof parsed === 'object') envelope = parsed as Record<string, unknown>
    } catch {
      envelope = undefined
    }
  }
  const message = typeof envelope?.message === 'string' ? envelope.message : text || `bulk download failed with status ${status}`
  const code = typeof envelope?.code === 'string' ? envelope.code : undefined
  const source = typeof envelope?.source === 'string' ? envelope.source : undefined
  return createDaytonaError(message, status, code, source, errorOptionsFromEnvelope(envelope))
}
