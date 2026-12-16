// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as http from 'http'
import type { AddressInfo } from 'net'
import { WebSocketServer } from 'ws'

import { Configuration, ProcessApi } from '@daytona/toolbox-api-client'

import { Process } from '../Process'
import { DaytonaInvalidArgumentError } from '../errors/DaytonaError'
import { pathSegment } from '../utils/PathSegment'

const SANDBOX = 'sandbox-a'
const PREFIX = `/toolbox/${SANDBOX}/`

type Toolbox = {
  basePath: string
  /** Request targets (path and query) as received, WebSocket upgrades included. */
  requests: string[]
  close: () => Promise<void>
}

/**
 * Loopback toolbox proxy: records every request target, answers WebSocket
 * upgrades (a PTY `connected` control message, or an empty log stream) and
 * plain requests with `body`.
 */
function startToolbox(body: object = {}): Promise<Toolbox> {
  const requests: string[] = []
  const server = http.createServer((req, res) => {
    requests.push(req.url ?? '')
    req.resume()
    req.on('end', () => {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(body))
    })
  })
  const wss = new WebSocketServer({ server })
  wss.on('connection', (socket, req) => {
    requests.push(req.url ?? '')
    if ((req.url ?? '').endsWith('/connect')) {
      socket.send(JSON.stringify({ type: 'control', status: 'connected' }))
    } else {
      socket.close(1000)
    }
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address() as AddressInfo
      resolve({
        basePath: `http://127.0.0.1:${port}/toolbox/${SANDBOX}`,
        requests,
        close: () =>
          new Promise((done) => {
            for (const client of wss.clients) client.terminate()
            wss.close()
            server.close(() => done())
          }),
      })
    })
  })
}

function processFor(basePath: string): Process {
  const cfg = new Configuration({ basePath, baseOptions: { headers: {} } })
  return new Process(cfg, new ProcessApi(cfg), async () => 'preview-token', 'python')
}

const encoded = (id: string) =>
  encodeURIComponent(id).replace(/[!'()*]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`)

// Ids that are not one path segment as given.
const unsafeIds = [
  '../../../sandbox-b/process/pty/x',
  '../../../../../sandbox-b/process/session/s/command/c',
  '..%2F..%2F..%2Fsandbox-b',
  'x/../../..',
  'x?follow=false',
  'x#frag',
  'a b',
]
const refusedIds = ['', '.', '..', ' ', '\u00a0']

describe('Process hand-built toolbox URLs keep ids in one path segment', () => {
  let toolbox: Toolbox

  afterEach(async () => {
    await toolbox?.close()
  })

  it.each(unsafeIds)('connectPty(%j) stays under the sandbox prefix and resize/kill reuse the id', async (id) => {
    toolbox = await startToolbox({ id, cols: 100, rows: 30 })
    const process = processFor(toolbox.basePath)

    const handle = await process.connectPty(id, { onData: () => undefined })
    await handle.resize(100, 30)
    await handle.kill()
    await handle.disconnect()

    expect(toolbox.requests).toEqual([
      `${PREFIX}process/pty/${encoded(id)}/connect`,
      `${PREFIX}process/pty/${encoded(id)}/resize`,
      `${PREFIX}process/pty/${encoded(id)}`,
    ])
  })

  it.each(unsafeIds)('streaming getSessionCommandLogs(%j, …) stays under the sandbox prefix', async (id) => {
    toolbox = await startToolbox()
    const process = processFor(toolbox.basePath)

    await process.getSessionCommandLogs(
      id,
      id,
      () => undefined,
      () => undefined,
    )

    expect(toolbox.requests).toEqual([
      `${PREFIX}process/session/${encoded(id)}/command/${encoded(id)}/logs?follow=true`,
    ])
  })

  it.each(unsafeIds)(
    'a command id returned by the toolbox (%j) is streamed under the sandbox prefix',
    async (cmdId) => {
      toolbox = await startToolbox({ cmdId })
      const process = processFor(toolbox.basePath)

      const { cmdId: returned } = await process.executeSessionCommand('s1', { command: 'echo', runAsync: true })
      await process.getSessionCommandLogs(
        's1',
        returned as string,
        () => undefined,
        () => undefined,
      )

      expect(toolbox.requests).toEqual([
        `${PREFIX}process/session/s1/exec`,
        `${PREFIX}process/session/s1/command/${encoded(cmdId)}/logs?follow=true`,
      ])
    },
  )

  it.each(unsafeIds)('a PTY id listed by the toolbox (%j) is connected under the sandbox prefix', async (id) => {
    toolbox = await startToolbox({ sessions: [{ id }] })
    const process = processFor(toolbox.basePath)

    const [session] = await process.listPtySessions()
    const handle = await process.connectPty(session.id, { onData: () => undefined })
    await handle.disconnect()

    expect(toolbox.requests).toEqual([`${PREFIX}process/pty`, `${PREFIX}process/pty/${encoded(id)}/connect`])
  })

  it.each(refusedIds)('refuses %j before any request', async (id) => {
    toolbox = await startToolbox()
    const process = processFor(toolbox.basePath)

    await expect(process.connectPty(id, { onData: () => undefined })).rejects.toBeInstanceOf(
      DaytonaInvalidArgumentError,
    )
    await expect(
      process.getSessionCommandLogs(
        id,
        'c1',
        () => undefined,
        () => undefined,
      ),
    ).rejects.toBeInstanceOf(DaytonaInvalidArgumentError)
    await expect(
      process.getSessionCommandLogs(
        's1',
        id,
        () => undefined,
        () => undefined,
      ),
    ).rejects.toBeInstanceOf(DaytonaInvalidArgumentError)
    await expect(process.getSessionCommandLogs(id, 'c1')).rejects.toBeInstanceOf(DaytonaInvalidArgumentError)
    await expect(process.getSessionCommandLogs('s1', id)).rejects.toBeInstanceOf(DaytonaInvalidArgumentError)
    await expect(process.createPty({ id, onData: () => undefined })).rejects.toBeInstanceOf(DaytonaInvalidArgumentError)
    expect(toolbox.requests).toEqual([])
  })

  it.each(refusedIds)(
    'refuses %j in every generated-client call that takes a session, command or PTY id',
    async (id) => {
      toolbox = await startToolbox()
      const process = processFor(toolbox.basePath)
      const calls: Array<[string, () => Promise<unknown>]> = [
        ['createSession', () => process.createSession(id)],
        ['getSession', () => process.getSession(id)],
        ['getSessionCommand(session)', () => process.getSessionCommand(id, 'c1')],
        ['getSessionCommand(command)', () => process.getSessionCommand('s1', id)],
        ['executeSessionCommand', () => process.executeSessionCommand(id, { command: 'echo' })],
        ['sendSessionCommandInput(session)', () => process.sendSessionCommandInput(id, 'c1', 'x')],
        ['sendSessionCommandInput(command)', () => process.sendSessionCommandInput('s1', id, 'x')],
        ['deleteSession', () => process.deleteSession(id)],
        ['getPtySessionInfo', () => process.getPtySessionInfo(id)],
        ['killPtySession', () => process.killPtySession(id)],
        ['resizePtySession', () => process.resizePtySession(id, 80, 24)],
      ]

      const outcomes: Record<string, string> = {}
      for (const [name, call] of calls) {
        outcomes[name] = await call().then(
          () => 'resolved',
          (e: unknown) => (e instanceof DaytonaInvalidArgumentError ? 'refused' : String(e)),
        )
      }
      expect(outcomes).toEqual(Object.fromEntries(calls.map(([name]) => [name, 'refused'])))
      expect(toolbox.requests).toEqual([])
    },
  )

  it.each(refusedIds)('refuses a toolbox-returned id %j before the follow-up request', async (id) => {
    toolbox = await startToolbox({ cmdId: id, sessions: [{ id }] })
    const process = processFor(toolbox.basePath)

    const { cmdId } = await process.executeSessionCommand('s1', { command: 'echo', runAsync: true })
    await expect(
      process.getSessionCommandLogs(
        's1',
        cmdId as string,
        () => undefined,
        () => undefined,
      ),
    ).rejects.toBeInstanceOf(DaytonaInvalidArgumentError)
    await expect(process.getSessionCommandLogs('s1', cmdId as string)).rejects.toBeInstanceOf(
      DaytonaInvalidArgumentError,
    )
    const [session] = await process.listPtySessions()
    await expect(process.connectPty(session.id, { onData: () => undefined })).rejects.toBeInstanceOf(
      DaytonaInvalidArgumentError,
    )

    expect(toolbox.requests).toEqual([`${PREFIX}process/session/s1/exec`, `${PREFIX}process/pty`])
  })

  it('refuses a non-string id and an unpaired surrogate before any request', async () => {
    toolbox = await startToolbox()
    const process = processFor(toolbox.basePath)

    await expect(process.connectPty(undefined as unknown as string, { onData: () => undefined })).rejects.toThrow(
      'sessionId must be a string',
    )
    await expect(process.connectPty('a\ud800', { onData: () => undefined })).rejects.toThrow(
      'sessionId must not contain a surrogate code point',
    )
    expect(toolbox.requests).toEqual([])
  })

  it('percent-encodes every reserved character, spaces as %20', async () => {
    toolbox = await startToolbox()
    const process = processFor(toolbox.basePath)

    const handle = await process.connectPty("a b+/?#%~!'()*", { onData: () => undefined })
    await handle.disconnect()

    expect(toolbox.requests).toEqual([`${PREFIX}process/pty/a%20b%2B%2F%3F%23%25~%21%27%28%29%2A/connect`])
  })

  it('keeps plain ids unchanged', async () => {
    toolbox = await startToolbox()
    const process = processFor(toolbox.basePath)

    const handle = await process.connectPty('my-pty_1.0~x', { onData: () => undefined })
    await handle.disconnect()
    await process.getSessionCommandLogs(
      'sess-1',
      '3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b',
      () => undefined,
      () => undefined,
    )

    expect(toolbox.requests).toEqual([
      `${PREFIX}process/pty/my-pty_1.0~x/connect`,
      `${PREFIX}process/session/sess-1/command/3f2c9a1e-0b7d-4a43-9f0e-1c2d3e4f5a6b/logs?follow=true`,
    ])
  })
})

describe('pathSegment whitespace rule (the same set in every SDK)', () => {
  // Python's str.isspace() set.
  const space = [
    0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680, 0x2000, 0x2001, 0x2002, 0x2003,
    0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000,
  ]

  it.each([...space.map((c) => String.fromCharCode(c)), '\u3000\u2028\t'])('refuses %j', (id) => {
    expect(() => pathSegment(id, 'id')).toThrow(new DaytonaInvalidArgumentError('id must be a non-empty string'))
  })

  it.each([
    ['\ufeff', '%EF%BB%BF'],
    ['\u200b', '%E2%80%8B'],
    ['\u180e', '%E1%A0%8E'],
    [' x\u0085', '%20x%C2%85'],
  ])('encodes %j', (id, expected) => {
    expect(pathSegment(id, 'id')).toBe(expected)
  })
})
