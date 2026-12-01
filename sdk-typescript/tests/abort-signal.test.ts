/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// `signal` on commands, code runs and git remote calls: an abort ends the
// call (the in-flight request is closed and nothing more is sent) and the call
// rejects with the signal's reason. Every test runs against a real HTTP server.

import { createServer } from 'node:http'
import type { IncomingMessage, Server, ServerResponse } from 'node:http'
import { once } from 'node:events'
import { INTERNAL } from '../src/v2/internal'
import { HttpTransport } from '../src/v2/http'
import { GitService } from '../src/v2/Git'
import { InterpreterService } from '../src/v2/Interpreter'
import { ProcessService } from '../src/v2/Process'

jest.setTimeout(20_000)

interface Seen {
  readonly method: string
  readonly path: string
  /** Resolves when the client closes the connection before the server answered. */
  readonly closedEarly: Promise<void>
}

type Handler = (request: IncomingMessage, response: ServerResponse) => boolean

let server: Server
let base: string
let seen: Seen[] = []
let handle: Handler = () => false

beforeAll(async () => {
  server = createServer((request, response) => {
    const closedEarly = new Promise<void>((resolve) => {
      response.on('close', () => {
        if (!response.writableEnded) resolve()
      })
    })
    seen.push({ method: request.method ?? '', path: (request.url ?? '').split('?')[0], closedEarly })
    request.resume()
    // A request no handler answers is held until the client gives up.
    handle(request, response)
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const address = server.address()
  if (address === null || typeof address === 'string') throw new TypeError('expected TCP address')
  base = `http://127.0.0.1:${address.port}`
})

afterAll(async () => {
  server.closeAllConnections()
  await new Promise<void>((resolve) => server.close(() => resolve()))
})

beforeEach(() => {
  seen = []
  handle = () => false
})

function json(response: ServerResponse, status: number, body: unknown): true {
  response.writeHead(status, { 'Content-Type': 'application/json' })
  response.end(JSON.stringify(body))
  return true
}

function processWire(state: 'running' | 'terminal', overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'proc', kind: 'exec', state, cwd: '/', stdin: 'closed', keepLogs: 'on_exit_ttl',
    createdAt: '2026-01-01T00:00:00Z', truncatedHead: false, ...overrides,
  }
}

const transport = (): HttpTransport => new HttpTransport(base, 't', 10_000)
const processes = (): ProcessService => new ProcessService(INTERNAL, transport(), 'sbx')

/** Abort once the server has seen `count` requests. */
async function abortAfterRequests(controller: AbortController, count: number, reason?: unknown): Promise<void> {
  for (let i = 0; i < 400 && seen.length < count; i++) await new Promise((resolve) => setTimeout(resolve, 5))
  controller.abort(reason)
}

async function expectAborted(call: Promise<unknown>, reason?: Error): Promise<number> {
  const startedAt = Date.now()
  const error = await call.then(() => undefined, (failure: unknown) => failure)
  if (reason === undefined) expect(error).toMatchObject({ name: 'AbortError' })
  else expect(error).toBe(reason)
  return Date.now() - startedAt
}

describe('signal', () => {
  it('closes the held start request of process.run() and sends nothing more', async () => {
    const controller = new AbortController()
    const call = processes().run('sleep 100', { signal: controller.signal })
    void abortAfterRequests(controller, 1)
    expect(await expectAborted(call)).toBeLessThan(5_000)
    await seen[0].closedEarly
    expect(seen.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /processes'])
  })

  it('closes a process.run() wait round and rejects with a custom reason', async () => {
    handle = (request, response) => request.method === 'POST' && json(response, 200, processWire('running'))
    const controller = new AbortController()
    const reason = new Error('stopped by the user')
    const call = processes().run('sleep 100', { signal: controller.signal })
    void abortAfterRequests(controller, 2, reason)
    await expectAborted(call, reason)
    await seen[1].closedEarly
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(seen.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /processes', 'GET /processes/proc/wait'])
  })

  it('sends no request for an already aborted signal', async () => {
    const controller = new AbortController()
    controller.abort()
    const service = processes()
    const session = service.connectSession('sess')
    const interpreter = new InterpreterService(INTERNAL, transport(), 'sbx')
    const git = new GitService(INTERNAL, transport())
    const handle = service.connect('proc')
    for (const call of [
      service.run('true', { signal: controller.signal }),
      session.run('true', { signal: controller.signal }),
      interpreter.run('1', { signal: controller.signal }),
      interpreter.run('1', { isolated: true, signal: controller.signal }),
      interpreter.connectContext('ctx', 'python').run('1', { signal: controller.signal }),
      git.clone('https://example.invalid/r.git', { path: '/r', signal: controller.signal }),
      git.pull('/r', { signal: controller.signal }),
      git.push('/r', { signal: controller.signal }),
      handle.wait({ signal: controller.signal }),
      handle.logs({ signal: controller.signal }),
    ]) {
      await expectAborted(call)
    }
    expect(seen).toEqual([])
  })

  it('rejects with an AbortError for a reason that is not an Error', async () => {
    const controller = new AbortController()
    controller.abort('stop')
    await expect(processes().run('true', { signal: controller.signal })).rejects.toMatchObject({ name: 'AbortError' })
    expect(seen).toEqual([])
  })

  it('refuses a signal that is not an AbortSignal before any request', async () => {
    const service = processes()
    const git = new GitService(INTERNAL, transport())
    for (const call of [
      service.run('true', { signal: {} as AbortSignal }),
      new InterpreterService(INTERNAL, transport(), 'sbx').run('1', { signal: 'stop' as unknown as AbortSignal }),
      git.pull('/r', { signal: null as unknown as AbortSignal }),
      service.connect('proc').wait({ signal: 1 as unknown as AbortSignal }),
    ]) {
      await expect(call).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: 'signal must be an AbortSignal' })
    }
    expect(seen).toEqual([])
  })

  it('ends streamLogs() with the signal\'s reason, and checks the signal first', async () => {
    handle = (_request, response) => {
      response.writeHead(200, { 'Content-Type': 'text/event-stream' })
      response.write('id: 1\nevent: log\ndata: {"cursor":"1","channel":"stdout","data":"hi","timestamp":1}\n\n')
      return true
    }
    const controller = new AbortController()
    const reason = new Error('stopped by the user')
    const seenEvents: string[] = []
    const consume = async (): Promise<void> => {
      for await (const event of processes().connect('proc').streamLogs({ signal: controller.signal })) {
        seenEvents.push(event.type)
        controller.abort(reason)
      }
    }
    await expectAborted(consume(), reason)
    expect(seenEvents).toEqual(['log'])
    await seen[0].closedEarly
    seen = []
    const stream = processes().connect('proc').streamLogs({ signal: {} as AbortSignal })[Symbol.asyncIterator]()
    await expect(stream.next()).rejects.toMatchObject({ statusCode: 400, message: 'signal must be an AbortSignal' })
    expect(seen).toEqual([])
  })

  it('closes a session.run() request', async () => {
    const controller = new AbortController()
    const call = processes().connectSession('sess').run('sleep 100', { signal: controller.signal })
    void abortAfterRequests(controller, 1)
    await expectAborted(call)
    await seen[0].closedEarly
  })

  it('stops a ProcessHandle.wait() without retrying the closed round', async () => {
    const controller = new AbortController()
    const call = processes().connect('proc').wait({ signal: controller.signal })
    void abortAfterRequests(controller, 1)
    await expectAborted(call)
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(seen.map((request) => request.path)).toEqual(['/processes/proc/wait'])
  })

  it('closes the code request of interpreter.run() and of an explicit context', async () => {
    const interpreter = new InterpreterService(INTERNAL, transport(), 'sbx')
    for (const run of [
      (signal: AbortSignal) => interpreter.run('import time; time.sleep(100)', { signal }),
      (signal: AbortSignal) => interpreter.connectContext('ctx', 'python').run('import time; time.sleep(100)', { signal }),
    ]) {
      seen = []
      const controller = new AbortController()
      const call = run(controller.signal)
      void abortAfterRequests(controller, 1)
      await expectAborted(call)
      await seen[0].closedEarly
    }
  })

  it('removes an aborted run from its context queue, and the queue keeps going', async () => {
    let answerFirst: (() => void) | undefined
    handle = (request, response) => {
      if (request.method !== 'POST') return false
      answerFirst = () => json(response, 200, processWire('running', { kind: 'code' }))
      return true
    }
    const context = new InterpreterService(INTERNAL, transport(), 'sbx').connectContext('ctx', 'python')
    const first = context.run('1')
    for (let i = 0; i < 400 && answerFirst === undefined; i++) await new Promise((resolve) => setTimeout(resolve, 5))
    const controller = new AbortController()
    const queued = context.run('2', { signal: controller.signal })
    controller.abort()
    await expectAborted(queued)
    // The aborted run never reached the sandbox.
    expect(seen.filter((request) => request.method === 'POST')).toHaveLength(1)
    handle = (request, response) => {
      if (request.method === 'POST') return json(response, 200, processWire('running', { kind: 'code' }))
      if ((request.url ?? '').includes('/wait')) return json(response, 200, { reason: 'exited', exitCode: 0 })
      return json(response, 200, { frames: [], nextCursor: '0', truncatedHead: false, eof: true })
    }
    answerFirst?.()
    await expect(first).resolves.toMatchObject({ process: { reason: 'exited', exitCode: 0 } })
    await expect(context.run('3')).resolves.toMatchObject({ process: { reason: 'exited', exitCode: 0 } })
  })

  it('closes git clone, pull and push requests', async () => {
    const git = new GitService(INTERNAL, transport())
    for (const call of [
      (signal: AbortSignal) => git.clone('https://example.invalid/r.git', { path: '/r', signal }),
      (signal: AbortSignal) => git.pull('/r', { signal }),
      (signal: AbortSignal) => git.push('/r', { signal }),
    ]) {
      seen = []
      const controller = new AbortController()
      const pending = call(controller.signal)
      void abortAfterRequests(controller, 1)
      await expectAborted(pending)
      await seen[0].closedEarly
    }
  })

  it('leaves calls without a signal unchanged', async () => {
    handle = (request, response) => {
      if (request.method === 'POST') return json(response, 200, processWire('terminal', { exitCode: 0, reason: 'exited', logs: { frames: [{ cursor: '1', channel: 'stdout', data: 'hi', timestamp: 1 }], nextCursor: '1', truncatedHead: false, eof: true } }))
      return false
    }
    await expect(processes().run('echo hi')).resolves.toMatchObject({ exitCode: 0, stdout: 'hi' })
    expect(seen).toHaveLength(1)
  })
})
