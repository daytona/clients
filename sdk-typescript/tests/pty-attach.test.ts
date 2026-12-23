/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createHash } from 'node:crypto'
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { INTERNAL } from '../src/v2/internal'
import { HttpTransport } from '../src/v2/http'
import { createDaytonaError } from '../src/v2/errors/DaytonaError'
import {
  BadRequestError, ConnectionError, ProcessNotFoundError, ProcessService, PtyService, UnsupportedOperationError,
} from '../src/v2/index'
import type { PtyDuplex } from '../src/v2/index'
import { LOG_COLLECTION_MAX_PAGES } from '../src/v2/logCollection'

// The byte ceiling, lowered by one test.
const mockByteCeiling: { value?: number } = {}
jest.mock('../src/v2/logCollection', () => {
  const actual = jest.requireActual<typeof import('../src/v2/logCollection')>('../src/v2/logCollection')
  return {
    ...actual,
    get LOG_COLLECTION_MAX_BYTES(): number { return mockByteCeiling.value ?? actual.LOG_COLLECTION_MAX_BYTES },
  }
})

type Listener = (event?: unknown) => void

/** A WebSocket the test drives: `accept()` opens it, `serverClose()` closes it from the sandbox's side. */
class FakeSocket {
  public static readonly created: FakeSocket[] = []
  public binaryType = 'blob'
  public readyState = 0
  public readonly sent: unknown[] = []
  public closedByClient = false
  private readonly listeners: Record<string, Listener[]> = {}
  constructor(public readonly url: string, public readonly options?: unknown) {
    FakeSocket.created.push(this)
  }
  public addEventListener(type: string, listener: Listener): void {
    ;(this.listeners[type] ??= []).push(listener)
  }
  public send(data: unknown): void {
    this.sent.push(data)
  }
  public close(): void {
    if (this.closedByClient) return
    this.closedByClient = true
    queueMicrotask(() => this.emit('close', { code: 1005, reason: '' }))
  }
  public emit(type: string, event?: unknown): void {
    for (const listener of this.listeners[type] ?? []) listener(event)
  }
  public accept(): void {
    this.readyState = 1
    this.emit('open')
  }
  public message(text: string): void {
    this.emit('message', { data: new TextEncoder().encode(text).buffer })
  }
  public serverClose(code: number, reason = ''): void {
    this.emit('close', { code, reason })
  }
}

const decoder = new TextDecoder()

async function readAll(connection: PtyDuplex): Promise<string> {
  let text = ''
  for await (const chunk of connection.readable) text += decoder.decode(chunk, { stream: true })
  return text
}

function page(nextCursor: string, eof: boolean, ...chunks: string[]): Record<string, unknown> {
  return {
    frames: chunks.map((chunk, index) => ({
      cursor: `${nextCursor}-${index}`, channel: 'pty', timestamp: 1, data: Buffer.from(chunk).toString('base64'),
    })),
    nextCursor, truncatedHead: false, eof,
  }
}

function ptyRecord(kind = 'pty'): Record<string, unknown> {
  return {
    id: 'p', kind, state: 'running', cwd: '/', stdin: 'open', keepLogs: 'until_cleanup',
    createdAt: '2026-01-01T00:00:00Z', truncatedHead: false,
  }
}

async function nextSocket(): Promise<FakeSocket> {
  for (let i = 0; i < 50; i += 1) {
    const socket = FakeSocket.created.at(-1)
    if (socket !== undefined) return socket
    await new Promise((resolve) => setTimeout(resolve, 0))
  }
  throw new Error('no socket was opened')
}

const runtimeWebSocket: unknown = Reflect.get(globalThis, 'WebSocket')
const withRuntimeWebSocket = typeof runtimeWebSocket === 'function' ? it : it.skip

describe("PTY attach on the runtime's own WebSocket", () => {
  withRuntimeWebSocket('sends the credential in the Authorization header of the upgrade', async () => {
    // Given a server that accepts the upgrade and records it.
    let upgrade: { url?: string; authorization?: string } = {}
    const sockets: Array<{ destroy(): void }> = []
    const server = createServer()
    server.on('upgrade', (request, socket) => {
      sockets.push(socket)
      upgrade = { url: request.url, authorization: request.headers.authorization }
      const accept = createHash('sha1').update(`${String(request.headers['sec-websocket-key'])}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest('base64')
      socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`)
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    try {
      const transport = new HttpTransport(`http://127.0.0.1:${(server.address() as AddressInfo).port}/sbx`)
      jest.spyOn(transport, 'resolveToken').mockResolvedValue('sandbox-token')
      // When
      const connection = await new ProcessService(INTERNAL, transport, 'sbx').connect({ sandboxId: 'sbx', processId: 'p', kind: 'pty' }).attach()
      connection.close()
      // Then
      expect(upgrade).toEqual({ url: '/sbx/processes/p/attach', authorization: 'Bearer sandbox-token' })
    } finally {
      jest.restoreAllMocks()
      for (const socket of sockets) socket.destroy()
      await new Promise((resolve) => server.close(resolve))
    }
  })
})

describe('PTY attach', () => {
  let originalWebSocket: unknown
  let transport: HttpTransport
  let get: jest.SpyInstance
  let post: jest.SpyInstance
  let remove: jest.SpyInstance

  beforeEach(() => {
    FakeSocket.created.length = 0
    originalWebSocket = Reflect.get(globalThis, 'WebSocket')
    Reflect.set(globalThis, 'WebSocket', FakeSocket)
    transport = new HttpTransport('http://toolbox.invalid/sbx')
    jest.spyOn(transport, 'resolveToken').mockResolvedValue('token')
    get = jest.spyOn(transport, 'get')
    post = jest.spyOn(transport, 'post').mockResolvedValue(ptyRecord())
    remove = jest.spyOn(transport, 'delete').mockResolvedValue(undefined)
  })

  afterEach(() => {
    if (originalWebSocket === undefined) Reflect.deleteProperty(globalThis, 'WebSocket')
    else Reflect.set(globalThis, 'WebSocket', originalWebSocket)
    jest.restoreAllMocks()
  })

  const process = (): ProcessService => new ProcessService(INTERNAL, transport, 'sbx')
  const pty = (): PtyService => new PtyService(INTERNAL, process(), transport)

  const segment = (text: string): string => Buffer.from(text).toString('base64url')
  const credentials: ReadonlyArray<readonly [string, string]> = [
    ['a JWT', `${segment('{"alg":"HS256","typ":"JWT"}')}.${segment('{"sub":"sbx","exp":4102444800}')}.${segment('signature')}`],
    ['an API key', 'dtn' + '_' + 'a1'.repeat(16)],
  ]

  it.each(credentials)('sends %s in the Authorization header of the upgrade, never in the URL', async (_name, credential) => {
    // Given
    jest.spyOn(transport, 'resolveToken').mockResolvedValue(credential)
    get.mockResolvedValueOnce(page('c1', false))
    // When
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    connection.close()
    // Then
    expect(socket.options).toEqual({ headers: { Authorization: `Bearer ${credential}` } })
    expect(socket.url).toBe('ws://toolbox.invalid/sbx/processes/p/attach?cursor=c1')
    expect(socket.url).not.toContain('daytona_token')
    expect(socket.url).not.toContain(credential)
  })

  it('in a browser, refuses an API key held by the transport before opening anything', async () => {
    // Given
    Reflect.set(globalThis, 'window', {})
    try {
      const keyed = new HttpTransport('http://toolbox.invalid/sbx', credentials[1][1])
      jest.spyOn(keyed, 'post').mockResolvedValue(ptyRecord())
      // When
      const attached = new ProcessService(INTERNAL, keyed, 'sbx').connect({ sandboxId: 'sbx', processId: 'p', kind: 'pty' }).attach()
      // Then
      await expect(attached).rejects.toMatchObject({ code: 'UNSUPPORTED_OPERATION', source: 'SDK' })
      expect(FakeSocket.created).toEqual([])
    } finally {
      Reflect.deleteProperty(globalThis, 'window')
    }
  })

  it('replays the output a started PTY wrote before its connection opened', async () => {
    // Given
    get.mockResolvedValueOnce(page('c 1', false, 'early ', 'prompt$ '))
    // When
    const pending = pty().attach('bash')
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    socket.message('live')
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).resolves.toBe('early prompt$ live')
    expect(get.mock.calls.map((call) => call[0])).toEqual(['/processes/p/logs?encoding=base64'])
    expect(new URL(socket.url).searchParams.get('cursor')).toBe('c 1')
    expect(post).toHaveBeenCalledTimes(1)
  })

  it('reads the log after the cursor when the process ended before the connection opened', async () => {
    // Given: the sandbox closes at once, with no replay, for a process that already ended.
    get.mockResolvedValueOnce(page('c1', false, 'first '))
      .mockResolvedValueOnce(page('c2', false, 'second '))
      .mockResolvedValueOnce(page('c3', true, 'last'))
    // When
    const pending = pty().attach('echo first second last')
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    socket.serverClose(1005)
    // Then: the log is read a page at a time, as the caller reads.
    const iterator = connection.readable[Symbol.asyncIterator]()
    await expect(iterator.next()).resolves.toMatchObject({ done: false })
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(get).toHaveBeenCalledTimes(1)
    const second = await iterator.next()
    expect(decoder.decode(second.value)).toBe('second ')
    expect(get).toHaveBeenCalledTimes(2)
    await expect(readAll(connection)).resolves.toBe('last')
    expect(get.mock.calls.map((call) => call[0])).toEqual([
      '/processes/p/logs?encoding=base64',
      '/processes/p/logs?cursor=c1&encoding=base64',
      '/processes/p/logs?cursor=c2&encoding=base64',
    ])
  })

  it('reads past an empty page that is not the end of the log, and stops where the cursor stops', async () => {
    // Given
    get.mockResolvedValueOnce(page('c1', false))
      .mockResolvedValueOnce(page('c2', false))
      .mockResolvedValueOnce(page('c3', false, 'late'))
      .mockResolvedValueOnce(page('c3', false))
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    // When
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).resolves.toBe('late')
    expect(get).toHaveBeenCalledTimes(4)
  })

  it('ends the log tail when its cursors repeat', async () => {
    // Given: pages whose cursors cycle c1 -> c2 -> c1 with no end of log.
    get.mockResolvedValueOnce(page('c1', false))
      .mockResolvedValueOnce(page('c2', false, 'a'))
      .mockResolvedValueOnce(page('c1', false, 'b'))
      .mockResolvedValue(page('c2', false, 'again'))
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    // When
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).resolves.toBe('ab')
    expect(get).toHaveBeenCalledTimes(3)
  })

  it('ends the log tail on a three-cursor cycle', async () => {
    // Given: pages whose cursors cycle c1 -> c2 -> c3 -> c1 with no end of log.
    get.mockResolvedValueOnce(page('c1', false))
      .mockResolvedValueOnce(page('c2', false, 'a'))
      .mockResolvedValueOnce(page('c3', false, 'b'))
      .mockResolvedValueOnce(page('c1', false, 'c'))
      .mockResolvedValue(page('c2', false, 'again'))
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    // When
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).resolves.toBe('abc')
    expect(get).toHaveBeenCalledTimes(4)
  })

  it.each([['output on every page', ['x']], ['empty pages', []]])('ends the log tail with PayloadTooLargeError at the page ceiling when every page has a new cursor (%s)', async (_name, chunks) => {
    // Given: after the first page, every page names a cursor the tail has not read.
    let next = 0
    get.mockResolvedValueOnce(page('c0', false))
      .mockImplementation(async () => {
        next++
        if (next > LOG_COLLECTION_MAX_PAGES + 1) throw new Error('the tail did not stop')
        return page(`c${next}`, false, ...chunks)
      })
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    // When
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).rejects.toMatchObject({ statusCode: 413, code: 'PAYLOAD_TOO_LARGE', source: 'SDK' })
    expect(get).toHaveBeenCalledTimes(1 + LOG_COLLECTION_MAX_PAGES)
  })

  it('ends the log tail with PayloadTooLargeError past the byte ceiling', async () => {
    // Given: tail pages of 2 decoded bytes each, past a ceiling of 5 bytes.
    mockByteCeiling.value = 5
    let next = 0
    get.mockResolvedValueOnce(page('c0', false))
      .mockImplementation(async () => {
        next++
        return page(`c${next}`, false, 'ab')
      })
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    socket.serverClose(1005)
    // When: the first two pages arrive; the third would pass the ceiling.
    let received = ''
    const reading = (async () => {
      for await (const chunk of connection.readable) received += decoder.decode(chunk)
    })()
    // Then
    try {
      await expect(reading).rejects.toMatchObject({ statusCode: 413, code: 'PAYLOAD_TOO_LARGE', source: 'SDK' })
      expect(received).toBe('abab')
      expect(get).toHaveBeenCalledTimes(1 + 3)
    } finally {
      mockByteCeiling.value = undefined
    }
  })

  it('reads no log for a replaying connection that delivered output', async () => {
    // Given
    get.mockResolvedValueOnce(page('c1', false))
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    // When
    socket.message('$ ')
    socket.serverClose(1000)
    // Then
    await expect(readAll(connection)).resolves.toBe('$ ')
    expect(get).toHaveBeenCalledTimes(1)
  })

  it('replays from the start of the log when the first page\'s next cursor is empty', async () => {
    // Given: an empty first page with an empty next cursor, and output in the log by the time the socket closes.
    get.mockResolvedValueOnce(page('', false)).mockResolvedValueOnce(page('c1', true, 'written before the connection opened'))
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    // When
    socket.serverClose(1005)
    // Then: the attach asked for replay from the start (an empty cursor, not none), and the output arrives.
    const query = new URL(socket.url).searchParams
    expect(query.has('cursor')).toBe(true)
    expect(query.get('cursor')).toBe('')
    await expect(readAll(connection)).resolves.toBe('written before the connection opened')
  })

  describe('a log the sandbox no longer keeps (CURSOR_EXPIRED)', () => {
    const expired = (firstAvailableCursor?: string): Error =>
      createDaytonaError('the requested position was evicted by log retention', 409, 'CURSOR_EXPIRED', 'DAYTONA_DAEMON',
        firstAvailableCursor === undefined ? {} : { firstAvailableCursor })

    it('attaches live only, as before, when the first page names no position', async () => {
      // Given: keepLogs 'none' and a process that ended before the first read.
      get.mockRejectedValueOnce(expired())
      const pending = pty().attach('echo hi', { keepLogs: 'none' })
      const socket = await nextSocket()
      socket.accept()
      const { connection } = await pending
      // When
      socket.serverClose(1005)
      // Then
      await expect(readAll(connection)).resolves.toBe('')
      expect(new URL(socket.url).searchParams.has('cursor')).toBe(false)
      expect(get).toHaveBeenCalledTimes(1)
      expect(remove).not.toHaveBeenCalled()
    })

    it('replays from the first available position the first page names', async () => {
      get.mockRejectedValueOnce(expired('f1'))
      const pending = pty().attach()
      const socket = await nextSocket()
      socket.accept()
      const { connection } = await pending
      socket.message('kept')
      socket.serverClose(1005)
      await expect(readAll(connection)).resolves.toBe('kept')
      expect(new URL(socket.url).searchParams.get('cursor')).toBe('f1')
    })

    it('ends the log tail normally when it names no position', async () => {
      get.mockResolvedValueOnce(page('c1', false)).mockRejectedValueOnce(expired())
      const pending = pty().attach()
      const socket = await nextSocket()
      socket.accept()
      const { connection } = await pending
      socket.serverClose(1005)
      await expect(readAll(connection)).resolves.toBe('')
      expect(get).toHaveBeenCalledTimes(2)
    })

    it('continues the log tail from the first available position it names', async () => {
      get.mockResolvedValueOnce(page('c1', false)).mockRejectedValueOnce(expired('f1'))
        .mockResolvedValueOnce(page('f2', true, 'kept'))
      const pending = pty().attach()
      const socket = await nextSocket()
      socket.accept()
      const { connection } = await pending
      socket.serverClose(1005)
      await expect(readAll(connection)).resolves.toBe('kept')
      expect(get.mock.calls.at(-1)?.[0]).toBe('/processes/p/logs?cursor=f1&encoding=base64')
    })
  })

  it('ends normally when the caller closes the connection while a log tail read fails', async () => {
    // Given
    let failRead: (error: Error) => void = () => undefined
    get.mockResolvedValueOnce(page('c1', false))
      .mockReturnValueOnce(new Promise((_resolve, reject) => { failRead = reject }))
    const pending = pty().attach()
    const socket = await nextSocket()
    socket.accept()
    const { connection } = await pending
    socket.serverClose(1005)
    const iterator = connection.readable[Symbol.asyncIterator]()
    const read = iterator.next()
    await new Promise((resolve) => setTimeout(resolve, 0))
    // When
    connection.close()
    failRead(new ConnectionError('offline'))
    // Then
    await expect(read).resolves.toMatchObject({ done: true })
    await new Promise((resolve) => setTimeout(resolve, 0))
    await expect(iterator.next()).resolves.toMatchObject({ done: true })
  })

  it.each(['not base64!', 'AB==', 'ABC=', 'QQ'])('deletes the PTY when the first log page carries %j as frame data', async (data) => {
    // Given
    get.mockResolvedValueOnce({ ...page('c1', false), frames: [{ cursor: 'c0', channel: 'pty', timestamp: 1, data }] })
    // When / Then
    await expect(pty().attach()).rejects.toBeInstanceOf(BadRequestError)
    expect(remove).toHaveBeenCalledWith('/processes/p')
    expect(FakeSocket.created).toHaveLength(0)
  })

  it('attaches live only, with no request, when no cursor is given', async () => {
    // Given
    const pending = process().connect('p').attach()
    const socket = await nextSocket()
    socket.accept()
    const connection = await pending
    // When
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).resolves.toBe('')
    expect(new URL(socket.url).searchParams.has('cursor')).toBe(false)
    expect(get).not.toHaveBeenCalled()
  })

  it('sends the caller\'s cursor', async () => {
    // Given
    const pending = process().connect('p').attach({ cursor: 'c9' })
    const socket = await nextSocket()
    socket.accept()
    const connection = await pending
    // When
    socket.message('replayed')
    socket.serverClose(1005)
    // Then
    await expect(readAll(connection)).resolves.toBe('replayed')
    expect(new URL(socket.url).searchParams.get('cursor')).toBe('c9')
    expect(get).not.toHaveBeenCalled()
  })

  it.each([
    ['an empty cursor', { cursor: '' }],
    ['a cursor that is not a string', { cursor: 5 }],
    ['a lone surrogate', { cursor: '\ud800' }],
    ['an unknown option', { cursr: 'c1' }],
  ])('refuses %s before connecting', async (_name, options) => {
    await expect(process().connect('p').attach(options as never)).rejects.toBeInstanceOf(BadRequestError)
    expect(FakeSocket.created).toHaveLength(0)
  })

  it.each([
    [1008, 'invalid cursor'],
    [1006, ''],
    [1011, 'internal error'],
  ])('ends the readable with ConnectionError on close %d', async (code, reason) => {
    // Given
    const pending = process().connect('p').attach({ cursor: 'c1' })
    const socket = await nextSocket()
    socket.accept()
    const connection = await pending
    // When
    socket.message('partial')
    socket.serverClose(code, reason)
    // Then
    const iterator = connection.readable[Symbol.asyncIterator]()
    await expect(iterator.next()).resolves.toMatchObject({ done: false })
    const failure = iterator.next()
    await expect(failure).rejects.toBeInstanceOf(ConnectionError)
    await expect(failure).rejects.toThrow(`WebSocket close ${code}`)
    if (reason) await expect(failure).rejects.toThrow(reason)
    await expect(iterator.next()).resolves.toMatchObject({ done: true })
    expect(get).not.toHaveBeenCalled()
  })

  it('rejects a read that is already waiting when the connection is lost', async () => {
    // Given
    const pending = process().connect('p').attach()
    const socket = await nextSocket()
    socket.accept()
    const connection = await pending
    const read = connection.readable[Symbol.asyncIterator]().next()
    // When
    socket.serverClose(1006)
    // Then
    await expect(read).rejects.toBeInstanceOf(ConnectionError)
  })

  it('ends normally when the caller closes the connection', async () => {
    // Given
    const pending = process().connect('p').attach({ cursor: 'c1' })
    const socket = await nextSocket()
    socket.accept()
    const connection = await pending
    // When
    connection.close()
    // Then
    await expect(readAll(connection)).resolves.toBe('')
    expect(get).not.toHaveBeenCalled()
  })

  describe('a refused connection', () => {
    async function refused(event: 'error' | 'close'): Promise<unknown> {
      const pending = process().connect('p').attach().catch((error: unknown) => error)
      const socket = await nextSocket()
      socket.emit(event, { code: 1006, reason: '' })
      return pending
    }

    it.each(['error', 'close'] as const)('raises the process\'s own error after %s', async (event) => {
      // Given
      get.mockRejectedValueOnce(createDaytonaError('process not found', 404, 'PROCESS_NOT_FOUND', 'DAYTONA_DAEMON'))
      // When
      const error = await refused(event)
      // Then
      expect(error).toBeInstanceOf(ProcessNotFoundError)
      expect((error as { cause?: unknown }).cause).toBeInstanceOf(ConnectionError)
      expect(get.mock.calls.map((call) => call[0])).toEqual(['/processes/p'])
    })

    it('keeps the cause the process\'s own error already has', async () => {
      const own = new Error('network detail')
      get.mockRejectedValueOnce(createDaytonaError('forbidden', 403, 'FORBIDDEN', 'DAYTONA_PROXY', { cause: own }))
      const error = await refused('error')
      expect((error as { cause?: unknown }).cause).toBe(own)
    })

    it('raises UnsupportedOperationError for a process that is not a PTY', async () => {
      get.mockResolvedValueOnce(ptyRecord('session'))
      await expect(refused('error')).resolves.toBeInstanceOf(UnsupportedOperationError)
    })

    it('keeps the ConnectionError when the process is a PTY', async () => {
      get.mockResolvedValueOnce(ptyRecord())
      await expect(refused('error')).resolves.toBeInstanceOf(ConnectionError)
    })

    it('keeps the ConnectionError when the process cannot be read either', async () => {
      get.mockRejectedValueOnce(new ConnectionError('offline'))
      const error = await refused('close')
      expect(error).toBeInstanceOf(ConnectionError)
      expect((error as Error).message).toBe('WebSocket closed before the attach completed')
    })

    it('keeps the ConnectionError when reading the process fails with a server error', async () => {
      get.mockRejectedValueOnce(createDaytonaError('unavailable', 503, 'SERVICE_UNAVAILABLE', 'DAYTONA_PROXY'))
      await expect(refused('error')).resolves.toBeInstanceOf(ConnectionError)
    })

    it('reads the process once when both error and close fire', async () => {
      get.mockResolvedValueOnce(ptyRecord())
      const pending = process().connect('p').attach().catch((error: unknown) => error)
      const socket = await nextSocket()
      socket.emit('error')
      socket.emit('close', { code: 1006, reason: '' })
      await expect(pending).resolves.toBeInstanceOf(ConnectionError)
      expect(get).toHaveBeenCalledTimes(1)
    })

    it('deletes a started PTY whose connection is refused', async () => {
      get.mockResolvedValueOnce(page('c1', false)).mockResolvedValueOnce(ptyRecord())
      const pending = pty().attach().catch((error: unknown) => error)
      const socket = await nextSocket()
      socket.emit('error')
      await expect(pending).resolves.toBeInstanceOf(ConnectionError)
      expect(remove).toHaveBeenCalledWith('/processes/p')
    })
  })
})
