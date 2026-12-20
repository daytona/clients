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
 * requested path. A part for a path that was not requested, a second part for
 * a path, a missing path, a part without a name and data after the closing
 * delimiter are the malformed-response error; a named part of another kind is
 * skipped. An `error` part right after the
 * `file` part of the same path is a failure while that file was sent: the
 * error is reported and the incomplete file is not.
 */
export function parseBulkReadResult(body: Uint8Array, paths: readonly string[], contentType?: string): BulkReadResult {
  const matcher = new BulkReadMatcher(paths)
  const files = new Map<string, Uint8Array>()
  const errors: BulkReadError[] = []
  let previousFile: string | undefined
  for (const part of parseMultipart(body, multipartBoundary(contentType))) {
    const disposition = part.headers['content-disposition'] ?? ''
    const name = contentDispositionName(disposition)
    if (name === undefined) {
      // No version of the response has one: file content cut the part short.
      throw bulkDownloadMismatch('a part without a name')
    }
    if (name === 'file') {
      const path = contentDispositionFilename(disposition)
      if (path === undefined) {
        throw createDaytonaError('multipart file part missing filename', 400, 'BAD_REQUEST', 'SDK')
      }
      matcher.take(path)
      files.set(path, part.body)
      previousFile = path
      continue
    }
    if (name === 'error') {
      const entry = bulkReadErrorFromPart(part.body)
      if (previousFile !== undefined && entry.path === previousFile) {
        files.delete(previousFile)
      } else {
        matcher.take(entry.path)
      }
      errors.push(entry)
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

  take(spelling: string): void {
    for (const path of [spelling, ...(this.windows.get(spelling) ?? [])]) {
      if (this.unanswered.delete(path)) return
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

function contentDispositionName(header: string): string | undefined {
  return /name="([^"]+)"/i.exec(header)?.[1]
}

function contentDispositionFilename(header: string): string | undefined {
  const filenameStar = /filename\*=utf-8''([^;]+)/i.exec(header)?.[1]
  if (filenameStar !== undefined) {
    try {
      return decodeURIComponent(filenameStar)
    } catch {
      // Bad percent-encoding or invalid UTF-8: malformed, as in the Python SDK.
      throw malformedResponse('bulk download file part: filename* is not valid percent-encoded UTF-8')
    }
  }
  return /filename="([^"]*)"/i.exec(header)?.[1]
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
