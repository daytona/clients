/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * Collecting a finished process's log ends on a cursor the walk already read
 * from, and throws `PayloadTooLargeError` past its page or byte ceiling instead
 * of reading without end. The Python twin is tests/test_process_log_collection.py;
 * Go's is process_log_collection_test.go; the CLI's is
 * cli/internal/toolbox/process_log_collection_test.go.
 */

import { INTERNAL } from '../src/v2/internal'
import { InterpreterService } from '../src/v2/Interpreter'
import { ProcessHandle, ProcessService } from '../src/v2/Process'
import {
  LOG_COLLECTION_MAX_BYTES, LOG_COLLECTION_MAX_PAGES, TIMED_OUT_LOG_PAGE_LIMIT, collectLogPages, utf8Length,
} from '../src/v2/ProcessRun'
import { PayloadTooLargeError } from '../src/v2/index'

// The byte ceiling, lowered by one test.
const mockByteCeiling: { value?: number } = {}
jest.mock('../src/v2/logCollection', () => {
  const actual = jest.requireActual<typeof import('../src/v2/logCollection')>('../src/v2/logCollection')
  return {
    ...actual,
    get LOG_COLLECTION_MAX_BYTES(): number { return mockByteCeiling.value ?? actual.LOG_COLLECTION_MAX_BYTES },
  }
})

type NextCursor = (cursor: string | undefined) => string

/** The next cursor after each read: the first read goes to `cursors[0]`, each later one to the cursor after it, wrapping around. */
function cycle(...cursors: string[]): NextCursor {
  return (cursor) => cursor === undefined ? cursors[0]! : cursors[(cursors.indexOf(cursor) + 1) % cursors.length]!
}

const endless: NextCursor = (cursor) => cursor === undefined ? 'c1' : `c${Number(cursor.slice(1)) + 1}`

function processWire(kind: string, state: string, extra: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'proc', kind, state, cwd: '/', stdin: 'closed', keepLogs: 'on_exit_ttl',
    createdAt: '2026-01-01T00:00:00Z', truncatedHead: false, ...extra,
  }
}

/** A toolbox transport that answers every log read from `next` and records the cursors read. */
function logTransport(next: NextCursor, options: { data?: string; created?: Record<string, unknown> } = {}) {
  const reads: Array<string | undefined> = []
  const get = jest.fn(async (path: string) => {
    if (path.includes('/wait')) return { reason: 'exited', exitCode: 0 }
    if (!path.includes('/logs')) throw new Error(`unexpected GET ${path}`)
    const cursor = new URL(`http://x${path}`).searchParams.get('cursor') ?? undefined
    reads.push(cursor)
    // A collection that does not stop fails the test instead of hanging it.
    if (reads.length > LOG_COLLECTION_MAX_PAGES) throw new Error(`still reading after ${reads.length - 1} pages`)
    const nextCursor = next(cursor)
    return {
      frames: [{ cursor: nextCursor, channel: 'stdout', data: options.data ?? 'x', timestamp: 1 }],
      nextCursor, truncatedHead: false, eof: false,
    }
  })
  const post = jest.fn(async () => options.created ?? processWire('exec', 'terminal', { reason: 'exited', exitCode: 0 }))
  const transport = {
    baseUrl: 'http://toolbox/sbx', token: 'key', get, post, delete: jest.fn().mockResolvedValue({}),
    getBytes: jest.fn(), postRaw: jest.fn(), fetch: jest.fn(), bearerToken: jest.fn().mockResolvedValue('key'),
    withBaseUrl: jest.fn(), maxResponseBytes: 0,
  }
  return { transport: transport as never, reads }
}

function handleOver(next: NextCursor, data?: string) {
  const { transport, reads } = logTransport(next, { data })
  return { handle: new ProcessHandle(INTERNAL, transport, 'sbx', 'proc', 'exec'), reads }
}

describe('process log collection', () => {
  it.each([
    ['a self-loop', ['c1'], [undefined, 'c1']],
    ['a two-cursor cycle', ['c1', 'c2'], [undefined, 'c1', 'c2']],
    ['a three-cursor cycle', ['c1', 'c2', 'c3'], [undefined, 'c1', 'c2', 'c3']],
  ])('ends on %s', async (_name, cursors, expectedReads) => {
    // Given
    const { handle, reads } = handleOver(cycle(...cursors))
    // When
    const pages = await collectLogPages(handle)
    // Then
    expect(reads).toEqual(expectedReads)
    expect(pages).toHaveLength(expectedReads.length)
  })

  it('throws at the page ceiling when every page has a new cursor', async () => {
    // Given
    const { handle, reads } = handleOver(endless)
    // When
    const failure = collectLogPages(handle)
    // Then
    await expect(failure).rejects.toBeInstanceOf(PayloadTooLargeError)
    await expect(failure).rejects.toMatchObject({
      statusCode: 413, code: 'PAYLOAD_TOO_LARGE', source: 'SDK',
      message: expect.stringContaining('process proc log is longer than the SDK reads'),
    })
    expect(reads).toHaveLength(LOG_COLLECTION_MAX_PAGES)
  })

  it('throws past the byte ceiling and keeps a log at it', async () => {
    // Given: "é" is two bytes of UTF-8, so three pages are six bytes.
    const over = handleOver(endless, 'é')
    const at = handleOver(cycle('c1', 'c2'), 'é')
    // When / Then
    await expect(collectLogPages(over.handle, { maxBytes: 5 })).rejects.toBeInstanceOf(PayloadTooLargeError)
    expect(over.reads).toHaveLength(3)
    const pages = await collectLogPages(at.handle, { maxBytes: 6 })
    expect(pages.flatMap((page) => page.items.map((frame) => frame.data))).toEqual(['é', 'é', 'é'])
  })

  it('does not let maxBytes raise the byte ceiling', async () => {
    // Given: a ceiling of 5 bytes and three pages of 2 bytes.
    mockByteCeiling.value = 5
    const { handle, reads } = handleOver(endless, 'é')
    // When / Then
    try {
      await expect(collectLogPages(handle, { maxBytes: Number.MAX_SAFE_INTEGER })).rejects.toBeInstanceOf(PayloadTooLargeError)
      expect(reads).toHaveLength(3)
    } finally {
      mockByteCeiling.value = undefined
    }
  })

  it('keeps the timed-out snapshot limit below the ceiling', async () => {
    const { handle } = handleOver(endless)
    await expect(collectLogPages(handle, { maxPages: TIMED_OUT_LOG_PAGE_LIMIT })).resolves.toHaveLength(TIMED_OUT_LOG_PAGE_LIMIT)
  })

  it('counts frame data in UTF-8 bytes', () => {
    expect(LOG_COLLECTION_MAX_BYTES).toBe(256 * 1024 * 1024)
    expect(LOG_COLLECTION_MAX_PAGES).toBe(4096)
    expect(utf8Length('a')).toBe(1)
    expect(utf8Length('é')).toBe(2)
    expect(utf8Length('€')).toBe(3)
    expect(utf8Length('😀')).toBe(4)
    expect(utf8Length('\ud800')).toBe(3)
    expect(utf8Length('\ud800a')).toBe(4)
    expect(utf8Length('\udc00')).toBe(3)
  })

  it('process.run() ends on a three-cursor cycle', async () => {
    // Given
    const { transport, reads } = logTransport(cycle('c1', 'c2', 'c3'))
    // When
    const result = await new ProcessService(INTERNAL, transport, 'sbx').run('true')
    // Then
    expect(reads).toEqual([undefined, 'c1', 'c2', 'c3'])
    expect(result.stdout).toBe('xxxx')
    expect(result.exitCode).toBe(0)
  })

  it('process.run() throws at the ceiling when every page has a new cursor', async () => {
    const { transport, reads } = logTransport(endless)
    await expect(new ProcessService(INTERNAL, transport, 'sbx').run('true')).rejects.toBeInstanceOf(PayloadTooLargeError)
    expect(reads).toHaveLength(LOG_COLLECTION_MAX_PAGES)
  })

  it('interpreter.run() throws at the ceiling when every page has a new cursor', async () => {
    const { transport, reads } = logTransport(endless, { created: processWire('code', 'running', { language: 'python' }) })
    await expect(new InterpreterService(INTERNAL, transport, 'sbx').run('print(1)', { language: 'python' }))
      .rejects.toBeInstanceOf(PayloadTooLargeError)
    expect(reads).toHaveLength(LOG_COLLECTION_MAX_PAGES)
  })
})
