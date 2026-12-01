/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// `signal` on commands, code runs and git remote calls: an abort ends the
// call (the in-flight request is closed and nothing more is sent) and the call
// rejects with the SDK's cancellation error (499, REQUEST_CANCELLED, SDK, the
// signal's reason as `cause`), whichever request the abort lands in. Every
// test runs against a real HTTP server.

import { createServer } from 'node:http'
import type { IncomingMessage, Server, ServerResponse } from 'node:http'
import { getEventListeners, once } from 'node:events'
import { INTERNAL } from '../src/v2/internal'
import { DaytonaError } from '../src/v2/errors/DaytonaError'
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
/** Wakes the waiters of {@link arrived} on every request. */
const arrivals = new Set<() => void>()

beforeAll(async () => {
  server = createServer((request, response) => {
    const closedEarly = new Promise<void>((resolve) => {
      response.on('close', () => {
        if (!response.writableEnded) resolve()
      })
    })
    seen.push({ method: request.method ?? '', path: (request.url ?? '').split('?')[0], closedEarly })
    for (const wake of arrivals) wake()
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

/** Resolves once the server has received `count` requests; fails the test, naming them, if it has not within 5 s. */
async function arrived(count: number): Promise<void> {
  if (seen.length >= count) return
  let wake: (() => void) | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    await new Promise<void>((resolve, reject) => {
      wake = () => { if (seen.length >= count) resolve() }
      arrivals.add(wake)
      timer = setTimeout(() => reject(new Error(`the server received ${seen.length} of ${count} expected requests: ${JSON.stringify(seen.map((request) => `${request.method} ${request.path}`))}`)), 5_000)
    })
  } finally {
    if (wake !== undefined) arrivals.delete(wake)
    clearTimeout(timer)
  }
}

/** Abort as soon as the server has received `count` requests; resolves to when it aborted. */
async function abortAfterRequests(controller: AbortController, count: number, reason?: unknown): Promise<number> {
  await arrived(count)
  const abortedAt = Date.now()
  controller.abort(reason)
  return abortedAt
}

/**
 * How long a call may take to reject after its abort. Every transport here
 * times a request out after 10 s, which `abortAware` would also turn into the
 * cancellation error, so a request that ignored the signal ends after this.
 */
const ABORT_BOUND_MS = 5_000

/**
 * The call rejects with `what`'s cancellation error, whose cause is the
 * signal's reason, within {@link ABORT_BOUND_MS} of the abort: `aborting`
 * (from {@link abortAfterRequests}) for an abort during the call, else a
 * signal aborted before it.
 */
async function expectAborted(call: Promise<unknown>, what: string, options: { readonly reason?: unknown; readonly aborting?: Promise<number> } = {}): Promise<number> {
  const { reason, aborting } = options
  const startedAt = Date.now()
  // Fails the test first when the expected request never arrived.
  const abortedAt = aborting === undefined ? startedAt : await aborting
  const error = await call.then(() => undefined, (failure: unknown) => failure)
  const elapsed = Date.now() - abortedAt
  expect(elapsed).toBeLessThan(ABORT_BOUND_MS)
  expect(error).toBeInstanceOf(DaytonaError)
  expect(error).toMatchObject({ message: `${what} cancelled`, statusCode: 499, code: 'REQUEST_CANCELLED', source: 'SDK' })
  const cause = (error as DaytonaError).cause
  if (reason === undefined) expect(cause).toMatchObject({ name: 'AbortError' })
  else expect(cause).toBe(reason)
  return elapsed
}

/** Answer by method and path; `undefined` holds the request. */
function routes(table: Record<string, unknown>): Handler {
  return (request, response) => {
    const body = table[`${request.method} ${(request.url ?? '').split('?')[0]}`]
    return body === undefined ? false : json(response, 200, body)
  }
}

const runningCode = processWire('running', { kind: 'code' })
const eofPage = { frames: [], nextCursor: '0', truncatedHead: false, eof: true }

describe('signal', () => {
  it('closes the held start request of process.run() and sends nothing more', async () => {
    const controller = new AbortController()
    const call = processes().run('sleep 100', { signal: controller.signal })
    const aborting = abortAfterRequests(controller, 1)
    await expectAborted(call, 'process run', { aborting })
    await seen[0].closedEarly
    expect(seen.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /processes'])
  })

  it('closes a process.run() wait round and rejects with a custom reason', async () => {
    handle = (request, response) => request.method === 'POST' && json(response, 200, processWire('running'))
    const controller = new AbortController()
    const reason = new Error('stopped by the user')
    const call = processes().run('sleep 100', { signal: controller.signal })
    const aborting = abortAfterRequests(controller, 2, reason)
    await expectAborted(call, 'process run', { reason, aborting })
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
    for (const [call, what] of [
      [service.run('true', { signal: controller.signal }), 'process run'],
      [session.run('true', { signal: controller.signal }), 'session run'],
      [interpreter.run('1', { signal: controller.signal }), 'interpreter run'],
      [interpreter.run('1', { isolated: true, signal: controller.signal }), 'interpreter run'],
      [interpreter.connectContext('ctx', 'python').run('1', { signal: controller.signal }), 'interpreter run'],
      [git.clone('https://example.invalid/r.git', { path: '/r', signal: controller.signal }), 'git clone'],
      [git.pull('/r', { signal: controller.signal }), 'git pull'],
      [git.push('/r', { signal: controller.signal }), 'git push'],
      [handle.wait({ signal: controller.signal }), 'process wait'],
      [handle.logs({ signal: controller.signal }), 'process log read'],
    ] as const) {
      await expectAborted(call, what)
    }
    expect(seen).toEqual([])
  })

  it('keeps a reason that is not an Error as the cause', async () => {
    const controller = new AbortController()
    controller.abort('stop')
    await expectAborted(processes().run('true', { signal: controller.signal }), 'process run', { reason: 'stop' })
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

  it('ends streamLogs() with the runtime\'s AbortError, as before, and checks the signal first', async () => {
    handle = (_request, response) => {
      response.writeHead(200, { 'Content-Type': 'text/event-stream' })
      response.write('id: 1\nevent: log\ndata: {"cursor":"1","channel":"stdout","data":"hi","timestamp":1}\n\n')
      return true
    }
    const controller = new AbortController()
    const seenEvents: string[] = []
    const consume = async (): Promise<void> => {
      for await (const event of processes().connect('proc').streamLogs({ signal: controller.signal })) {
        seenEvents.push(event.type)
        controller.abort()
      }
    }
    await expect(consume()).rejects.toMatchObject({ name: 'AbortError' })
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
    const aborting = abortAfterRequests(controller, 1)
    await expectAborted(call, 'session run', { aborting })
    await seen[0].closedEarly
  })

  it('stops a ProcessHandle.wait() without retrying the closed round', async () => {
    const controller = new AbortController()
    const call = processes().connect('proc').wait({ signal: controller.signal })
    const aborting = abortAfterRequests(controller, 1)
    await expectAborted(call, 'process wait', { aborting })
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
      const aborting = abortAfterRequests(controller, 1)
      await expectAborted(call, 'interpreter run', { aborting })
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
    await arrived(1)
    expect(answerFirst).toBeDefined()
    const controller = new AbortController()
    const queued = context.run('2', { signal: controller.signal })
    controller.abort()
    await expectAborted(queued, 'interpreter run')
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
    for (const [call, what] of [
      [(signal: AbortSignal) => git.clone('https://example.invalid/r.git', { path: '/r', signal }), 'git clone'],
      [(signal: AbortSignal) => git.pull('/r', { signal }), 'git pull'],
      [(signal: AbortSignal) => git.push('/r', { signal }), 'git push'],
    ] as const) {
      seen = []
      const controller = new AbortController()
      const pending = call(controller.signal)
      const aborting = abortAfterRequests(controller, 1)
      await expectAborted(pending, what, { aborting })
      await seen[0].closedEarly
    }
  })

  it('closes git requests that have their own timeoutSeconds, finite or none', async () => {
    const git = new GitService(INTERNAL, transport())
    // 12 s: a request that ignored the signal would end at its own deadline,
    // well after the 5 s bound and before jest's 20 s test timeout.
    for (const timeoutSeconds of [12, 0]) {
      for (const [call, what] of [
        [(signal: AbortSignal) => git.clone('https://example.invalid/r.git', { path: '/r', timeoutSeconds, signal }), 'git clone'],
        [(signal: AbortSignal) => git.pull('/r', { timeoutSeconds, signal }), 'git pull'],
        [(signal: AbortSignal) => git.push('/r', { timeoutSeconds, signal }), 'git push'],
      ] as const) {
        seen = []
        const controller = new AbortController()
        const pending = call(controller.signal)
        const aborting = abortAfterRequests(controller, 1)
        await expectAborted(pending, what, { aborting })
        await seen[0].closedEarly
      }
    }
  })

  it('ends a wait for the sandbox credential and for its refresh after a 401', async () => {
    // A sandbox transport mints its bearer before each request; this mint never settles.
    let mints = 0
    const minting = new HttpTransport(base, undefined, 10_000, {
      auth: { bearer: () => { mints += 1; return new Promise<string>(() => undefined) }, onUnauthorized: async () => undefined },
    })
    const service = new ProcessService(INTERNAL, minting, 'sbx')
    const controller = new AbortController()
    const call = service.run('true', { signal: controller.signal })
    for (let i = 0; i < 100 && mints === 0; i++) await new Promise((resolve) => setTimeout(resolve, 1))
    expect(mints).toBe(1)
    const abortedAt = Date.now()
    controller.abort()
    await expectAborted(call, 'process run', { aborting: Promise.resolve(abortedAt) })
    expect(seen).toEqual([])
    // A refresh after a 401 is cut short the same way.
    handle = (_request, response) => json(response, 401, { code: 'UNAUTHORIZED', message: 'expired', source: 'DAYTONA_PROXY' })
    let refreshes = 0
    const refreshing = new HttpTransport(base, undefined, 10_000, {
      auth: { bearer: async () => 'old', onUnauthorized: () => { refreshes += 1; return new Promise<string>(() => undefined) } },
    })
    const second = new AbortController()
    const pending = new ProcessService(INTERNAL, refreshing, 'sbx').run('true', { signal: second.signal })
    await arrived(1)
    for (let i = 0; i < 1000 && refreshes === 0; i++) await new Promise((resolve) => setTimeout(resolve, 1))
    expect(refreshes).toBe(1)
    const refreshAbortedAt = Date.now()
    second.abort()
    await expectAborted(pending, 'process run', { aborting: Promise.resolve(refreshAbortedAt) })
    expect(seen).toHaveLength(1)
  })

  it('starts no credential work for an already aborted signal', async () => {
    let mints = 0
    const minting = new HttpTransport(base, undefined, 10_000, {
      auth: { bearer: async () => { mints += 1; return 'token' }, onUnauthorized: async () => undefined },
    })
    const controller = new AbortController()
    controller.abort()
    await expect(minting.get('/processes', { signal: controller.signal })).rejects.toMatchObject({ name: 'AbortError' })
    expect(mints).toBe(0)
    expect(seen).toEqual([])
  })

  it('leaves calls without a signal unchanged', async () => {
    handle = (request, response) => {
      if (request.method === 'POST') return json(response, 200, processWire('terminal', { exitCode: 0, reason: 'exited', logs: { frames: [{ cursor: '1', channel: 'stdout', data: 'hi', timestamp: 1 }], nextCursor: '1', truncatedHead: false, eof: true } }))
      return false
    }
    await expect(processes().run('echo hi')).resolves.toMatchObject({ exitCode: 0, stdout: 'hi' })
    expect(seen).toHaveLength(1)
  })

  describe('aborts landing after the first request', () => {
    /** Starts `call`, aborts once the server has seen `count` requests, and checks the last one was closed and nothing followed. */
    async function abortAt(count: number, what: string, call: (signal: AbortSignal) => Promise<unknown>): Promise<void> {
      const controller = new AbortController()
      const pending = call(controller.signal)
      const aborting = abortAfterRequests(controller, count)
      await expectAborted(pending, what, { aborting })
      await seen[count - 1].closedEarly
      await new Promise((resolve) => setTimeout(resolve, 50))
      expect(seen).toHaveLength(count)
    }

    it('a code run\'s wait, for a context-free and a context run (no interrupt is sent)', async () => {
      handle = routes({ 'POST /processes': runningCode })
      const interpreter = new InterpreterService(INTERNAL, transport(), 'sbx')
      await abortAt(2, 'interpreter run', (signal) => interpreter.run('1', { signal }))
      expect(seen.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /processes', 'GET /processes/proc/wait'])
      seen = []
      await abortAt(2, 'interpreter run', (signal) => interpreter.connectContext('ctx', 'python').run('1', { signal }))
      seen = []
      // With a budget: the abort lands in the bounded wait, long before the budget ends.
      await abortAt(2, 'interpreter run', (signal) => interpreter.run('1', { timeoutSeconds: 100, signal }))
    })

    it('a code run\'s log read', async () => {
      handle = routes({ 'POST /processes': runningCode, 'GET /processes/proc/wait': { reason: 'exited', exitCode: 0 } })
      const interpreter = new InterpreterService(INTERNAL, transport(), 'sbx')
      await abortAt(3, 'interpreter run', (signal) => interpreter.run('1', { signal }))
      expect(seen[2].path).toBe('/processes/proc/logs')
    })

    it('a bounded run()\'s wait', async () => {
      handle = routes({ 'POST /processes': processWire('running') })
      await abortAt(2, 'process run', (signal) => processes().run('sleep 100', { timeoutSeconds: 100, signal }))
      expect(seen[1].path).toBe('/processes/proc/wait')
    })

    it('a run()\'s log read, for a run() and a session.run()', async () => {
      // A terminal start response without inline logs: the output is read from the log.
      handle = routes({ 'POST /processes': processWire('terminal', { exitCode: 0, reason: 'exited' }) })
      await abortAt(2, 'process run', (signal) => processes().run('true', { signal }))
      expect(seen[1].path).toBe('/processes/proc/logs')
      seen = []
      await abortAt(2, 'session run', (signal) => processes().connectSession('sess').run('true', { signal }))
    })

    it('the process record read after a timed-out wait round', async () => {
      handle = routes({ 'GET /processes/proc/wait': { reason: 'timed_out' } })
      await abortAt(2, 'process wait', (signal) => processes().connect('proc').wait({ signal }))
      expect(seen[1].path).toBe('/processes/proc')
    })
  })

  describe('a long-lived signal keeps no abort listener', () => {
    it('after a queued code run starts and ends, and after one whose deadline passed in the queue', async () => {
      let release: (() => void) | undefined
      handle = (request, response) => {
        const route = `${request.method} ${(request.url ?? '').split('?')[0]}`
        if (route === 'POST /processes') return json(response, 200, runningCode)
        if (route === 'GET /processes/proc/wait') {
          if (release === undefined) {
            release = () => json(response, 200, { reason: 'exited', exitCode: 0 })
            return true
          }
          return json(response, 200, { reason: 'exited', exitCode: 0 })
        }
        return json(response, 200, eofPage)
      }
      const signal = new AbortController().signal
      const context = new InterpreterService(INTERNAL, transport(), 'sbx').connectContext('ctx', 'python')
      const first = context.run('1')
      await arrived(2)
      expect(release).toBeDefined()
      const expired = context.run('2', { signal, timeoutSeconds: 0.1 })
      const queued = context.run('3', { signal })
      await expect(expired).resolves.toMatchObject({ process: { reason: 'timed_out' } })
      expect(getEventListeners(signal, 'abort')).toHaveLength(1)
      release?.()
      await expect(first).resolves.toMatchObject({ process: { reason: 'exited' } })
      await expect(queued).resolves.toMatchObject({ process: { reason: 'exited' } })
      expect(getEventListeners(signal, 'abort')).toHaveLength(0)
    })
  })
})
