/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosInstance } from 'axios'
import { createSandbox as createSandboxRequest } from '../src/v2/clientCreate'
import { AuthenticationError, RequestTimeoutError, ServiceUnavailableError } from '../src/v2/errors/DaytonaError'
import { WaitHub } from '../src/v2/events'
import { createHttpClient } from '../src/v2/http'
import { createSandbox } from './helpers/sandbox'

// A sandbox wait asks the events socket once more before its budget ends. The
// stream answers each subscribe with a snapshot and then sends no transitions
// (its reconcile is minutes away). With min(15 s, budget / 4) of its budget
// left (±10%), a pending wait re-subscribes its id (the final check), so a
// sandbox that reaches the state mid-wait is seen within the budget with no
// HTTP read, and one that never does still times out. Only when no frame then
// arrives for min(the pong deadline, half the budget left), counted from when
// the re-subscribe went out, is the sandbox read, once, with a batched read.
// Timings are scaled down (the state is reached 400 ms in). The Python twin is
// tests/test_wait_final_read.py.

const ID = 'sbx-region-a'
const REACHED_AFTER_MS = 400

class ServerSandbox {
  movedAt: number | undefined
  constructor(readonly before: string, readonly after: string, readonly reachedAfterMs: number | undefined) {}
  move(): void { this.movedAt = Date.now() }
  status(): string {
    if (this.movedAt === undefined || this.reachedAfterMs === undefined) return this.before
    return Date.now() - this.movedAt >= this.reachedAfterMs ? this.after : this.before
  }
}

/** Answers every subscribe with a snapshot of the current state, and nothing else. */
class SnapshotOnlyWebSocket {
  readyState = 1
  onopen: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: Event) => void) | null = null
  onclose: ((ev: CloseEvent) => void) | null = null
  private version = 0
  /** How many subscribes it answers before it goes silent (undefined: all). */
  constructor(private readonly sandbox: ServerSandbox, private answers?: number) {}
  send(data: string): void {
    const frame = JSON.parse(data) as { type?: string; ids?: Array<{ id: string }> }
    if (frame.type !== 'subscribe') return
    if (this.answers !== undefined) {
      if (this.answers <= 0) return
      this.answers -= 1
    }
    for (const entry of frame.ids ?? []) {
      this.version += 1
      const snapshot = { type: 'snapshot', id: entry.id, status: this.sandbox.status(), version: this.version, error: null }
      // After the hub's subscribe continuation, as a server's frame arrives.
      setTimeout(() => this.onmessage?.({ data: JSON.stringify(snapshot) } as MessageEvent), 0)
    }
  }
  close(code = 1000): void {
    this.readyState = 3
    this.onclose?.({ code, reason: '', wasClean: true } as CloseEvent)
  }
}

const detail = (status: string) => ({
  id: ID, class: 'linux', name: ID, status, cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, port_map: [], region_id: 'region-a',
})

interface Harness {
  readonly api: AxiosInstance
  readonly hub: WaitHub
  readonly gets: Array<Record<string, unknown> | undefined>
  readonly sockets: () => number
}

function harness(sandbox: ServerSandbox, answers?: number): Harness {
  const api = createHttpClient('http://api.invalid', 'key')
  const gets: Array<Record<string, unknown> | undefined> = []
  jest.spyOn(api, 'get').mockImplementation(async (url, config) => {
    const params = config?.params as Record<string, unknown> | undefined
    gets.push(params)
    const read = detail(sandbox.status())
    if (url !== '/sandboxes/batch-wait') return { data: read, headers: {} }
    // A batched read answers only the sandbox it asks for, as the API does.
    const ids = String(params?.['ids'] ?? '').split(',')
    return { data: { sandboxes: ids.includes(ID) ? [read] : [] }, headers: {} }
  })
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    if (/\/events\/[^/]+\/ticket$/.test(url)) {
      return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    }
    sandbox.move()
    if (url === '/sandboxes') return { data: { id: ID, status: sandbox.status(), wait_cap_seconds: 0 }, headers: {} }
    return { data: {}, headers: {} }
  })
  jest.spyOn(api, 'delete').mockImplementation(async () => {
    sandbox.move()
    return { data: {}, headers: {} }
  })
  let sockets = 0
  const factory = () => {
    sockets += 1
    return new SnapshotOnlyWebSocket(sandbox, answers) as unknown as WebSocket
  }
  // The production reconcile (60 s) never fires within these budgets; the
  // pong deadline is scaled down with them, and no liveness ping is due.
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 60_000 }, factory, api, { pongDeadlineMs: 200, clientPingAfterMs: 60_000 })
  hub.attach()
  return { api, hub, gets, sockets: () => sockets }
}

const handle = (h: Harness) => createSandbox(ID, h.api, undefined, 'key', undefined, {}, undefined, undefined, h.hub)

type Call = (h: Harness) => Promise<unknown>
const LIFECYCLE: Array<[string, string, string, Call]> = [
  ['start', 'stopped', 'running', (h) => handle(h).start({ timeoutSeconds: 1 })],
  ['stop', 'running', 'stopped', (h) => handle(h).stop({ timeoutSeconds: 1 })],
  ['delete', 'deleting', 'deleted', (h) => handle(h).delete({ timeoutSeconds: 1 })],
]

let savedEnv: string | undefined
beforeEach(() => {
  savedEnv = process.env['DAYTONA_SANDBOX_EVENTS']
  process.env['DAYTONA_SANDBOX_EVENTS'] = '1'
})
afterEach(() => {
  jest.restoreAllMocks()
  if (savedEnv === undefined) delete process.env['DAYTONA_SANDBOX_EVENTS']
  else process.env['DAYTONA_SANDBOX_EVENTS'] = savedEnv
})

async function timed<T>(h: Harness, call: () => Promise<T>): Promise<{ result: T; elapsedMs: number }> {
  const started = Date.now()
  try {
    const result = await call()
    return { result, elapsedMs: Date.now() - started }
  } finally {
    await h.hub.detach()
    // The waits ran on the socket, not on the hub's polling fallback.
    expect(h.sockets()).toBeGreaterThanOrEqual(1)
  }
}

it.each(LIFECYCLE)('%s sees a state the stream never reports, within its budget', async (_verb, before, after, call) => {
  const h = harness(new ServerSandbox(before, after, REACHED_AFTER_MS))
  // On main this throws RequestTimeoutError at the deadline.
  await timed(h, () => call(h))
})

it.each(LIFECYCLE)('%s still times out when the state never comes', async (_verb, before, after, call) => {
  const h = harness(new ServerSandbox(before, after, undefined))
  const { result, elapsedMs } = await timed(h, () => call(h).then(() => undefined, (error: unknown) => error))
  expect(result).toBeInstanceOf(RequestTimeoutError)
  expect(result).toMatchObject({ source: 'SDK', code: 'REQUEST_TIMEOUT' })
  expect(elapsedMs).toBeGreaterThanOrEqual(900)
})

function createWithWait(h: Harness, waitSeconds: number) {
  return createSandboxRequest(
    { api: h.api, buildSandbox: (source, options) => createSandbox(source, h.api, undefined, 'key', undefined, options, undefined, undefined, h.hub) },
    { path: '/sandboxes', body: { wait_seconds: waitSeconds }, metadata: { autoDelete: false, waitSeconds, image: 'img', sandboxClass: 'linux' } },
  )
}

it('create returns the sandbox started when the stream never reports it', async () => {
  const h = harness(new ServerSandbox('pending', 'running', REACHED_AFTER_MS))
  // On main the handle comes back `creating` when the budget runs out.
  const { result } = await timed(h, () => createWithWait(h, 2))
  expect(result.state).toBe('started')
})

it('create still returns the handle when the sandbox never starts', async () => {
  const h = harness(new ServerSandbox('pending', 'running', undefined))
  const { result, elapsedMs } = await timed(h, () => createWithWait(h, 1))
  expect(result.state).toBe('creating')
  expect(elapsedMs).toBeGreaterThanOrEqual(900)
})

it('makes the final check a re-subscribe, not a read', async () => {
  const h = harness(new ServerSandbox('stopped', 'running', REACHED_AFTER_MS))
  const sandbox = handle(h)
  await timed(h, () => sandbox.start({ timeoutSeconds: 1 }))
  // start() sends its request with no read before it, and the final check is
  // a re-subscribe: no read at all.
  expect(h.gets).toHaveLength(0)
  expect(sandbox.state).toBe('started')
})

it('reads once in a batch when the socket stays silent after the final check', async () => {
  // The socket answers the first subscribe, then says nothing.
  const server = new ServerSandbox('booting', 'running', 300)
  const h = harness(server, 1)
  server.move()
  const sandbox = handle(h)
  await timed(h, () => sandbox.wait({ until: 'started', timeoutSeconds: 2 }))
  expect(sandbox.state).toBe('started')
  expect(h.gets).toHaveLength(1)
  // Unheld: the sandbox as it is now, with no target and no hold.
  expect(h.gets[0]?.['wait']).toBeUndefined()
  expect(h.gets[0]?.['wait_exact']).toBeUndefined()
  expect(h.gets[0]?.['timeout_ms']).toBeUndefined()
})

it('keeps the wait timeout when the final read fails', async () => {
  const h = harness(new ServerSandbox('booting', 'running', undefined), 1)
  const sandbox = handle(h)
  const get = jest.spyOn(h.api, 'get').mockRejectedValue(new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' }))
  const { result } = await timed(h, () => sandbox.wait({ until: 'started', timeoutSeconds: 2 }).then(() => undefined, (error: unknown) => error))
  expect(result).toBeInstanceOf(RequestTimeoutError)
  expect(result).toMatchObject({ source: 'SDK', code: 'REQUEST_TIMEOUT' })
  expect((result as RequestTimeoutError).cause).toBeInstanceOf(ServiceUnavailableError)
  // The final check's one read is never retried.
  expect(get.mock.calls.length).toBe(1)
})

it('raises a refused credential from the final read', async () => {
  const h = harness(new ServerSandbox('booting', 'running', undefined), 1)
  const sandbox = handle(h)
  const refused = new AuthenticationError('unauthorized', { statusCode: 401, code: 'UNAUTHORIZED', source: 'DAYTONA_API' })
  jest.spyOn(h.api, 'get').mockRejectedValue(refused)
  const { result } = await timed(h, () => sandbox.wait({ until: 'started', timeoutSeconds: 2 }).then(() => undefined, (error: unknown) => error))
  expect(result).toBe(refused)
})

it('ends the wait with a server 408 in the final read', async () => {
  // A server's 408 is a 4xx other than 429: not transient, so it ends the wait
  // at once (only a client timeout is retried).
  const h = harness(new ServerSandbox('booting', 'running', undefined), 1)
  const sandbox = handle(h)
  const server408 = new RequestTimeoutError('server timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'DAYTONA_API' })
  const get = jest.spyOn(h.api, 'get').mockRejectedValue(server408)
  const { result } = await timed(h, () => sandbox.wait({ until: 'started', timeoutSeconds: 2 }).then(() => undefined, (error: unknown) => error))
  expect(result).toBe(server408)
  expect(get).toHaveBeenCalledTimes(1)
})
