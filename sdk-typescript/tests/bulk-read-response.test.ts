/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// `readMany` returns exactly one result per requested path and refuses a bulk
// download response that does not answer the request it was sent for. The
// Python twin is tests/test_bulk_read_response.py.

import { createServer } from 'node:http'
import type { Server } from 'node:http'
import { once } from 'node:events'
import { BadRequestError } from '../src/v2/index'
import { FileSystemService } from '../src/v2/FileSystem'
import { parseBulkReadResult } from '../src/v2/filesystemWire'
import { HttpTransport } from '../src/v2/http'
import { INTERNAL } from '../src/v2/internal'

const BOUNDARY = 'B'
const CONTENT_TYPE = `multipart/form-data; boundary=${BOUNDARY}`
const encoder = new TextEncoder()
const decoder = new TextDecoder()

const file = (path: string, body: string): string =>
  `--${BOUNDARY}\r\nContent-Disposition: form-data; name="file"; filename="${path}"\r\nContent-Type: application/octet-stream\r\n\r\n${body}\r\n`

const error = (path: string, code = 'FILE_NOT_FOUND'): string =>
  `--${BOUNDARY}\r\nContent-Disposition: form-data; name="error"; filename="${path}"\r\nContent-Type: application/json\r\n\r\n` +
  `${JSON.stringify({ path, code, message: `${path}: failed`, source: 'DAYTONA_DAEMON' })}\r\n`

const response = (parts: readonly string[], tail = ''): string => `${parts.join('')}--${BOUNDARY}--\r\n${tail}`

const parse = (body: string, paths: readonly string[]) => parseBulkReadResult(encoder.encode(body), paths, CONTENT_TYPE)

const texts = (files: Readonly<Record<string, Uint8Array>>): Record<string, string> =>
  Object.fromEntries(Object.entries(files).map(([path, data]) => [path, decoder.decode(data)]))

describe('a bulk download response', () => {
  it('is read with one part per requested path', () => {
    const result = parse(response([file('/a', 'one'), error('/b')]), ['/a', '/b'])
    expect(texts(result.files)).toEqual({ '/a': 'one' })
    expect(result.errors.map((entry) => entry.path)).toEqual(['/b'])
  })

  it.each([
    [response([file('/a', 'one'), file('/a', 'two')]), 'second part for /a'],
    // An error part right after the file part of the same path answers that path only.
    [response([file('/a', 'one'), error('/a')]), 'no part for /b'],
    [response([error('/a'), file('/a', 'one')]), 'second part for /a'],
    [response([error('/a'), error('/a')]), 'second part for /a'],
    [response([file('/a', 'one'), file('/c', 'x')]), 'part for /c, which was not requested'],
    [response([file('/a', 'one'), error('/c')]), 'part for /c, which was not requested'],
    [response([file('/a', 'one')]), 'no part for /b'],
    [response([]), 'no part for /a'],
    [response([file('/a', 'one'), file('/b', 'two')], file('/c', 'x')), 'data after the closing delimiter'],
    [response([file('/a', 'one'), file('/b', 'two')], 'x'), 'data after the closing delimiter'],
  ])('that does not answer the request is refused (%#)', (body, message) => {
    let caught: unknown
    try {
      parse(body, ['/a', '/b'])
    } catch (thrown: unknown) {
      caught = thrown
    }
    expect(caught).toBeInstanceOf(BadRequestError)
    expect(caught).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining(message) })
  })

  it.each(['--B--', '--B--\r\n', '--B-- \t\r\n'])('is complete when the closing delimiter %j ends the body', (closing) => {
    expect(texts(parse(`${file('/a', 'one')}${closing}`, ['/a']).files)).toEqual({ '/a': 'one' })
  })

  it('reports only the error of a file that fails while it is sent', () => {
    const result = parse(response([file('/a', 'partial'), error('/a', 'FILE_READ_FAILED'), file('/b', 'two')]), ['/a', '/b'])
    expect(texts(result.files)).toEqual({ '/b': 'two' })
    expect(result.errors).toStrictEqual([{ path: '/a', code: 'FILE_READ_FAILED', message: '/a: failed', source: 'DAYTONA_DAEMON' }])
  })

  it('refuses a part without a name', () => {
    const unnamed = `--${BOUNDARY}\r\nX-Other: 1\r\n\r\nrest\r\n`
    expect(() => parse(response([file('/a', 'one'), unnamed, file('/b', 'two')]), ['/a', '/b'])).toThrow('part without a name')
  })

  it('skips a named part of another kind', () => {
    const other = `--${BOUNDARY}\r\nContent-Disposition: form-data; name="summary"\r\n\r\n{}\r\n`
    expect(texts(parse(response([file('/a', 'one'), other, file('/b', 'two')]), ['/a', '/b']).files)).toEqual({ '/a': 'one', '/b': 'two' })
  })

  it('from a Windows sandbox is keyed by the requested path', () => {
    const result = parse(response([file('\\w\\a', 'one'), error('\\w\\b')]), ['/w/a', '/w/b'])
    expect(texts(result.files)).toEqual({ '/w/a': 'one' })
    expect(result.errors.map((entry) => entry.path)).toEqual(['/w/b'])
  })

  it('from a Windows sandbox matches a failure while a file is sent in either spelling', () => {
    const result = parse(response([file('\\w\\a', 'partial'), error('/w/a', 'FILE_READ_FAILED'), file('\\w\\b', 'two')]), ['/w/a', '/w/b'])
    expect(texts(result.files)).toEqual({ '/w/b': 'two' })
    expect(result.errors.map((entry) => [entry.path, entry.code])).toEqual([['/w/a', 'FILE_READ_FAILED']])
  })

  it('keeps both requested spellings of a Windows path as their own entries', () => {
    expect(texts(parse(response([file('\\a\\b', 'one'), file('\\a\\b', 'two')]), ['/a/b', '\\a\\b']).files)).toEqual({ '\\a\\b': 'one', '/a/b': 'two' })
  })

  it.each([
    ['form-data; name=file; filename="/a"', '/a'],
    ['FORM-DATA ; Name = "file" ; Filename = "/a"', '/a'],
    ['form-data; name="file"; filename="/a\\"b"', '/a"b'],
    ['form-data; name="file"; filename="/a; name=x"', '/a; name=x'],
    ["form-data; name=\"file\"; filename=\"/x\"; filename*=utf-8''%2Fa%20b", '/a b'],
    ['form-data; name="file"; filename="/a";', '/a'],
  ])('reads the Content-Disposition %j as MIME parameters', (disposition, path) => {
    const part = `--${BOUNDARY}\r\nContent-Disposition: ${disposition}\r\n\r\none\r\n`
    expect(texts(parse(response([part]), [path]).files)).toEqual({ [path]: 'one' })
  })

  it.each([
    ['form-data; filename="/a"', 'part without a name'],
    ['form-data; xname="file"; filename="/a"', 'part without a name'],
    ['form-data; name="file', 'invalid multipart content disposition'],
    ['form-data; name="file"; name="error"; filename="/a"', 'invalid multipart content disposition'],
    ['form-data x; name="file"; filename="/a"', 'invalid multipart content disposition'],
    ["form-data; name=\"file\"; filename*=iso-8859-1''%E9", 'filename* must use UTF-8'],
  ])('refuses the Content-Disposition %j', (disposition, message) => {
    const part = `--${BOUNDARY}\r\nContent-Disposition: ${disposition}\r\n\r\none\r\n`
    expect(() => parse(response([part]), ['/a'])).toThrow(expect.objectContaining({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining(message),
    }))
  })

  it('keeps a backslash path from another sandbox as its own path', () => {
    expect(texts(parse(response([file('\\a', 'one'), file('/a', 'two')]), ['/a', '\\a']).files)).toEqual({ '\\a': 'one', '/a': 'two' })
  })
})

// File content that looks like further parts, as a fixed-boundary sandbox frames it.
const LOOKS_LIKE_PARTS =
  'text\r\n--B\r\nContent-Disposition: form-data; name="file"; filename="/b"\r\n\r\nother\r\n' +
  '--B\r\nContent-Disposition: form-data; name="file"; filename="/c"\r\n\r\nextra'

describe('file content that looks like parts', () => {
  it.each([
    ['before the real part of another file', [file('/a', LOOKS_LIKE_PARTS), file('/b', 'real')], ['/a', '/b']],
    ['after the real part of another file', [file('/b', 'real'), file('/a', LOOKS_LIKE_PARTS)], ['/b', '/a']],
    ['as an early closing delimiter', [file('/a', 'text\r\n--B--\r\n'), file('/b', 'real')], ['/a', '/b']],
    ['as an error part for a file that was read', [file('/a', `text\r\n${error('/b').slice(0, -2)}`), file('/b', 'real')], ['/a', '/b']],
    ['as ordinary text with a delimiter line', [file('/a', 'line\r\n--B\r\nnext: line\r\n\r\nmore'), file('/b', 'real')], ['/a', '/b']],
    ['as a delimiter line in the middle, no blank line after it', [file('/a', 'x\r\n--B\r\ny'), file('/b', 'real')], ['/a', '/b']],
    ['as a delimiter line at the end', [file('/a', 'notes\r\n--B'), file('/b', 'real')], ['/a', '/b']],
    ['as a delimiter line and a header-like line', [file('/a', 'notes\r\n--B\r\nTo: x\r\nmore'), file('/b', 'real')], ['/a', '/b']],
    ['as a delimiter line before an error part', [file('/a', 'x\r\n--B\r\ny'), error('/b')], ['/a', '/b']],
    ['as a delimiter line at the end before an error part', [file('/a', 'notes\r\n--B'), error('/b')], ['/a', '/b']],
  ])('%s never changes another result', (_name, parts, paths) => {
    expect(() => parse(response(parts), paths)).toThrow(BadRequestError)
  })
})

describe('fs.readMany', () => {
  let server: Server
  let base: string
  let bodies: string[]
  let sent: string[]

  beforeEach(async () => {
    bodies = []
    sent = []
    server = createServer((request, reply) => {
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        sent.push(Buffer.concat(chunks).toString('utf8'))
        const body = bodies.shift() ?? ''
        reply.writeHead(200, { 'Content-Type': CONTENT_TYPE, 'Content-Length': Buffer.byteLength(body) })
        reply.end(body)
      })
    })
    server.listen(0, '127.0.0.1')
    await once(server, 'listening')
    const address = server.address()
    if (address === null || typeof address === 'string') throw new TypeError('expected TCP address')
    base = `http://127.0.0.1:${address.port}`
  })

  afterEach(async () => {
    server.close()
    await once(server, 'close')
  })

  const fs = (): FileSystemService => new FileSystemService(INTERNAL, new HttpTransport(base, 'token'))

  it('asks for each path once and checks the response against the paths it sent', async () => {
    bodies.push(response([file('/a', '1'), error('/b')]), response([file('/a', '1'), file('/c', '3')]))
    expect(texts((await fs().readMany(['/a', '/b', '/a'])).files)).toEqual({ '/a': '1' })
    await expect(fs().readMany(['/a', '/b'])).rejects.toMatchObject({
      constructor: BadRequestError, message: expect.stringContaining('part for /c, which was not requested'),
    })
    expect(sent.map((body) => JSON.parse(body) as unknown)).toEqual([{ paths: ['/a', '/b'] }, { paths: ['/a', '/b'] }])
  })
})
