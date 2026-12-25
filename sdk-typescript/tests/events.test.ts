/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { AxiosHeaders, type AxiosInstance } from 'axios'
import {
  DEFAULT_IDLE_CLOSE_WITHOUT_UNREF_MS,
  trackLoopHandle,
  MAX_SERVER_FRAME_BYTES,
  WaitHub,
  type WaitOutcome,
  toWsUrl,
  attachHub,
  detachHub,
  observationVersion,
  targetPredicate,
  regionOf,
  eventDestinationFromHeaders,
  _hubRegistryForTest,
} from '../src/v2/events'
import { sandboxState } from '../src/v2/http'
import {
  AuthenticationError,
  BadRequestError,
  ClientClosedError,
  ForbiddenError,
  DaytonaError,
  createDaytonaError,
  NotFoundError,
  QueueTimeoutError,
  RateLimitError,
  RequestTimeoutError,
  SandboxTerminalStateError,
  ServiceUnavailableError,
} from '../src/v2/errors/DaytonaError'
import type { SandboxState } from '../src/v2/types'
import type { EventsHubConfig } from '../src/v2/events'

/** What every create/start wait registers: reach `started`, reject on a
 *  terminal state (the SDK's DEFAULT_SANDBOX_TERMINAL_STATES). */
function startedPredicate() {
  return targetPredicate(
    new Set<SandboxState>(['started']),
    new Set<SandboxState>(['destroying', 'destroyed', 'error']),
  )
}

const API_URL = 'https://api.test'
const API_KEY = 'dtn_test'
const SANDBOX_ID = 'abc-regiona'

// ---------------------------------------------------------------------------
// Fake WebSocket: starts OPEN, supports inject/injectClose, records .sent
// ---------------------------------------------------------------------------

class FakeWebSocket {
  readyState = 1

  onopen: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: Event) => void) | null = null
  onclose: ((ev: CloseEvent) => void) | null = null

  readonly sent: Array<{ readonly at: number; readonly data: string }> = []
  closeCode: number | undefined
  private _closed = false

  constructor(public readonly url = '', public readonly protocols: readonly string[] = []) {}

  send(data: string): void {
    if (!this._closed) this.sent.push({ at: Date.now(), data })
  }

  close(code = 1000): void {
    if (this._closed) return
    this._closed = true
    this.closeCode = code
    this.readyState = 3
    this.onclose?.({ code, reason: '', wasClean: code === 1000 } as CloseEvent)
  }

  inject(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent)
  }

  injectRaw(data: string): void {
    this.onmessage?.({ data } as MessageEvent)
  }

  injectClose(code = 1006): void {
    if (this._closed) return
    this._closed = true
    this.readyState = 3
    this.onclose?.({ code, reason: '', wasClean: false } as CloseEvent)
  }

  sentFrames(): Record<string, unknown>[] {
    return this.sent.map(({ data }) => JSON.parse(data) as Record<string, unknown>)
  }

  sentFrameRecords(): Array<{ readonly at: number; readonly frame: Record<string, unknown> }> {
    return this.sent.map(({ at, data }) => ({ at, frame: JSON.parse(data) as Record<string, unknown> }))
  }
}

// ---------------------------------------------------------------------------
// FakeConnector: manages a queue of FakeWebSocket instances
// ---------------------------------------------------------------------------

interface FakeConnector {
  factory(url: string, protocols: readonly string[]): WebSocket
  connections: FakeWebSocket[]
  prepare(ws?: FakeWebSocket): FakeWebSocket
  get last(): FakeWebSocket
  get count(): number
}

function makeFakeConnector(): FakeConnector {
  const queue: FakeWebSocket[] = []
  const connections: FakeWebSocket[] = []
  const connector: FakeConnector = {
    factory(url, protocols) {
      const ws = queue.shift() ?? new FakeWebSocket(url, protocols)
      connections.push(ws)
      return ws as unknown as WebSocket
    },
    connections,
    prepare(ws?: FakeWebSocket) {
      const w = ws ?? new FakeWebSocket()
      queue.push(w)
      return w
    },
    get last() {
      return connections[connections.length - 1]!
    },
    get count() {
      return connections.length
    },
  }
  return connector
}

// ---------------------------------------------------------------------------
// mockAxios: jest.fn() mocks for post/get on an AxiosInstance-shaped object
// ---------------------------------------------------------------------------

function sandboxDetail(id: string, status: string): Record<string, unknown> {
  return { id, name: id, status, class: 'linux', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 2048, port_map: [], region_id: 'regiona' }
}

function hubApi(hub: WaitHub): AxiosInstance {
  return (hub as unknown as { api: AxiosInstance }).api
}

function mockAxios(
  opts: { ticketStatus?: number; sandboxStatus?: string; ticketDelayMs?: number; getStatus?: number } = {},
): AxiosInstance {
  const { ticketStatus = 200, sandboxStatus = 'running', ticketDelayMs = 0, getStatus = 200 } = opts

  const postFn = jest.fn().mockImplementation(async (url: string) => {
    if (typeof url === 'string' && /\/events\/[^/]+\/ticket$/.test(url)) {
      if (ticketDelayMs > 0) await new Promise((r) => setTimeout(r, ticketDelayMs))
      if (ticketStatus === 404) throw new NotFoundError('Not Found', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
      if (ticketStatus === 401) throw new AuthenticationError('Unauthorized', { statusCode: 401, code: 'UNAUTHORIZED', source: 'DAYTONA_API' })
      if (ticketStatus === 403) throw new ForbiddenError('Forbidden', { statusCode: 403, code: 'FORBIDDEN', source: 'DAYTONA_API' })
      if (ticketStatus >= 400) throw new DaytonaError(`ticket ${ticketStatus}`, { statusCode: ticketStatus })
      return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    }
    return { data: {}, headers: {} }
  })

  const getFn = jest.fn().mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
    if (url === '/sandboxes/batch-wait') {
      // The batch omits an id it cannot find.
      if (getStatus === 404) return { data: { sandboxes: [] }, headers: {} }
      if (getStatus >= 400) throw new DaytonaError(`get ${getStatus}`, { statusCode: getStatus })
      const ids = String(config?.params?.['ids'] ?? SANDBOX_ID).split(',')
      return { data: { sandboxes: ids.map((id) => sandboxDetail(id, sandboxStatus)) }, headers: {} }
    }
    if (getStatus === 404) throw new NotFoundError('Not Found', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    if (getStatus >= 400) throw new DaytonaError(`get ${getStatus}`, { statusCode: getStatus })
    return {
      data: sandboxDetail(SANDBOX_ID, sandboxStatus),
      headers: {},
    }
  })

  return { post: postFn, get: getFn, defaults: { timeout: 30_000 } } as unknown as AxiosInstance
}

async function waitUntil(condition: () => boolean, timeoutMs = 5_000): Promise<void> {
  const end = Date.now() + timeoutMs
  while (!condition()) {
    if (Date.now() > end) throw new Error('condition not met in time')
    await new Promise((resolve) => setTimeout(resolve, 2))
  }
}

function makeHub(
  fc: FakeConnector,
  opts: {
    enabled?: boolean
    reconcileIntervalMs?: number
    idleCloseMs?: number
    api?: AxiosInstance
    timings?: {
      openTimeoutMs?: number
      closeGraceMs?: number
      clientPingAfterMs?: number
      pongDeadlineMs?: number
      finalCheckReserveMs?: number
      batchMinIntervalMs?: number
      batchMaxIntervalMs?: number
      subscribeFlushMs?: number
      staleAfterMinMs?: number
      staleAfterMs?: number
      staleAfterSlowMs?: number
      staleSlowAfterMs?: number
      staleSweepTickMs?: number
      staleSweepMaxIds?: number
      confirmRereadMs?: readonly number[]
      confirmRereadMaxMs?: number
    }
  } = {},
): WaitHub {
  const { enabled = true, reconcileIntervalMs = 0, idleCloseMs } = opts
  const config: EventsHubConfig = { enabled, reconcileIntervalMs, idleCloseMs }
  const api = opts.api ?? mockAxios()
  return new WaitHub(
    API_URL,
    API_KEY,
    config,
    fc.factory.bind(fc) as unknown as (url: string, protocols: readonly string[]) => WebSocket,
    api,
    // The production final check; a test whose silent socket's short wait
    // must not be read opts out with `timings: { finalCheckReserveMs: 0 }`.
    opts.timings ?? {},
  )
}

/** Returns a function that answers every new subscribe of `id` with a
 *  pre-target snapshot; call it after advancing time. */
function answerEverySubscribe(ws: FakeWebSocket, id: string): () => void {
  let seen = 0
  let version = 0
  return () => {
    const n = ws.sentFrames().filter((f) => f['type'] === 'subscribe' && (f['ids'] as Array<{ id: string }>).some((e) => e.id === id)).length
    if (n > seen) {
      seen = n
      version += 1
      ws.inject({ type: 'snapshot', id, status: 'booting', version })
    }
  }
}

async function drain(iterations = 15): Promise<void> {
  for (let i = 0; i < iterations; i++) {
    await new Promise<void>((resolve) => setImmediate(resolve))
  }
}

// ---------------------------------------------------------------------------
// regionOf
// ---------------------------------------------------------------------------

// The jest setup file switches the hub off for polling suites (they count
// long-poll requests); this suite is the hub's own and runs with it on.
const savedEventsEnv = process.env['DAYTONA_SANDBOX_EVENTS']
beforeAll(() => {
  delete process.env['DAYTONA_SANDBOX_EVENTS']
})
afterAll(() => {
  if (savedEventsEnv === undefined) delete process.env['DAYTONA_SANDBOX_EVENTS']
  else process.env['DAYTONA_SANDBOX_EVENTS'] = savedEventsEnv
})

describe('WaitHub: timer config clamps to Node-safe maxima', () => {
  test('reconcileIntervalMs and idleCloseMs clamp above 2^31-1', () => {
    const hub = makeHub(makeFakeConnector(), {
      reconcileIntervalMs: 3_000_000_000,
      idleCloseMs: 3_000_000_000,
    })
    const config = (hub as unknown as { config: { reconcileIntervalMs: number; idleCloseMs: number | undefined } }).config
    // The reconcile interval keeps headroom for its ±10% jitter.
    expect(config.reconcileIntervalMs).toBe(Math.floor(2_147_483_647 / 1.1))
    expect(config.reconcileIntervalMs * 1.1).toBeLessThanOrEqual(2_147_483_647)
    expect(config.idleCloseMs).toBe(2_147_483_647)
  })

  test('NaN falls back to the defaults instead of a 1 ms timer', () => {
    const hub = makeHub(makeFakeConnector(), { reconcileIntervalMs: Number.NaN, idleCloseMs: Number.NaN })
    const config = (hub as unknown as { config: { reconcileIntervalMs: number; idleCloseMs: number | undefined } }).config
    expect(config.reconcileIntervalMs).toBe(60_000)
    expect(config.idleCloseMs).toBeUndefined()
  })

  test('Infinity clamps instead of becoming a 1 ms timer', () => {
    const hub = makeHub(makeFakeConnector(), {
      reconcileIntervalMs: Number.POSITIVE_INFINITY,
      idleCloseMs: Number.POSITIVE_INFINITY,
    })
    const config = (hub as unknown as { config: { reconcileIntervalMs: number; idleCloseMs: number | undefined } }).config
    expect(config.reconcileIntervalMs).toBe(Math.floor(2_147_483_647 / 1.1))
    expect(config.idleCloseMs).toBe(2_147_483_647)
  })
})

// The socket URL keeps the API's base path — a deployment behind
// `https://host/platform/api` answers the upgrade there, not at the host
// root, and the ticket was minted through the full path. Same table as the
// Python twin.
describe('toWsUrl keeps the API base path', () => {
  test.each([
    ['https://api.example.com', 'regiona', 'wss://api.example.com/events/regiona'],
    ['https://host/platform/api', 'regiona', 'wss://host/platform/api/events/regiona'],
    ['https://host/platform/api/', 'regiona', 'wss://host/platform/api/events/regiona'],
    ['http://127.0.0.1:8080', '_', 'ws://127.0.0.1:8080/events/_'],
    ['http://127.0.0.1:8080/base', '_', 'ws://127.0.0.1:8080/base/events/_'],
    ['https://host/platform/api?trace=1', 'regiona', 'wss://host/platform/api/events/regiona'],
    ['https://host/platform/api#frag', 'regiona', 'wss://host/platform/api/events/regiona'],
  ])('%s + %s -> %s', (apiUrl, region, expected) => {
    expect(toWsUrl(apiUrl, region)).toBe(expected)
  })

  test.each([
    ['a/b', 'a%2Fb'], ['a?b', 'a%3Fb'], ['a#b', 'a%23b'], ['a/../b', 'a%2F..%2Fb'], ['a b', 'a%20b'],
  ])('carries the region %s as one segment', (region, segment) => {
    expect(toWsUrl('https://host/api', region)).toBe(`wss://host/api/events/${segment}`)
  })

  test.each(['.', '..', '', ' '])('refuses the region %j, which no segment can carry', (region) => {
    let failure: unknown
    try {
      toWsUrl('https://host/api', region)
    } catch (error) {
      failure = error
    }
    expect(failure).toBeInstanceOf(BadRequestError)
    expect(failure).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringMatching(/^events region /) })
  })
})

// The region of a sandbox id reaches the ticket request as one percent-encoded
// path segment; a region no segment can carry (blank, `.`, `..`) mints nothing
// and its waits are read in batches. Same cases as the Python twin.
describe('events region as one path segment', () => {
  test.each([
    ['abc-a/b', '/events/a%2Fb/ticket'],
    ['abc-a?b', '/events/a%3Fb/ticket'],
    ['abc-a#b', '/events/a%23b/ticket'],
    ['abc-a/../b', '/events/a%2F..%2Fb/ticket'],
  ])('%s mints at %s', async (sandboxId, path) => {
    const fc = makeFakeConnector()
    const api = mockAxios({ ticketStatus: 404, sandboxStatus: 'running' })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const result = await hub.wait(sandboxId, startedPredicate(), { timeout: 5000 })
    expect(result.state).toBe('started')
    expect((api.post as jest.Mock).mock.calls.map((call) => call[0])).toEqual([path])
  })

  test.each(['abc-.', 'abc-..', 'abc- '])('%s mints nothing and is read in batches', async (sandboxId) => {
    const fc = makeFakeConnector()
    const api = mockAxios({ sandboxStatus: 'running' })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const result = await hub.wait(sandboxId, startedPredicate(), { timeout: 5000 })
    expect(result.state).toBe('started')
    expect(api.post).not.toHaveBeenCalled()
    expect(fc.count).toBe(0)
    expect((api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
  })
})

// Region parsing matches the Python SDK, including untagged and malformed IDs.
describe('regionOf', () => {
  test.each([
    ['7fJkQ2mN8pL3xR5tV9wA1b-regiona', 'regiona', 'tagged id'],
    ['550e8400-e29b-41d4-a716-446655440000', '_', 'bare UUID carries no tag'],
    ['nodash', '_', 'no delimiter'],
    ['abc-reg-extra', 'reg-extra', 'the slug may contain dashes'],
    ['', '_', 'empty'],
    ['-regiona', '_', 'a leading dash is not a tag'],
    ['abc-', '_', 'a trailing dash is an empty tag'],
    ['-', '_', 'a lone dash'],
  ])('%s -> %s (%s)', (sandboxId, expected) => {
    expect(regionOf(sandboxId)).toBe(expected)
  })
})

// ---------------------------------------------------------------------------
// Snapshot-then-live
// ---------------------------------------------------------------------------

describe('WaitHub: snapshot then live', () => {
  test('creating → pending snapshot → running event resolves', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 1, error: null })
    await drain()
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2, error: null })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('snapshot already satisfying resolves immediately', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['error', 'destroyed'])), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 3, error: null })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test("a frame's error message comes with its outcome, and with the state the hub holds", async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    // A waiter that keeps the subscription, so later waits read the held state.
    const background = hub.wait(SANDBOX_ID, targetPredicate(new Set(['destroyed']), new Set()), { timeout: 5000 })
    void background.catch(() => undefined)
    const stopped = targetPredicate(new Set(['stopped']), new Set(['error']))
    const first = hub.wait(SANDBOX_ID, stopped, { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'stopped', version: 1, error: 'the guest stopped' })
    await expect(first).resolves.toEqual({ state: 'stopped', rawState: 'stopped', reason: 'the guest stopped', version: 1 })
    // Resolved from the state the hub held when the wait registered.
    await expect(hub.wait(SANDBOX_ID, stopped, { timeout: 5000 })).resolves.toEqual({ state: 'stopped', rawState: 'stopped', reason: 'the guest stopped', version: 1 })
    // A frame without an error message clears it.
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2, error: null })
    await drain()
    await expect(hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })).resolves.toEqual({ state: 'started', rawState: 'running', version: 2 })
    await hub.detach()
  })

  test("a terminal frame's error message reaches the raised error, live and held", async () => {
    const fc = makeFakeConnector()
    const api = mockAxios()
    ;(api.get as jest.Mock).mockResolvedValue({ data: { ...sandboxDetail(SANDBOX_ID, 'failed'), error: 'the guest crashed' }, headers: {} })
    const hub = makeHub(fc, { api })
    const ws = fc.prepare()
    const background = hub.wait(SANDBOX_ID, targetPredicate(new Set(['destroyed']), new Set()), { timeout: 5000 })
    void background.catch(() => undefined)
    const live = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    void live.catch(() => undefined)
    const subscribes = (): number => ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
    const failed = { type: 'snapshot', id: SANDBOX_ID, status: 'failed', version: 1, error: 'the guest crashed' }
    await waitUntil(() => subscribes() === 1)
    ws.inject(failed)
    // The live frame is confirmed by one read; a wait that starts later
    // while the hub holds that report is judged by the same read.
    await expect(live).rejects.toMatchObject({ rawState: 'failed', reason: 'the guest crashed' })
    const held = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await expect(held).rejects.toMatchObject({ rawState: 'failed', reason: 'the guest crashed' })
    expect((api.get as jest.Mock).mock.calls).toHaveLength(1)
    await hub.detach()
  })

  test('a moved state without an error message clears the destination socket\'s', async () => {
    const hub = makeHub(makeFakeConnector())
    type InternalSocket = {
      subscriptions: Set<string>
      states: Map<string, string>
      rawStates: Map<string, string>
      reasons: Map<string, string>
    }
    const internal = hub as unknown as {
      ensureSocket: (key: string, region: string) => InternalSocket
      moveSocketSubscriptions: (sourceKey: string, source: InternalSocket, destination: InternalSocket, preserveState: boolean) => void
      ensureSocketLoop: (sock: InternalSocket) => void
    }
    internal.ensureSocketLoop = () => undefined
    const source = internal.ensureSocket('r:regiona', 'regiona')
    const destination = internal.ensureSocket('l:endpoint-a', 'regiona')
    for (const [sock, state, raw] of [[source, 'started', 'running'], [destination, 'error', 'failed']] as const) {
      sock.subscriptions.add(SANDBOX_ID)
      sock.states.set(SANDBOX_ID, state)
      sock.rawStates.set(SANDBOX_ID, raw)
    }
    destination.reasons.set(SANDBOX_ID, 'the guest crashed')

    internal.moveSocketSubscriptions('r:regiona', source, destination, true)

    expect([destination.states.get(SANDBOX_ID), destination.rawStates.get(SANDBOX_ID)]).toEqual(['started', 'running'])
    expect(destination.reasons.has(SANDBOX_ID)).toBe(false)
    await hub.detach()
  })

  test('version rule: lower version dropped', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 5 })
    await drain()
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'failed', version: 4 })
    await drain()
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 6 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('version rule: equal version applied', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['stopped']), new Set(['error'])), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 3 })
    await drain()
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'stopped', version: 3 })
    await expect(prom).resolves.toMatchObject({ state: 'stopped' })
  })

  test('unknown wire state keeps waiting', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    let settled = false
    void prom.then(
      () => { settled = true },
      () => { settled = true },
    )
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'weirdunknownstate', version: 1 })
    await drain()
    expect(settled).toBe(false)
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('target predicate: terminal state rejects', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { api: mockAxios({ sandboxStatus: 'failed' }) })
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['destroying', 'destroyed', 'error'])), { timeout: 5000 })
    const subscribes = (): number => ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
    await waitUntil(() => subscribes() === 1)
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'failed', version: 1 })
    // Confirmed by exactly one plain read (no `wait` query), which shows it.
    const error = await prom.catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    const get = (hubApi(hub).get as jest.Mock).mock.calls as Array<[string, { params?: unknown }?]>
    expect(get.map(([url, config]) => [url, config?.params])).toEqual([[`/sandboxes/${SANDBOX_ID}`, undefined]])
  })

  test('stopped is not terminal with default terminal set', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['destroying', 'destroyed', 'error'])), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'stopped', version: 1 })
    await drain()
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('pong sent on server ping', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'ping' })
    await drain()
    const pongs = ws.sentFrames().filter((f) => f['type'] === 'pong')
    expect(pongs.length).toBeGreaterThanOrEqual(1)
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('offers the daytona subprotocol and ticket names', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    expect(fc.last.protocols).toEqual(['daytona.events.v1', 'daytona.ticket.t0k3n'])
    fc.last.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('subscribe frame has correct shape (id + known)', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    const subs = ws.sentFrames().filter((f) => f['type'] === 'subscribe')
    expect(subs.length).toBeGreaterThanOrEqual(1)
    const ids = subs[0]!['ids'] as Array<{ id: string; known: boolean }>
    expect(ids.some((e) => e.id === SANDBOX_ID && e.known === false)).toBe(true)
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })
})

// ---------------------------------------------------------------------------
// NOT_FOUND
// ---------------------------------------------------------------------------

describe('WaitHub: NOT_FOUND', () => {
  test('was_known=true rejects with NotFoundError', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['error'])), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: true })
    await expect(prom).rejects.toBeInstanceOf(NotFoundError)
  })

  test('was_known=false hands the wait to the batched reads without resolving early', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios()
    let releaseGet!: () => void
    jest.spyOn(api, 'get').mockImplementation(
      () => new Promise((resolve) => { releaseGet = () => resolve({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'running')] }, headers: {} }) }),
    )
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['error'])), { timeout: 5_000 })
    await drain()
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: false })
    await waitUntil(() => (api.get as jest.Mock).mock.calls.length === 1)
    expect(await Promise.race([prom.then(() => 'resolved'), Promise.resolve('pending')])).toBe('pending')
    releaseGet()
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('was_known=false falls back to one GET and surfaces a 404 immediately', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios({ getStatus: 404 })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
    await drain()
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: false })
    // The batch omits the id: not found.
    await expect(prom).rejects.toBeInstanceOf(NotFoundError)
    expect((api.get as jest.Mock).mock.calls).toHaveLength(1)
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(ws.sentFrames()).toContainEqual({ type: 'unsubscribe', ids: [SANDBOX_ID] })
  })

  test('a real frame makes the client treat its own knowledge as authoritative', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['error'])), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 1 })
    await drain()
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: false })
    await expect(prom).rejects.toBeInstanceOf(NotFoundError)
  })
})

// ---------------------------------------------------------------------------
// Timeout
// ---------------------------------------------------------------------------

describe('WaitHub: timeout', () => {
  test('deadline fires RequestTimeoutError', async () => {
    const fc = makeFakeConnector()
    // No final check: the socket never answers, so the final check's read
    // (made once its re-subscribe went unanswered) would decide the wait.
    const hub = makeHub(fc, { timings: { finalCheckReserveMs: 0 } })
    fc.prepare()
    await expect(hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 50 })).rejects.toBeInstanceOf(RequestTimeoutError)
  })

  test('timeout=0 means unbounded (resolves on first event)', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 0 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('an open that never completes times out and falls back after three strikes', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const api = mockAxios({ sandboxStatus: 'running' })
      const hub = new WaitHub(
        API_URL,
        API_KEY,
        { enabled: true, reconcileIntervalMs: 0 },
        fc.factory.bind(fc) as never,
        api,
        { openTimeoutMs: 5 },
      )
      const first = new FakeWebSocket()
      first.readyState = 0
      const second = new FakeWebSocket()
      second.readyState = 0
      const third = new FakeWebSocket()
      third.readyState = 0
      fc.prepare(first)
      fc.prepare(second)
      fc.prepare(third)
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(5)
      await drain()
      await jest.advanceTimersByTimeAsync(250)
      await drain()
      await jest.advanceTimersByTimeAsync(5)
      await drain()
      await jest.advanceTimersByTimeAsync(500)
      await drain()
      await jest.advanceTimersByTimeAsync(5)
      await drain()
      await jest.advanceTimersByTimeAsync(60_000)
      await expect(prom).resolves.toMatchObject({ state: 'started' })
      expect((api.get as jest.Mock).mock.calls.length).toBeGreaterThanOrEqual(1)
    } finally {
      jest.useRealTimers()
    }
  })

  test('sockets that open and never send still reach the 3-strike fallback', async () => {
    // A server that answers 101 and then goes silent: each socket opens and
    // dies with no frame. Opening must not reset the failure count.
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const api = mockAxios()
      const hub = new WaitHub(
        API_URL,
        API_KEY,
        { enabled: true, reconcileIntervalMs: 0 },
        fc.factory.bind(fc) as never,
        api,
        { clientPingAfterMs: 2, pongDeadlineMs: 3 },
      )
      for (let i = 0; i < 6; i++) fc.prepare()
      let settled: unknown
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 120_000 }).then((r) => { settled = r; return r })
      // Well under the 120 s budget: the fallback must engage, not the timeout.
      for (let i = 0; i < 1_800 && settled === undefined; i++) {
        await jest.advanceTimersByTimeAsync(50)
        await drain()
      }
      expect(settled).toMatchObject({ state: 'started' })
      expect(fc.count).toBeGreaterThanOrEqual(3)
      expect((api.get as jest.Mock).mock.calls.length).toBeGreaterThanOrEqual(1)
      await prom
    } finally {
      jest.useRealTimers()
    }
  })

  test('a silent open socket is pinged, then replaced at the pong deadline', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = new WaitHub(
        API_URL,
        API_KEY,
        { enabled: true, reconcileIntervalMs: 0 },
        fc.factory.bind(fc) as never,
        mockAxios(),
        { clientPingAfterMs: 100, pongDeadlineMs: 100 },
      )
      const ws1 = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
      await drain()
      let secondConnection: FakeWebSocket | undefined
      // Step finely: the second socket must be fed before its own deadline.
      for (let i = 0; i < 200; i++) {
        await jest.advanceTimersByTimeAsync(5)
        await drain()
        if (fc.count > 1) {
          secondConnection = fc.last
          break
        }
      }
      expect(secondConnection).toBeDefined()
      secondConnection?.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
    } finally {
      jest.useRealTimers()
    }
  })

  test('a wait on a closed hub is refused with ClientClosedError', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    await hub.detach()
    await expect(hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 0 })).rejects.toBeInstanceOf(ClientClosedError)
    expect(fc.count).toBe(0)
  })

  test('a quiet socket sends one client ping per quiet window and re-arms on pong', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { clientPingAfterMs: 10, pongDeadlineMs: 1_000 } })
      const ws = fc.prepare()
      const wait = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 2_000 }).catch(() => undefined)
      await drain()
      await jest.advanceTimersByTimeAsync(9)
      await drain()
      expect(ws.sentFrames().filter((frame) => frame['type'] === 'ping')).toHaveLength(0)
      await jest.advanceTimersByTimeAsync(1)
      await drain()
      expect(ws.sentFrames().filter((frame) => frame['type'] === 'ping')).toHaveLength(1)
      await jest.advanceTimersByTimeAsync(30)
      await drain()
      expect(ws.sentFrames().filter((frame) => frame['type'] === 'ping')).toHaveLength(1)
      ws.inject({ type: 'pong' })
      await drain()
      await jest.advanceTimersByTimeAsync(9)
      await drain()
      expect(ws.sentFrames().filter((frame) => frame['type'] === 'ping')).toHaveLength(1)
      await jest.advanceTimersByTimeAsync(1)
      await drain()
      expect(ws.sentFrames().filter((frame) => frame['type'] === 'ping')).toHaveLength(2)
      await hub.detach()
      await wait
    } finally {
      jest.useRealTimers()
    }
  })
})

// ---------------------------------------------------------------------------
// Reconnect
// ---------------------------------------------------------------------------

describe('WaitHub: reconnect resubscribes with known', () => {
  test('after a snapshot, reconnect sends known=true', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws1 = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 })
    await drain()
    ws1.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 1 })
    await drain()
    const ws2 = fc.prepare()
    ws1.injectClose(1006)
    await new Promise<void>((resolve) => setTimeout(resolve, 350))
    await drain(30)
    expect(fc.count).toBe(2)
    const subs = ws2.sentFrames().filter((f) => f['type'] === 'subscribe')
    expect(subs.length).toBeGreaterThanOrEqual(1)
    const ids = subs[0]!['ids'] as Array<{ id: string; known: boolean }>
    expect(ids.find((e) => e.id === SANDBOX_ID)?.known).toBe(true)
    ws2.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('a reconnect requires a fresh snapshot before reusing cached state', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws1 = fc.prepare()
    const keepWaiting = hub.wait(
      SANDBOX_ID,
      targetPredicate(new Set(['paused']), new Set(['destroying', 'destroyed', 'error'])),
      { timeout: 5_000 },
    )
    await drain()
    ws1.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await drain()

    const ws2 = fc.prepare()
    ws1.injectClose(1006)
    await new Promise<void>((resolve) => setTimeout(resolve, 350))
    await drain(30)

    const freshWait = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
    let settled = false
    void freshWait.then(
      () => { settled = true },
      () => { settled = true },
    )
    await drain()
    expect(settled).toBe(false)

    ws2.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 1 })
    await drain()
    expect(settled).toBe(false)

    ws2.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(freshWait).resolves.toMatchObject({ state: 'started' })

    ws2.inject({ type: 'event', id: SANDBOX_ID, status: 'paused', version: 2 })
    await expect(keepWaiting).resolves.toMatchObject({ state: 'paused' })
  })

  test('a newer event can satisfy a wait before the reconnect snapshot arrives', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws1 = fc.prepare()
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
    await drain()
    ws1.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 1 })
    await drain()

    const ws2 = fc.prepare()
    ws1.injectClose(1006)
    await new Promise<void>((resolve) => setTimeout(resolve, 350))
    await drain(30)

    ws2.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })

  test('post-open closes back off before reconnecting', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const random = jest.spyOn(Math, 'random').mockReturnValue(1)
    try {
      const fc = makeFakeConnector()
      const api = mockAxios()
      const hub = makeHub(fc, { api })
      const ws1 = fc.prepare()
      const ws2 = fc.prepare()
      const ws3 = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 })
      await drain()
      expect((api.post as jest.Mock).mock.calls.length).toBe(1)

      ws1.injectClose(1006)
      await drain()
      await jest.advanceTimersByTimeAsync(200)
      expect((api.post as jest.Mock).mock.calls.length).toBe(1)
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      expect((api.post as jest.Mock).mock.calls.length).toBe(2)

      ws2.injectClose(1013)
      await drain()
      await jest.advanceTimersByTimeAsync(400)
      expect((api.post as jest.Mock).mock.calls.length).toBe(2)
      await jest.advanceTimersByTimeAsync(120)
      await drain()
      expect((api.post as jest.Mock).mock.calls.length).toBe(3)

      ws3.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 3 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
    } finally {
      random.mockRestore()
      jest.useRealTimers()
    }
  })

  test('a session frame resets the reconnect backoff to the first attempt', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const random = jest.spyOn(Math, 'random').mockReturnValue(1)
    try {
      const fc = makeFakeConnector()
      const api = mockAxios()
      const hub = makeHub(fc, { api })
      const ws1 = fc.prepare()
      const ws2 = fc.prepare()
      const ws3 = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 })
      await drain()
      expect((api.post as jest.Mock).mock.calls.length).toBe(1)

      ws1.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 1 })
      ws1.injectClose(1001)
      await drain()
      await jest.advanceTimersByTimeAsync(200)
      expect((api.post as jest.Mock).mock.calls.length).toBe(1)
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      expect((api.post as jest.Mock).mock.calls.length).toBe(2)

      ws2.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'pending', version: 2 })
      ws2.injectClose(1001)
      await drain()
      await jest.advanceTimersByTimeAsync(200)
      expect((api.post as jest.Mock).mock.calls.length).toBe(2)
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      expect((api.post as jest.Mock).mock.calls.length).toBe(3)

      ws3.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 3 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
    } finally {
      random.mockRestore()
      jest.useRealTimers()
    }
  })
})

// ---------------------------------------------------------------------------
// Unsubscribe when no waiters
// ---------------------------------------------------------------------------

describe('WaitHub: unsubscribe', () => {
  test('unsubscribe sent after waiter resolves', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
      await drain()
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
      await drain()
      await jest.advanceTimersByTimeAsync(50)
      await drain()
      const unsubs = ws.sentFrames().filter((f) => f['type'] === 'unsubscribe')
      expect(unsubs.length).toBeGreaterThanOrEqual(1)
      expect((unsubs[0]!['ids'] as string[])).toContain(SANDBOX_ID)
    expect((hub as unknown as { sockets: Map<string, { versions: Map<string, number> }> }).sockets.get('r:regiona')?.versions.has(SANDBOX_ID)).toBe(false)
    } finally {
      jest.useRealTimers()
    }
  })

  test('400 resolutions in one tick send one unsubscribe frame carrying 400 ids', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
    const bootstrap = hub.wait('bootstrap-regiona', startedPredicate(), { timeout: 30_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(50)
      await drain()
    ws.inject({ type: 'snapshot', id: 'bootstrap-regiona', status: 'running', version: 1 })
      await expect(bootstrap).resolves.toMatchObject({ state: 'started' })
      await drain()
      await jest.advanceTimersByTimeAsync(50)
      await drain()

      const unsubscribeBaseline = ws.sentFrames().filter((frame) => frame['type'] === 'unsubscribe').length
    const ids = Array.from({ length: 400 }, (_, index) => `id${index}-regiona`)
      const waits = ids.map((id) => hub.wait(id, startedPredicate(), { timeout: 30_000 }))
      await drain(30)
      await jest.advanceTimersByTimeAsync(50)
      await drain()
      ids.forEach((id, index) => {
        ws.inject({ type: 'snapshot', id, status: 'running', version: index + 1 })
      })
      await expect(Promise.all(waits)).resolves.toHaveLength(400)
      await drain()
      await jest.advanceTimersByTimeAsync(50)
      await drain()

      const unsubscribeFrames = ws.sentFrames().filter((frame) => frame['type'] === 'unsubscribe').slice(unsubscribeBaseline)
      expect(unsubscribeFrames).toHaveLength(1)
      expect(unsubscribeFrames[0]!['ids']).toEqual(ids)
    } finally {
      jest.useRealTimers()
    }
  })

  test('steady resolved stream stays at or under 50 subscribe+unsubscribe frames per second', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      type InternalSocket = {
        ws: WebSocket | undefined
        subscriptions: Set<string>
      }
      const internal = hub as unknown as {
        ensureSocket: (key: string, region: string) => InternalSocket
        enqueueSubscribeIds: (sock: InternalSocket, ids: readonly string[]) => void
        releaseSubscription: (sock: InternalSocket, sandboxId: string) => void
        subscribeId: (sock: InternalSocket, sandboxId: string) => void
        takeWaiters: (sandboxId: string) => unknown[]
        waiters: Map<string, unknown[]>
      }
    const sock = internal.ensureSocket('r:regiona', 'regiona')
      sock.ws = ws as unknown as WebSocket
      const baseline = ws.sentFrameRecords().length
    const ids = Array.from({ length: 300 }, (_, index) => `steady-${index}-regiona`)
      ids.forEach((id, index) => {
        setTimeout(() => {
          internal.waiters.set(id, [{}])
          internal.subscribeId(sock, id)
          internal.enqueueSubscribeIds(sock, [id])
        }, index * 4)
        setTimeout(() => {
          internal.takeWaiters(id)
          internal.releaseSubscription(sock, id)
        }, index * 4 + 80)
      })

      await jest.advanceTimersByTimeAsync(1_400)
      await drain(40)
      await jest.advanceTimersByTimeAsync(100)
      await drain()

      const frameRecords = ws.sentFrameRecords()
        .slice(baseline)
        .filter(({ frame }) => frame['type'] === 'subscribe' || frame['type'] === 'unsubscribe')
      for (const record of frameRecords) {
        const framesInWindow = frameRecords.filter((candidate) => candidate.at >= record.at && candidate.at < record.at + 1_000)
        expect(framesInWindow.length).toBeLessThanOrEqual(50)
      }

      const unsubscribeIds = frameRecords
        .filter(({ frame }) => frame['type'] === 'unsubscribe')
        .flatMap(({ frame }) => frame['ids'] as string[])
      expect(unsubscribeIds).toHaveLength(ids.length)
      ids.forEach((id) => {
        expect(unsubscribeIds.filter((value) => value === id)).toHaveLength(1)
      })
    } finally {
      jest.useRealTimers()
    }
  })
})

// ---------------------------------------------------------------------------
// Reconcile timer
// ---------------------------------------------------------------------------

describe('WaitHub: reconcile', () => {
  test('reconcile timer re-subscribes with live waiter', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { reconcileIntervalMs: 50 })
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 })
    await drain()

    const before = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
    await new Promise<void>((resolve) => setTimeout(resolve, 300))
    const after = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
    expect(after).toBeGreaterThan(before)

    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  }, 10_000)
})

describe('WaitHub: stale sweep', () => {
  const subscribes = (ws: FakeWebSocket): number => ws.sentFrames().filter((f) => f['type'] === 'subscribe').length

  // The server answers the subscribe with a pre-target snapshot, then sends
  // only keepalives, and the reconcile timer is off; the stale sweep still
  // asks again.
  test('a waiter that hears no event is re-subscribed while keepalives flow', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0.5)
    try {
      const fc = makeFakeConnector()
      const api = mockAxios()
      const hub = makeHub(fc, { api, timings: { staleAfterMs: 100, staleSweepTickMs: 50 } })
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      expect(subscribes(ws)).toBe(1)
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'booting', version: 1 })
      for (let i = 0; i < 15 && subscribes(ws) < 2; i++) {
        await jest.advanceTimersByTimeAsync(20)
        ws.inject({ type: 'ping' })
        await drain()
      }
      expect(subscribes(ws)).toBe(2)
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 2 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
      expect((api.get as jest.Mock).mock.calls).toHaveLength(0)
      await hub.detach()
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })

  test('the sweep stays within the subscribe rate', () => {
    // The server takes 2,000 subscribe ids per second per socket.
    const hub = makeHub(makeFakeConnector())
    const { staleSweepMaxIds, staleSweepTickMs } = hub as unknown as { staleSweepMaxIds: number; staleSweepTickMs: number }
    expect(staleSweepMaxIds).toBe(1_500)
    expect(staleSweepMaxIds / (staleSweepTickMs / 1_000)).toBeLessThanOrEqual(0.75 * 2_000)
    // A shorter tick sends fewer ids per tick, not more per second.
    const fast = makeHub(makeFakeConnector(), { timings: { staleSweepTickMs: 300 } }) as unknown as { staleSweepMaxIds: number }
    expect(fast.staleSweepMaxIds).toBe(450)
  })

  test('the sweep stops without waiters and a new waiter arms it again', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0.5)
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { staleAfterMs: 100, staleSweepTickMs: 50 } })
      const ws = fc.prepare()
      const subscribesFor = (id: string): number =>
        ws.sentFrames().filter((f) => f['type'] === 'subscribe' && (f['ids'] as Array<{ id: string }>).some((e) => e.id === id)).length
      const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
      await expect(first).resolves.toMatchObject({ state: 'started' })
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      const sockets = (hub as unknown as { sockets: Map<string, { staleTimer: unknown; heardAt: Map<string, number> }> }).sockets
      const sock = [...sockets.values()][0]!
      expect(sock.staleTimer).toBeUndefined()
      expect(sock.heardAt.size).toBe(0)

      const other = 'xyz-regiona'
      const second = hub.wait(other, startedPredicate(), { timeout: 5_000 }).catch(() => undefined)
      await drain()
      expect(sock.staleTimer).toBeDefined()
      for (let i = 0; i < 10 && subscribesFor(other) < 2; i++) {
        await jest.advanceTimersByTimeAsync(50)
        await drain()
      }
      expect(subscribesFor(other)).toBeGreaterThanOrEqual(2)
      await hub.detach()
      await second
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })

  test('one tick re-subscribes at most its cap, oldest first', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0.5)
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, {
        timings: { staleAfterMs: 100, staleSweepTickMs: 300, staleSweepMaxIds: 2 },
      })
      const ws = fc.prepare()
      const ids = ['a-regiona', 'b-regiona', 'c-regiona']
      const waits = ids.map((id) => hub.wait(id, startedPredicate(), { timeout: 30_000 }).catch(() => undefined))
      await drain()
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      const subscribed = (from: number): string[] =>
        ws
          .sentFrames()
          .slice(from)
          .filter((f) => f['type'] === 'subscribe')
          .flatMap((f) => (f['ids'] as Array<{ id: string }>).map((e) => e.id))
      expect(new Set(subscribed(0)).size).toBe(3)
      // `c` is the oldest: the others hear a snapshot later.
      await jest.advanceTimersByTimeAsync(10)
      ws.inject({ type: 'snapshot', id: 'a-regiona', status: 'booting', version: 1 })
      ws.inject({ type: 'snapshot', id: 'b-regiona', status: 'booting', version: 1 })
      const before = ws.sent.length
      // One tick (at 300 ms) finds every id stale.
      await jest.advanceTimersByTimeAsync(240)
      await drain()
      expect(subscribed(before)).toEqual(['c-regiona', 'a-regiona'])
      await hub.detach()
      await Promise.all(waits)
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })

  // Threshold = half the wait's age, between the two bounds: with 100 / 400 ms
  // the re-subscribes come about 100, 200, 400, 800 ms in, then every ~400 ms.
  test('a young wait is re-subscribed sooner than an old one', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0.5)
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, {
        timings: { staleAfterMinMs: 100, staleAfterMs: 400, staleSweepTickMs: 10 },
      })
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 }).catch(() => undefined)
      await drain()
      // The server answers every subscribe at once (an unanswered one is not
      // asked again until the ceiling has passed).
      const answer = answerEverySubscribe(ws, SANDBOX_ID)
      for (let i = 0; i < 160; i++) {
        await jest.advanceTimersByTimeAsync(10)
        await drain(2)
        answer()
      }
      const at = ws.sentFrameRecords().filter(({ frame }) => frame['type'] === 'subscribe').map(({ at }) => at)
      const gaps = at.slice(1).map((t, i) => t - at[i]!)
      expect(gaps.length).toBeGreaterThanOrEqual(5)
      expect(gaps[0]).toBeLessThan(200)
      expect(Math.max(...gaps)).toBeLessThan(500)
      expect(gaps.at(-1)).toBeGreaterThan(300)
      await hub.detach()
      await prom
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })

  const sweepTimings = {
    staleAfterMinMs: 50,
    staleAfterMs: 100,
    staleAfterSlowMs: 1_000,
    staleSlowAfterMs: 500,
    staleSweepTickMs: 10,
  }
  const subscribeTimes = (ws: FakeWebSocket, id: string): number[] =>
    ws
      .sentFrameRecords()
      .filter(({ frame }) => frame['type'] === 'subscribe' && (frame['ids'] as Array<{ id: string }>).some((e) => e.id === id))
      .map(({ at }) => at)
  const withSweepClock = async (body: () => Promise<void>): Promise<void> => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0.5)
    try {
      await body()
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  }
  const advance = async (ms: number, each?: () => void): Promise<void> => {
    for (let t = 0; t < ms; t += 10) {
      await jest.advanceTimersByTimeAsync(10)
      await drain(2)
      each?.()
    }
  }

  test('an id whose answer is outstanding is not asked again early', async () => {
    await withSweepClock(async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: sweepTimings })
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 }).catch(() => undefined)
      await drain()
      await advance(600)
      const at = subscribeTimes(ws, SANDBOX_ID)
      expect(at.length).toBeGreaterThanOrEqual(3)
      // Never answered: no repeat before the 100 ms ceiling has passed.
      expect(Math.min(...at.slice(1).map((t, i) => t - at[i]!))).toBeGreaterThanOrEqual(100)
      await hub.detach()
      await prom
    })
  })

  test('an id queued for the refused retry is not swept', async () => {
    await withSweepClock(async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: sweepTimings })
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 }).catch(() => undefined)
      await drain()
      await advance(60)
      expect(subscribeTimes(ws, SANDBOX_ID)).toHaveLength(1)
      ws.inject({ type: 'error', id: SANDBOX_ID, code: 'LIMIT' })
      // Only the refused retry (2 s) asks again, not the sweep.
      await advance(1_900)
      expect(subscribeTimes(ws, SANDBOX_ID)).toHaveLength(1)
      await advance(200)
      expect(subscribeTimes(ws, SANDBOX_ID)).toHaveLength(2)
      await hub.detach()
      await prom
    })
  })

  test('an old wait is asked again less often', async () => {
    await withSweepClock(async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: sweepTimings })
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 }).catch(() => undefined)
      await drain()
      const answer = answerEverySubscribe(ws, SANDBOX_ID)
      await advance(2_000, answer)
      const at = subscribeTimes(ws, SANDBOX_ID)
      const gaps = at.slice(1).map((t, i) => [at[i]! - at[0]!, t - at[i]!] as const)
      const young = gaps.filter(([age]) => age < 400).map(([, g]) => g)
      const old = gaps.filter(([age]) => age > 600).map(([, g]) => g)
      expect(young.length).toBeGreaterThan(0)
      expect(Math.max(...young)).toBeLessThan(200)
      expect(old.length).toBeGreaterThan(0)
      expect(Math.min(...old)).toBeGreaterThan(800)
      await hub.detach()
      await prom
    })
  })

  test("another id's events do not slow this wait", async () => {
    await withSweepClock(async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { ...sweepTimings, staleSlowAfterMs: 10_000 } })
      const ws = fc.prepare()
      const other = hub.wait('other-regiona', startedPredicate(), { timeout: 10_000 }).catch(() => undefined)
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 }).catch(() => undefined)
      await drain()
      await advance(60)
      const answer = answerEverySubscribe(ws, SANDBOX_ID)
      let version = 0
      // Another id gets an event every 50 ms; this id's event never comes.
      await advance(1_000, () => {
        answer()
        version += 1
        if (version % 5 === 0) ws.inject({ type: 'event', id: 'other-regiona', status: 'booting', version })
      })
      const at = subscribeTimes(ws, SANDBOX_ID)
      const gaps = at.slice(1).map((t, i) => t - at[i]!)
      expect(gaps.length).toBeGreaterThanOrEqual(5)
      expect(Math.max(...gaps)).toBeLessThan(200)
      await hub.detach()
      await Promise.all([prom, other])
    })
  })

  type SweepSocket = { waitedSince: Map<string, number> }
  const socketsOf = (hub: WaitHub): Map<string, SweepSocket> =>
    (hub as unknown as { sockets: Map<string, SweepSocket> }).sockets

  test('a new waiter restarts the young schedule', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    fc.prepare()
    const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 }).catch(() => undefined)
    await drain()
    const sock = [...socketsOf(hub).values()][0]!
    const started = sock.waitedSince.get(SANDBOX_ID)
    expect(started).toBeDefined()
    await new Promise((r) => setTimeout(r, 20))
    const second = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 }).catch(() => undefined)
    await drain()
    expect(sock.waitedSince.get(SANDBOX_ID)!).toBeGreaterThan(started!)
    await hub.detach()
    await Promise.all([first, second])
  })

  test('a moved subscription keeps its wait start', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    hub.learn(SANDBOX_ID, 'destination-a')
    fc.prepare()
    fc.prepare()
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 }).catch(() => undefined)
    await drain()
    const started = socketsOf(hub).get('l:destination-a')!.waitedSince.get(SANDBOX_ID)
    expect(started).toBeDefined()
    hub.learn(SANDBOX_ID, 'destination-b')
    await drain(30)
    expect(socketsOf(hub).has('l:destination-a')).toBe(false)
    expect(socketsOf(hub).get('l:destination-b')!.waitedSince.get(SANDBOX_ID)).toBe(started)
    await hub.detach()
    await waiting
  })

  test('a subscription moved onto an idle connected socket is swept', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { timings: { staleAfterMinMs: 50, staleAfterMs: 100, staleSweepTickMs: 20 } })
    const subscribesFor = (ws: FakeWebSocket, id: string): number =>
      ws.sentFrames().filter((f) => f['type'] === 'subscribe' && (f['ids'] as Array<{ id: string }>).some((e) => e.id === id)).length
    const until = async (cond: () => boolean): Promise<void> => {
      for (let i = 0; i < 200 && !cond(); i++) await new Promise((r) => setTimeout(r, 5))
      expect(cond()).toBe(true)
    }
    // Connect destination-b for another id and settle it: the socket stays
    // open with no waiter, so its sweep stops.
    hub.learn('other-regionb', 'destination-b')
    const wsB = fc.prepare()
    const other = hub.wait('other-regionb', startedPredicate(), { timeout: 5_000 })
    await until(() => subscribesFor(wsB, 'other-regionb') === 1)
    wsB.inject({ type: 'snapshot', id: 'other-regionb', status: 'running', version: 1 })
    await other
    const sockB = (hub as unknown as { sockets: Map<string, { staleTimer: unknown }> }).sockets.get('l:destination-b')!
    await until(() => sockB.staleTimer === undefined)

    hub.learn(SANDBOX_ID, 'destination-a')
    const wsA = fc.prepare()
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 }).catch(() => undefined)
    await until(() => subscribesFor(wsA, SANDBOX_ID) === 1)
    hub.learn(SANDBOX_ID, 'destination-b')
    // The move's own subscribe, then the destination's sweep.
    await until(() => subscribesFor(wsB, SANDBOX_ID) >= 3)
    await hub.detach()
    await waiting
  })

  test('a waiter that keeps hearing events is not re-subscribed', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0.5)
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { staleAfterMs: 100, staleSweepTickMs: 50 } })
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(60)
      await drain()
      expect(subscribes(ws)).toBe(1)
      // Events every 30 ms for over three sweep ticks.
      for (let version = 1; version < 14; version++) {
        ws.inject({ type: 'event', id: SANDBOX_ID, status: 'booting', version })
        await jest.advanceTimersByTimeAsync(30)
        await drain()
      }
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 14 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
      expect(subscribes(ws)).toBe(1)
      await hub.detach()
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })
})

// ---------------------------------------------------------------------------
// Shared hub
// ---------------------------------------------------------------------------

describe('WaitHub: shared hub', () => {
  afterEach(() => { _hubRegistryForTest.clear() })

  test('same identity → same hub instance', () => {
    const api = mockAxios()
    const config: EventsHubConfig = { enabled: true, reconcileIntervalMs: 0 }
    const hub1 = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config })
    const hub2 = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config })
    expect(hub1).toBe(hub2)
    void detachHub(hub1, { apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true })
    void detachHub(hub2, { apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true })
  })

  test('closing first of two refs keeps hub alive for second', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios()
    const config: EventsHubConfig = { enabled: true, reconcileIntervalMs: 0 }
    const wsFactory = fc.factory.bind(fc) as unknown as (url: string, protocols: readonly string[]) => WebSocket
    const hub1 = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config, wsFactory })
    const hub2 = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config, wsFactory })
    expect(hub1).toBe(hub2)
    const ws = fc.prepare()
    const prom = hub2.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    await detachHub(hub1, { apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true })
    expect(hub2.closed).toBe(false)
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
    await detachHub(hub2, { apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true })
    expect(hub2.closed).toBe(true)
  })

  test('a client with different events settings gets its own hub', async () => {
    // Sharing must not silently apply one client's settings to another.
    const api = mockAxios()
    const a = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config: { idleCloseMs: 0 } })
    const b = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config: { idleCloseMs: 5_000 } })
    const c = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true, config: { idleCloseMs: 0 } })
    expect(a).not.toBe(b)
    expect(a).toBe(c)
    const opts = { apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: true }
    await detachHub(a, opts)
    await detachHub(c, opts)
    await detachHub(b, opts)
    expect(_hubRegistryForTest.size).toBe(0)
  })

  test('hub identity lowercases scheme and host only', async () => {
    const api = mockAxios()
    const config: EventsHubConfig = { enabled: true, reconcileIntervalMs: 0 }
    const same = attachHub({ _api: api, apiUrl: 'HTTPS://API.EXAMPLE.com/Case/Path/', apiKey: API_KEY, target: undefined, shared: true, config })
    const sameAgain = attachHub({ _api: api, apiUrl: 'https://api.example.com/Case/Path', apiKey: API_KEY, target: undefined, shared: true, config })
    const different = attachHub({ _api: api, apiUrl: 'https://api.example.com/case/path', apiKey: API_KEY, target: undefined, shared: true, config })
    expect(same).toBe(sameAgain)
    expect(different).not.toBe(same)
    await detachHub(same, { apiUrl: 'https://api.example.com/Case/Path', apiKey: API_KEY, target: undefined, shared: true })
    await detachHub(sameAgain, { apiUrl: 'https://api.example.com/Case/Path', apiKey: API_KEY, target: undefined, shared: true })
    await detachHub(different, { apiUrl: 'https://api.example.com/case/path', apiKey: API_KEY, target: undefined, shared: true })
  })

  test('sharedHub=false gives each call its own hub', async () => {
    const api = mockAxios()
    const config: EventsHubConfig = { enabled: true, reconcileIntervalMs: 0 }
    const hub1 = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: false, config })
    const hub2 = attachHub({ _api: api, apiUrl: API_URL, apiKey: API_KEY, target: undefined, shared: false, config })
    expect(hub1).not.toBe(hub2)
    await hub1.detach()
    await hub2.detach()
  })
})

// ---------------------------------------------------------------------------
// Learned destination rekeying
// ---------------------------------------------------------------------------

describe('WaitHub: learned destination rekeying', () => {
  test('regional socket rekeyed to learned destination', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    hub.learn(SANDBOX_ID, 'destination-1')
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })

  test('two IDs with different regions but the same destination share one socket', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    hub.learn('id1-regiona', 'destination-x')
    hub.learn('id2-region-b', 'destination-x')
    const ws = fc.prepare()
    const p1 = hub.wait('id1-regiona', startedPredicate(), { timeout: 5000 })
    const p2 = hub.wait('id2-region-b', startedPredicate(), { timeout: 5000 })
    await drain()
    expect(fc.count).toBe(1)
    ws.inject({ type: 'snapshot', id: 'id1-regiona', status: 'running', version: 1 })
    ws.inject({ type: 'snapshot', id: 'id2-region-b', status: 'running', version: 1 })
    await expect(Promise.all([p1, p2])).resolves.toMatchObject([{ state: 'started' }, { state: 'started' }])
  })

  test('a remapped region moves waiters off the old destination socket', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    hub.learn(SANDBOX_ID, 'destination-a')
    const wsOld = fc.prepare()
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
    await drain()

    const wsNew = fc.prepare()
    hub.learn(SANDBOX_ID, 'destination-b')
    await drain(30)

    expect(fc.count).toBe(2)
    wsOld.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await drain()
    expect(await Promise.race([waiting.then(() => 'resolved'), Promise.resolve('pending')])).toBe('pending')

    wsNew.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })

  test('a moved socket that was still opening closes when it finally opens', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    hub.learn(SANDBOX_ID, 'destination-a')
    const wsOld = fc.prepare(new class extends FakeWebSocket {
      override close(code = 1000): void {
        if (this.readyState === 0) return
        super.close(code)
      }
    }())
    wsOld.readyState = 0
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
    await drain()

    const wsNew = fc.prepare()
    hub.learn(SANDBOX_ID, 'destination-b')
    await drain(30)

    wsOld.readyState = 1
    wsOld.onopen?.({} as Event)
    await drain()
    expect(wsOld.closeCode).toBe(1000)

    wsNew.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })
})

// ---------------------------------------------------------------------------
// Stale destination eviction and regional retry
// ---------------------------------------------------------------------------

describe('WaitHub: NOT_FOUND on a learned destination evicts and retries', () => {
  test('NOT_FOUND evicts the mapping and retries on the regional socket', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    hub.learn(SANDBOX_ID, 'destination-1')
    const wsDestination = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['error'])), { timeout: 10_000 })
    await drain()
    const wsRegion = fc.prepare()
    wsDestination.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: true })
    await drain(30)
    // A late frame from the stale destination must not decide the moved waiter.
    wsDestination.inject({ type: 'event', id: SANDBOX_ID, status: 'failed', version: 9 })
    await drain()
    wsRegion.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
    // Release the stale subscription so it no longer consumes subscription limits.
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(wsDestination.sentFrames()).toContainEqual({ type: 'unsubscribe', ids: [SANDBOX_ID] })
  })

  test('known ids are bounded as an LRU', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 0 })
    const ws = fc.prepare()
    void hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 2_000 }).catch(() => undefined)
    await drain()
    for (let i = 0; i < 10_005; i++) {
      ws.inject({ type: 'snapshot', id: `id-${i}-regiona`, status: 'running', version: 1 })
    }
    const known = (hub as unknown as { known: Map<string, true> }).known
    expect(known.size).toBe(10_000)
    expect(known.has('id-0-regiona')).toBe(false)
    expect(known.has('id-10004-regiona')).toBe(true)
  })

  test('a late NOT_FOUND does not re-subscribe an id whose waiter already left', async () => {
    const fc = makeFakeConnector()
    // No final check: the socket never answers the re-subscribe, so the
    // final check's read would decide the 50 ms wait.
    const hub = makeHub(fc, { timings: { finalCheckReserveMs: 0 } })
    hub.learn(SANDBOX_ID, 'destination-1')
    const wsDestination = fc.prepare()
    const timedOut = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 50 })
    await drain()
    await expect(timedOut).rejects.toMatchObject({ statusCode: 408, code: 'REQUEST_TIMEOUT' })
    wsDestination.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: true })
    await drain(30)
    expect(
        (hub as unknown as { sockets: Map<string, { subscriptions: Set<string> }> }).sockets.has('r:regiona'),
    ).toBe(false)
  })
})

// ---------------------------------------------------------------------------
// Ticket 404 → permanent fallback (long-poll)
// ---------------------------------------------------------------------------

describe('WaitHub: 404 ticket → batched reads', () => {
  test('404 ticket → a batched read resolves', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios({ ticketStatus: 404, sandboxStatus: 'running' })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const result = await hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    expect(result.state).toBe('started')
    const [url, config] = (api.get as jest.Mock).mock.calls[0] as [string, { params: Record<string, unknown> }]
    expect(url).toBe('/sandboxes/batch-wait')
    expect(config.params).toMatchObject({ ids: SANDBOX_ID, wait: 'running' })
  })

  test('a batched read for several targets holds for none', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios({ ticketStatus: 404 })
    const get = jest.spyOn(api, 'get')
      .mockResolvedValueOnce({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'booting')] }, headers: {} })
      .mockResolvedValueOnce({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'stopped')] }, headers: {} })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const result = await hub.wait(
      SANDBOX_ID,
      targetPredicate(new Set(['started', 'stopped']), new Set(['destroying', 'destroyed', 'error'])),
      { timeout: 5000 },
    )
    expect(result.state).toBe('stopped')
    for (const call of get.mock.calls) expect(call[1]?.params).toEqual({ ids: SANDBOX_ID })
  })

  test('a batched read for destroyed holds an exact long poll and names a failed deletion', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios({ ticketStatus: 404 })
    const get = jest.spyOn(api, 'get')
      .mockResolvedValueOnce({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'deleting')] }, headers: {} })
      .mockResolvedValueOnce({ data: { sandboxes: [{ ...sandboxDetail(SANDBOX_ID, 'failed'), error: 'sandbox deletion did not finish' }] }, headers: {} })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const waiting = hub.wait(SANDBOX_ID, targetPredicate(new Set(['destroyed']), new Set(['error'])), { timeout: 5000 })
    const error = await waiting.then(() => undefined, (e: unknown) => e)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).toMatchObject({ state: 'error', rawState: 'failed', reason: 'sandbox deletion did not finish' })
    expect((error as Error).message).toBe(`sandbox ${SANDBOX_ID} reached terminal state error: sandbox deletion did not finish`)
    // The loose `wait=deleted` is already met by `deleting`; the exact form
    // holds the long poll until the deletion ends.
    const sandboxGets = get.mock.calls.filter((call) => String(call[0]).startsWith('/sandboxes/'))
    expect(sandboxGets).toHaveLength(2)
    for (const call of sandboxGets) {
      expect(call[1]?.params).toMatchObject({ wait_exact: 'deleted' })
      expect(call[1]?.params).not.toHaveProperty('wait')
    }
  })

  test('a batched read for destroyed keeps the loose poll when another terminal state is named', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios({ ticketStatus: 404 })
    const get = jest.spyOn(api, 'get')
      .mockResolvedValueOnce({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'stopped')] }, headers: {} })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    const waiting = hub.wait(SANDBOX_ID, targetPredicate(new Set(['destroyed']), new Set(['stopped', 'error'])), { timeout: 5000 })
    await expect(waiting).rejects.toMatchObject({ state: 'stopped' })
    const sandboxGets = get.mock.calls.filter((call) => String(call[0]).startsWith('/sandboxes/'))
    expect(sandboxGets[0]?.[1]?.params).toMatchObject({ wait: 'deleted' })
    expect(sandboxGets[0]?.[1]?.params).not.toHaveProperty('wait_exact')
  })
})

// ---------------------------------------------------------------------------
// 3 consecutive failures → transient fallback
// ---------------------------------------------------------------------------

describe('WaitHub: 3 failures → batched reads', () => {
  test('3 open errors → the waits are read in batches', async () => {
    let connectCount = 0
    const failFactory = (url: string, protocols: readonly string[]): WebSocket => {
      connectCount++
      const ws = new FakeWebSocket(url, protocols)
      ws.readyState = 0
      if (connectCount <= 3) {
        setTimeout(() => {
          ws.readyState = 3
          ws.onerror?.({} as Event)
        }, 1)
      } else {
        setTimeout(() => ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 }), 10)
      }
      return ws as unknown as WebSocket
    }
    const api = mockAxios({ ticketStatus: 200 })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, failFactory, api)

    const result = await hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 })
    expect(result.state).toBe('started')
    expect((api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
  }, 15_000)
})

describe('WaitHub: a rate-limited ticket mint', () => {
  test('reads the waits in batches and mints again after the retry hint', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    // No jitter: the second mint is due exactly at the hint.
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0)
    try {
      const fc = makeFakeConnector()
      const ws = fc.prepare()
      const api = mockAxios()
      const post = api.post as jest.Mock
      const get = api.get as jest.Mock
      const original = post.getMockImplementation()
      let mints = 0
      post.mockImplementation(async (...args: unknown[]) => {
        mints++
        if (mints === 1) {
          throw new RateLimitError('request rate limit exceeded', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 300 })
        }
        return original?.(...args)
      })
      // The batch minimum interval scaled down, so the 300 ms hint counts as
      // far away: the waits read in batches only while the next mint is.
      const hub = makeHub(fc, { api, idleCloseMs: 0, timings: { batchMinIntervalMs: 100 } })
      // A wait registered when the mint is refused is read at once...
      const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 120_000 })
      await jest.advanceTimersByTimeAsync(1)
      await expect(first).resolves.toMatchObject({ state: 'started' })
      // ...as is one that arrives during the pause, which mints nothing.
      const second = hub.wait('other-regiona', startedPredicate(), { timeout: 120_000 })
      await jest.advanceTimersByTimeAsync(1)
      await expect(second).resolves.toMatchObject({ state: 'started' })
      expect([mints, get.mock.calls.length]).toEqual([1, 2])
      // The next mint waits for the hint; meanwhile the sandbox reads as booting.
      get.mockImplementation(async () => ({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'booting')] }, headers: {} }))
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 120_000 })
      await jest.advanceTimersByTimeAsync(290)
      expect(mints).toBe(1)
      await jest.advanceTimersByTimeAsync(20)
      await drain()
      expect(mints).toBe(2)
      // The socket opened and sent its first frame: the third wait is no
      // longer read (a held read already on the wire may still finish).
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(1)
      const reads = get.mock.calls.length
      await jest.advanceTimersByTimeAsync(3_000)
      expect(get.mock.calls.length).toBe(reads)
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 2 })
      await expect(prom).resolves.toMatchObject({ state: 'started' })
      // Held batched reads, not plain reads.
      for (const [url, config] of get.mock.calls as Array<[string, { params?: Record<string, unknown> }]>) {
        expect(url).toBe('/sandboxes/batch-wait')
        expect(config.params?.['wait']).toBe('running')
      }
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })
})

describe('WaitHub: a rate-limited batched read', () => {
  test.each([
    ['the retry hint', undefined, 5_000],
    ['the retry hint, cut at the deadline', 3_000, 3_000],
  ])('waits for %s before the next read', async (_name, timeout, expectedMs) => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    const randomSpy = jest.spyOn(Math, 'random').mockReturnValue(0)
    try {
      const fc = makeFakeConnector()
      const api = mockAxios({ ticketStatus: 404 })
      const get = jest.spyOn(api, 'get')
        .mockRejectedValueOnce(new RateLimitError('request rate limit exceeded', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 5_000 }))
        .mockResolvedValueOnce({ data: { sandboxes: [sandboxDetail(SANDBOX_ID, 'running')] }, headers: {} })
      const hub = makeHub(fc, { api, idleCloseMs: 0 })
      let result: string | undefined
      const settled = hub.wait(SANDBOX_ID, startedPredicate(), { timeout }).then(
        (outcome) => (result = outcome.state),
        (error: Error) => (result = error.name),
      )
      await jest.advanceTimersByTimeAsync(1)
      expect(get).toHaveBeenCalledTimes(1)
      await jest.advanceTimersByTimeAsync(expectedMs - 3)
      // Still waiting through the delay: neither a second read nor an early end.
      expect(get).toHaveBeenCalledTimes(1)
      expect(result).toBeUndefined()
      await jest.advanceTimersByTimeAsync(5)
      await drain()
      expect(await settled).toBe(timeout === undefined ? 'started' : 'RequestTimeoutError')
      expect(get).toHaveBeenCalledTimes(timeout === undefined ? 2 : 1)
    } finally {
      randomSpy.mockRestore()
      jest.useRealTimers()
    }
  })
})

describe('WaitHub: shutdown during ticket mint', () => {
  test('closing the hub while ticket minting is pending never opens a socket afterwards', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios({ ticketDelayMs: 20 })
    const hub = new WaitHub(API_URL, API_KEY, { enabled: true, reconcileIntervalMs: 0 }, fc.factory.bind(fc) as never, api)
    hub.attach()
    void hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 }).catch(() => undefined)
    await drain()
    await hub.detach()
    await new Promise((resolve) => setTimeout(resolve, 40))
    expect(fc.count).toBe(0)
  })
})

// ---------------------------------------------------------------------------
// Disabled via env
// ---------------------------------------------------------------------------

describe('WaitHub: env disabled → batched reads', () => {
  test('DAYTONA_SANDBOX_EVENTS=0 skips WS and reads in batches', async () => {
    const savedEnv = process.env['DAYTONA_SANDBOX_EVENTS']
    process.env['DAYTONA_SANDBOX_EVENTS'] = '0'
    try {
      const fc = makeFakeConnector()
      const api = mockAxios()
      const hub = makeHub(fc, { enabled: true, api })
      const result = await hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
      expect(result.state).toBe('started')
      expect((api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
      expect(fc.count).toBe(0)
    } finally {
      if (savedEnv === undefined) delete process.env['DAYTONA_SANDBOX_EVENTS']
      else process.env['DAYTONA_SANDBOX_EVENTS'] = savedEnv
    }
  })
})

// ---------------------------------------------------------------------------
// Protocol fixture parity
// ---------------------------------------------------------------------------

describe('protocol fixture parity', () => {
  const fixturePath = resolve(join(__dirname, '../../contract/sandbox-events-protocol.json'))
  let fixture: Record<string, unknown>

  beforeAll(() => {
    fixture = JSON.parse(readFileSync(fixturePath, 'utf8')) as Record<string, unknown>
  })

  test('fixture has expected top-level keys', () => {
    expect(fixture).toHaveProperty('server_frames')
    expect(fixture).toHaveProperty('client_frames')
    expect(fixture).toHaveProperty('sdk_state_decoding')
    expect(fixture).toHaveProperty('version_rule')
  })

  test('every server snapshot/event wire state decodes correctly', () => {
    const serverFrames = fixture['server_frames'] as Array<{ name: string; frame: Record<string, unknown> }>
    const decoding = fixture['sdk_state_decoding'] as Record<string, string>
    for (const frameDef of serverFrames) {
      const frame = frameDef.frame
      if (frame['type'] !== 'snapshot' && frame['type'] !== 'event') continue
      expect(typeof frame['status']).toBe('string')
      const wire = String(frame['status'] ?? '')
      const expected = decoding[wire] ?? decoding['*'] ?? 'unknown'
      expect(sandboxState(wire)).toBe(expected)
    }
  })

  test('subscribe client frame shape matches fixture', () => {
    const clientFrames = fixture['client_frames'] as Array<{ name: string; frame: Record<string, unknown> }>
    const sub = clientFrames.find((f) => f.name === 'subscribe')!
    expect(sub).toBeDefined()
    const ids = sub.frame['ids'] as Array<Record<string, unknown>>
    expect(ids).toBeInstanceOf(Array)
    for (const entry of ids) {
      expect(entry).toHaveProperty('id')
      expect(entry).toHaveProperty('known')
    }
  })

  test('hub sends subscribe frame matching fixture shape', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    const subs = ws.sentFrames().filter((f) => f['type'] === 'subscribe')
    expect(subs.length).toBeGreaterThanOrEqual(1)
    expect(subs[0]!).toMatchObject({ type: 'subscribe', ids: expect.arrayContaining([expect.objectContaining({ id: SANDBOX_ID, known: false })]) })
    ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toBeDefined()
  })

  test('every server frame of the fixture drives a wait as the protocol says', async () => {
    const serverFrames = fixture['server_frames'] as Array<{ name: string; frame: Record<string, unknown> }>
    const decoding = fixture['sdk_state_decoding'] as Record<string, string>
    const running = { type: 'event', id: SANDBOX_ID, status: 'running', version: 99, error: null }
    const keepsWaiting = new Set(['error_limit', 'error_limit_inbound', 'error_malformed_frame', 'error_malformed_id', 'ping', 'pong'])
    for (const { name, frame: fixtureFrame } of serverFrames) {
      const frame: Record<string, unknown> = { ...fixtureFrame }
      // Frames about the waited sandbox name it; the id-less and malformed-id frames stay as they are.
      if (frame['id'] !== null && frame['id'] !== undefined && name !== 'error_malformed_id') frame['id'] = SANDBOX_ID
      const status = typeof frame['status'] === 'string' ? frame['status'] : 'failed'
      const fc = makeFakeConnector()
      // A confirming read shows what the frame reported.
      const hub = makeHub(fc, { api: mockAxios({ sandboxStatus: status }) })
      const ws = fc.prepare()
      let settled = false
      const wait = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
      void wait.then(() => { settled = true }, () => { settled = true })
      await drain()
      try {
        if (name === 'snapshot' || name === 'event' || name === 'event_failed') {
          const expected = decoding[status] ?? decoding['*'] ?? 'unknown'
          ws.inject(frame)
          if (expected === 'started') {
            await expect(wait).resolves.toEqual({ state: 'started', rawState: status, version: frame['version'] })
          } else if (expected === 'error') {
            // A terminal report is confirmed by one read, which shows it too.
            await expect(wait).rejects.toBeInstanceOf(SandboxTerminalStateError)
          } else {
            await drain()
            expect(settled).toBe(false)
            ws.inject(running)
            await expect(wait).resolves.toMatchObject({ state: 'started' })
          }
        } else if (name === 'event_start_timed_out') {
          // A wait that follows no fenced wake keeps waiting through a resting state.
          ws.inject(frame)
          await drain()
          expect(settled).toBe(false)
          ws.inject(running)
          await expect(wait).resolves.toMatchObject({ state: 'started' })
        } else if (name === 'error_not_found') {
          ws.inject(frame)
          await expect(wait).rejects.toBeInstanceOf(NotFoundError)
        } else if (keepsWaiting.has(name)) {
          ws.inject(frame)
          await drain()
          expect(settled).toBe(false)
          ws.inject(running)
          await expect(wait).resolves.toMatchObject({ state: 'started' })
        } else {
          throw new Error(`unhandled fixture frame ${name}`)
        }
      } finally {
        await hub.detach()
      }
    }
  })

  test('event_start_timed_out ends a fenced wake with QueueTimeoutError', async () => {
    const serverFrames = fixture['server_frames'] as Array<{ name: string; frame: Record<string, unknown> }>
    const frame: Record<string, unknown> = { ...serverFrames.find((f) => f.name === 'event_start_timed_out')!.frame, id: SANDBOX_ID }
    const api = mockAxios()
    ;(api.get as jest.Mock).mockImplementation(async () => ({
      data: { ...sandboxDetail(SANDBOX_ID, 'stopped'), version: frame['version'], start_pending: false, last_error: 'QUEUE_TIMEOUT', error: frame['error'] },
      headers: {},
    }))
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { api })
    const ws = fc.prepare()
    const predicate = targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroying', 'destroyed', 'error']), { fence: Number(frame['version']) })
    const wait = hub.wait(SANDBOX_ID, predicate, { timeout: 5000 })
    await drain()
    ws.inject(frame)
    await expect(wait).rejects.toBeInstanceOf(QueueTimeoutError)
    await hub.detach()
  })

  describe('event_start_timed_out', () => {
    const fenced = (fence: number) => targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroying', 'destroyed', 'error']), { fence })
    function frame(overrides: Record<string, unknown> = {}): Record<string, unknown> {
      const serverFrames = fixture['server_frames'] as Array<{ name: string; frame: Record<string, unknown> }>
      return { ...serverFrames.find((f) => f.name === 'event_start_timed_out')!.frame, id: SANDBOX_ID, ...overrides }
    }
    function apiReading(fields: Record<string, unknown>): AxiosInstance {
      const api = mockAxios()
      ;(api.get as jest.Mock).mockImplementation(async (url: string) => url === '/sandboxes/batch-wait'
        ? { data: { sandboxes: [{ ...sandboxDetail(SANDBOX_ID, 'stopped'), ...fields }] }, headers: {} }
        : { data: { ...sandboxDetail(SANDBOX_ID, 'stopped'), ...fields }, headers: {} })
      return api
    }

    test('ends a fenced wake with QueueTimeoutError once a read confirms it', async () => {
      const fc = makeFakeConnector()
      const frameError = String(frame()['error'])
      const hub = makeHub(fc, { api: apiReading({ version: 12, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: frameError }) })
      const ws = fc.prepare()
      const observed: WaitOutcome[] = []
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000, onObserved: (o) => { observed.push(o) } })
      await drain()
      ws.inject(frame())
      const error: unknown = await wait.catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ state: 'stopped', rawState: 'stopped', reason: frameError })
      // The frame's wake fields reach the observer.
      expect(observed[0]).toMatchObject({ state: 'stopped', startPending: false, lastError: 'QUEUE_TIMEOUT', cause: 'start_timed_out' })
      await hub.detach()
    })

    test('a newer read that ends the wake at the other resting state decides, not lag', async () => {
      const fc = makeFakeConnector()
      const api = apiReading({ status: 'paused', version: 13, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: 'timed out' })
      const hub = makeHub(fc, { api })
      const ws = fc.prepare()
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      await drain()
      ws.inject(frame({ version: 12 }))
      const error: unknown = await wait.catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ state: 'paused', rawState: 'paused', reason: 'timed out' })
      expect(api.get).toHaveBeenCalledTimes(1)
      await hub.detach()
    })

    test('an older read at the other resting state is still lag', async () => {
      const fc = makeFakeConnector()
      const api = apiReading({ status: 'paused', version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT' })
      const hub = makeHub(fc, { api })
      const ws = fc.prepare()
      let settled = false
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      void wait.then(() => { settled = true }, () => { settled = true })
      await drain()
      ws.inject(frame({ version: 12 }))
      for (let i = 0; i < 100 && (api.get as jest.Mock).mock.calls.length === 0; i++) await new Promise((r) => setTimeout(r, 10))
      await drain()
      expect(api.get).toHaveBeenCalled()
      expect(settled).toBe(false)
      await hub.detach()
    })

    test('a QueueTimeoutError from a confirming read carries the read\'s version', async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { api: apiReading({ version: 13, start_pending: false, last_error: 'QUEUE_TIMEOUT' }) })
      const ws = fc.prepare()
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      await drain()
      ws.inject(frame({ version: 12 }))
      const error: unknown = await wait.catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(observationVersion(error as Error)).toBe(13)
      await hub.detach()
    })

    test('a QueueTimeoutError from the held state carries its version', async () => {
      const fc = makeFakeConnector()
      // The confirming read fails: the held state is the outcome.
      const hub = makeHub(fc, { api: mockAxios({ getStatus: 503 }) })
      const ws = fc.prepare()
      const background = hub.wait(SANDBOX_ID, targetPredicate(new Set(['destroyed']), new Set()), { timeout: 5000 })
      void background.catch(() => undefined)
      await drain()
      ws.inject(frame({ version: 12 }))
      await drain()
      const error: unknown = await hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(observationVersion(error as Error)).toBe(12)
      await hub.detach()
    })

    test.each([
      // The read names start_pending only: the report's last_error decides.
      ['the last_error a read leaves out', { start_pending: false }, QueueTimeoutError],
      // The read clears last_error: the report's does not stand in for it.
      ['the start_pending a read leaves out, and not the last_error it clears', { last_error: null }, SandboxTerminalStateError],
    ] as const)('a read at the report\'s version takes from it %s', async (_kind, fields, expected) => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { api: apiReading({ version: 12, ...fields }) })
      const ws = fc.prepare()
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      await drain()
      // No cause: only the wake fields can make it a queue timeout.
      ws.inject(frame({ version: 12, cause: '' }))
      const error: unknown = await wait.catch((e: unknown) => e)
      expect(error).toBeInstanceOf(SandboxTerminalStateError)
      expect((error as Error).constructor).toBe(expected)
      await hub.detach()
    })

    test('a read whose start_pending is null takes the report\'s, so one read decides', async () => {
      const fc = makeFakeConnector()
      const api = apiReading({ version: 12, start_pending: null })
      const hub = makeHub(fc, { api })
      const ws = fc.prepare()
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      await drain()
      ws.inject(frame({ version: 12, cause: '' }))
      await expect(wait).rejects.toBeInstanceOf(QueueTimeoutError)
      expect(api.get).toHaveBeenCalledTimes(1)
      await hub.detach()
    })

    test("the frame's cause decides when the confirming read carries no last_error", async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { api: apiReading({ version: 12, start_pending: false }) })
      const ws = fc.prepare()
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      await drain()
      ws.inject(frame({ last_error: null }))
      await expect(wait).rejects.toBeInstanceOf(QueueTimeoutError)
      await hub.detach()
    })

    test('a null last_error is sent (a clear); a frame without the field sends none', async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      const observed: WaitOutcome[] = []
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5_000, onObserved: (o) => { observed.push(o) } })
      await drain()
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'starting', version: 11, error: null })
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 12, error: null, start_pending: false, last_error: null })
      await expect(wait).resolves.toMatchObject({ state: 'started' })
      expect(observed[0]).not.toHaveProperty('lastErrorSent')
      expect(observed[1]).toMatchObject({ state: 'started', lastErrorSent: true })
      expect(observed[1]?.lastError).toBeUndefined()
      await hub.detach()
    })

    test('a snapshot older than the fence decides nothing; a later running does', async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      const observed: WaitOutcome[] = []
      const wait = hub.wait(SANDBOX_ID, fenced(13), { timeout: 5000, onObserved: (o) => { observed.push(o) } })
      await drain()
      ws.inject({ ...frame(), type: 'snapshot', cause: undefined })
      await drain()
      // The stale frame reaches no observer: the handle keeps the pending wake.
      expect(observed).toEqual([])
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 14, error: null, start_pending: false })
      await expect(wait).resolves.toMatchObject({ state: 'started' })
      expect(observed.map((o) => o.state)).toEqual(['started'])
      await hub.detach()
    })

    test('stopped with a start pending keeps a fenced wake waiting', async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      let settled = false
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5000 })
      void wait.then(() => { settled = true }, () => { settled = true })
      await drain()
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'stopped', version: 10, error: null, start_pending: true })
      await drain()
      expect(settled).toBe(false)
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 11, error: null, start_pending: false })
      await expect(wait).resolves.toMatchObject({ state: 'started' })
      await hub.detach()
    })

    test.each([
      // Items with the wake fields decide the fenced waits: one request.
      ['with the wake fields: one batch-wait', { start_pending: false, last_error: 'QUEUE_TIMEOUT' }, false],
      // An older server's items omit start_pending: each sandbox is read plainly.
      ['without start_pending: then plain reads', {}, true],
      // Version 0: the server could not version the items.
      ['at version 0: then plain reads', { version: 0, start_pending: false, last_error: 'QUEUE_TIMEOUT' }, true],
    ] as const)('the confirming reads of fenced waits on several sandboxes, batch-wait items %s', async (_kind, itemFields, plainAfter) => {
      const ids = [SANDBOX_ID, 'def-regiona', 'ghi-regiona']
      const reportError = String(frame()['error'])
      const api = mockAxios()
      const full = (id: string) => ({ ...sandboxDetail(id, 'stopped'), version: 12, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: reportError })
      ;(api.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: { ids?: string } }) => {
        if (url === '/sandboxes/batch-wait') {
          const asked = String(config?.params?.ids ?? '').split(',')
          return { data: { sandboxes: asked.map((id) => ({ ...sandboxDetail(id, 'stopped'), version: 12, error: reportError, ...itemFields })) }, headers: {} }
        }
        return { data: full(decodeURIComponent(url.split('/').pop() ?? '')), headers: {} }
      })
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { api })
      const ws = fc.prepare()
      const waits = ids.map((id) => hub.wait(id, fenced(10), { timeout: 5_000 }).then(() => undefined, (e: unknown) => e))
      await drain()
      for (const id of ids) ws.inject(frame({ id }))
      const errors = await Promise.all(waits)
      for (const error of errors) expect(error).toBeInstanceOf(QueueTimeoutError)
      const urls = (api.get as jest.Mock).mock.calls.map(([url]) => url)
      expect(urls[0]).toBe('/sandboxes/batch-wait')
      expect(urls.slice(1).sort()).toEqual(plainAfter ? ids.map((id) => `/sandboxes/${id}`).sort() : [])
      await hub.detach()
    })

    test.each([
      // The batch answers while the fenced wait has joined: the resumes take it.
      ['answered in flight', true, 'stopped'],
      // The batch fails while the fenced wait has joined: the resumes take
      // the report, the fenced wait reads plainly and sees the start run.
      ['failed in flight', true, 'fail'],
      // The batch answered before the fenced wait joined, refuting the report
      // for the resumes, whose re-reads go on: the answer is stored.
      ['stored', false, 'starting'],
    ] as const)('a fenced wait that joins a report a batch-wait confirms (%s) gets its own plain read', async (_kind, inFlight, batch) => {
      // These batch-wait items carry no wake fields (an older server): a
      // fenced start that joins the report takes none of that answer (or
      // failure). The re-reads are pushed
      // out past the start's budget and the final check is off, so only an
      // immediate plain read can decide the start.
      const other = 'def-regiona'
      const reportError = String(frame()['error'])
      let answerBatch: () => void = () => undefined
      const batchAnswered = new Promise<void>((resolve) => { answerBatch = resolve })
      const api = mockAxios()
      ;(api.get as jest.Mock).mockImplementation(async (url: string) => {
        if (url === '/sandboxes/batch-wait') {
          await batchAnswered
          if (batch === 'fail') throw createDaytonaError('batch refused', 409, 'CONFLICT', 'DAYTONA_API')
          return { data: { sandboxes: [SANDBOX_ID, other].map((id) => ({ ...sandboxDetail(id, batch), version: 8, error: reportError })) }, headers: {} }
        }
        const id = decodeURIComponent(url.split('/').pop() ?? '')
        return batch === 'fail'
          ? { data: { ...sandboxDetail(id, 'running'), version: 9, start_pending: false }, headers: {} }
          : { data: { ...sandboxDetail(id, 'stopped'), version: 9, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: reportError }, headers: {} }
      })
      const calls = (): string[] => (api.get as jest.Mock).mock.calls.map(([url]) => String(url))
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { api, timings: { confirmRereadMs: [600_000], confirmRereadMaxMs: 600_000, finalCheckReserveMs: 0 } })
      const ws = fc.prepare()
      const resume = targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['stopped', 'destroying', 'destroyed', 'error']))
      const resumes = [SANDBOX_ID, other].map((id) => hub.wait(id, resume, { timeout: 30_000 }).then(() => undefined, (e: unknown) => e))
      await drain()
      for (const id of [SANDBOX_ID, other]) ws.inject(frame({ id, version: 7 }))
      await waitUntil(() => calls().includes('/sandboxes/batch-wait'))
      if (!inFlight) {
        answerBatch()
        await drain()
      }
      const start = hub.wait(SANDBOX_ID, fenced(5), { timeout: 2_000 }).then((o) => o, (e: unknown) => e)
      await drain()
      ws.inject(frame({ version: 7 }))
      await drain()
      answerBatch()
      const result = await start
      if (batch === 'fail') expect(result).toMatchObject({ state: 'started' })
      else expect(result).toBeInstanceOf(QueueTimeoutError)
      expect(calls()).toEqual(['/sandboxes/batch-wait', `/sandboxes/${SANDBOX_ID}`])
      await hub.detach()
      await Promise.all(resumes)
    })

    test.each([
      ['the report\'s version', { status: 'stopped', version: 12 }, true],
      ['a newer version', { status: 'stopped', version: 13 }, false],
      ['an older version', { status: 'stopped', version: 11 }, false],
      ['another status', { status: 'paused', version: 12 }, false],
    ])('a confirming read without start_pending at %s takes the report\'s wake fields: %p', async (_kind, lagging, carries) => {
      // A read that says nothing of the wake (an API that leaves the fields
      // out) confirms the report's only at its status and very version: a
      // newer one may follow another wake.
      const api = mockAxios()
      ;(api.get as jest.Mock).mockImplementation(async (url: string) => {
        if (url === '/sandboxes/batch-wait') throw new Error('a fenced wait read batch-wait')
        return { data: { ...sandboxDetail(SANDBOX_ID, lagging.status), version: lagging.version }, headers: {} }
      })
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { api })
      const ws = fc.prepare()
      let settled = false
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5_000 })
      void wait.then(() => { settled = true }, () => { settled = true })
      await drain()
      ws.inject(frame())
      if (carries) {
        await expect(wait).rejects.toBeInstanceOf(QueueTimeoutError)
      } else {
        await waitUntil(() => (api.get as jest.Mock).mock.calls.length >= 1)
        await drain()
        expect(settled).toBe(false)
        ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 14, error: null, start_pending: false })
        await expect(wait).resolves.toMatchObject({ state: 'started' })
      }
      await hub.detach()
    })

    test('a snapshot older than the fence answering a fresh subscribe leaves the confirmation pending', async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      // An earlier wait's subscribe is on the wire, its snapshot not yet in.
      const earlier = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5_000 }).catch(() => undefined)
      await drain()
      let settled = false
      const wait = hub.wait(SANDBOX_ID, fenced(10), { timeout: 5_000, confirmHeld: true })
      void wait.then(() => { settled = true }, () => { settled = true })
      await drain()
      const waiters = (hub as unknown as { waiters: Map<string, Array<{ confirmSince?: number }>> }).waiters
      const confirming = () => waiters.get(SANDBOX_ID)?.find((w) => w.confirmSince !== undefined)
      expect(confirming()).toBeDefined()
      const subscribes = () => ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
      await waitUntil(() => subscribes() >= 2)
      // The first snapshot answers the earlier subscribe, the second the fresh
      // one; both predate the fence and settle nothing.
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 5, error: null })
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 5, error: null })
      await drain()
      expect(settled).toBe(false)
      expect(confirming()).toBeDefined()
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 11, error: null, start_pending: false })
      await expect(wait).resolves.toMatchObject({ state: 'started' })
      await earlier
      await hub.detach()
    })

    test('a wait without a fence ignores the new fields: stopped is not terminal for a start', async () => {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      let settled = false
      const wait = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
      void wait.then(() => { settled = true }, () => { settled = true })
      await drain()
      ws.inject({ ...frame(), extra_field: { nested: true }, cause: 'some_future_cause' })
      await drain()
      expect(settled).toBe(false)
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'running', version: 13, error: null })
      await expect(wait).resolves.toEqual({ state: 'started', rawState: 'running', version: 13 })
      await hub.detach()
    })
  })

  test('error_codes in fixture are all known (NOT_FOUND, LIMIT, MALFORMED)', () => {
    const codes = fixture['error_codes'] as string[]
    expect(codes).toContain('NOT_FOUND')
    expect(codes).toContain('LIMIT')
    expect(codes).toContain('MALFORMED')
  })

  test('id-less LIMIT retries live subscriptions instead of dropping them', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'error', id: null, code: 'LIMIT', message: 'inbound frame rate' })
    for (let i = 0; i < 60; i++) {
      await new Promise((r) => setTimeout(r, 50))
      if (ws.sentFrames().filter((f) => f['type'] === 'subscribe').length >= 2) break
    }
    expect(ws.sentFrames().filter((f) => f['type'] === 'subscribe').length).toBeGreaterThanOrEqual(2)
    ws.inject({ type: 'error', id: null, code: 'MALFORMED', message: 'invalid frame' })
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  })
})

// ---------------------------------------------------------------------------
// Close / cleanup
// ---------------------------------------------------------------------------

describe('WaitHub: a spent budget never becomes an unbounded wait', () => {
  test('the fallback rejects with RequestTimeoutError when the deadline has passed', async () => {
    // `0` means UNBOUNDED to every timeout argument in this SDK, so it must
    // never be produced by arithmetic on a deadline that already passed —
    // a wait that falls back after its budget is spent has timed out.
    const fc = makeFakeConnector()
    // The race this guards: the hub falls back AFTER the budget is spent but
    // BEFORE the waiter's own timer has run. Reproduced by blocking the event
    // loop past the deadline — when it unblocks, the mint's 404 and the
    // fallback chain are microtasks and run before the due timer, cancelling
    // it. Pre-fix the spent budget became `0`, which every timeout argument
    // in this SDK reads as UNBOUNDED, and the wait polled on forever.
    const api = mockAxios({ ticketStatus: 404, ticketDelayMs: 10 })
    const hub = new WaitHub(
      API_URL,
      API_KEY,
      { enabled: true, reconcileIntervalMs: 0 },
      fc.factory.bind(fc) as never,
      api,
    )
    const deadlinePassed = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 50 })
    const until = Date.now() + 150
    while (Date.now() < until) {
      /* block the loop so the waiter's timer is overdue, not fired */
    }
    await expect(deadlinePassed).rejects.toMatchObject({ statusCode: 408, code: 'REQUEST_TIMEOUT' })
  })
})

// A refusal is an answer, not silence: the server said it is sending no
// snapshot for this id, so a waiter that keeps waiting waits forever. Same
// scenarios as the Python twin's TestRefusedSubscription.
describe('WaitHub: a refused subscription', () => {
  test('LIMIT is retried rather than waited out', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 })
    await drain()
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'LIMIT', message: 'subscriptions per socket' })
    for (let i = 0; i < 60; i++) {
      await new Promise((r) => setTimeout(r, 50))
      if (ws.sentFrames().filter((f) => f['type'] === 'subscribe').length >= 2) break
    }
    expect(ws.sentFrames().filter((f) => f['type'] === 'subscribe').length).toBeGreaterThanOrEqual(2)
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
    await expect(prom).resolves.toMatchObject({ state: 'started' })
  }, 15_000)

  test('LIMIT retries are batched into one subscribe frame per tick', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const otherId = 'def-regiona'
    const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 })
    const second = hub.wait(otherId, startedPredicate(), { timeout: 30_000 })
    await drain()
    const initialFrames = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'LIMIT', message: 'subscriptions per socket' })
    ws.inject({ type: 'error', id: otherId, code: 'LIMIT', message: 'subscriptions per socket' })
    for (let i = 0; i < 60; i++) {
      await new Promise((r) => setTimeout(r, 50))
      if (ws.sentFrames().filter((f) => f['type'] === 'subscribe').length > initialFrames) break
    }
    const retryFrames = ws.sentFrames().filter((f) => f['type'] === 'subscribe')
    expect(retryFrames).toHaveLength(initialFrames + 1)
    expect(retryFrames.at(-1)).toMatchObject({
      type: 'subscribe',
      ids: expect.arrayContaining([
        expect.objectContaining({ id: SANDBOX_ID }),
        expect.objectContaining({ id: otherId }),
      ]),
    })
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
    ws.inject({ type: 'snapshot', id: otherId, status: 'running', version: 1, error: null })
    await expect(Promise.all([first, second])).resolves.toMatchObject([
      { state: 'started' },
      { state: 'started' },
    ])
  }, 15_000)

  test('MALFORMED fails the waiter — retrying cannot fix the id', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 })
    await drain()
    ws.inject({ type: 'error', id: SANDBOX_ID, code: 'MALFORMED', message: 'invalid sandbox id' })
    await expect(prom).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST' })

    // The optimistic local subscription is released: a later wait on the
    // same id must send a subscribe, not assume it already has one and wait
    // out its timeout.
    const before = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
    const again = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 })
    await drain()
    await new Promise((r) => setTimeout(r, 60))
    expect(ws.sentFrames().filter((f) => f['type'] === 'subscribe').length).toBe(before + 1)
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
    await expect(again).resolves.toMatchObject({ state: 'started' })
  })
})

describe('WaitHub: fresh subscribe batching', () => {
  test('300 waits in one tick send one subscribe frame carrying 300 ids', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { subscribeFlushMs: 10 } })
      const ws = fc.prepare()
    const bootstrap = hub.wait('bootstrap-regiona', startedPredicate(), { timeout: 30_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(10)
      await drain()
    ws.inject({ type: 'snapshot', id: 'bootstrap-regiona', status: 'running', version: 1 })
      await expect(bootstrap).resolves.toMatchObject({ state: 'started' })
      const initialFrames = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
      const waits = Array.from({ length: 300 }, (_, i) =>
      hub.wait(`id${i}-regiona`, startedPredicate(), { timeout: 0 }).catch(() => undefined),
      )
      for (let i = 0; i < 30; i++) {
        await drain()
        const waiterCount = [...((hub as unknown as { waiters: Map<string, Array<unknown>> }).waiters.values())]
          .reduce((sum, list) => sum + list.length, 0)
        if (waiterCount === 300) break
      }
      await jest.advanceTimersByTimeAsync(10)
      await drain()
      const subscribeFrames = ws.sentFrames().filter((f) => f['type'] === 'subscribe')
      expect(subscribeFrames).toHaveLength(initialFrames + 1)
      expect((subscribeFrames.at(-1)!['ids'] as Array<unknown>)).toHaveLength(300)
      await hub.detach()
      await Promise.all(waits)
    } finally {
      jest.useRealTimers()
    }
  })

  test('2500 waits in one tick are chunked into 1000/1000/500 ids', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { subscribeFlushMs: 10 } })
      const ws = fc.prepare()
    const bootstrap = hub.wait('bootstrap-regiona', startedPredicate(), { timeout: 30_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(10)
      await drain()
    ws.inject({ type: 'snapshot', id: 'bootstrap-regiona', status: 'running', version: 1 })
      await expect(bootstrap).resolves.toMatchObject({ state: 'started' })
      const initialFrames = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
      const waits = Array.from({ length: 2_500 }, (_, i) =>
      hub.wait(`id${i}-regiona`, startedPredicate(), { timeout: 0 }).catch(() => undefined),
      )
      for (let i = 0; i < 60; i++) {
        await drain()
        const waiterCount = [...((hub as unknown as { waiters: Map<string, Array<unknown>> }).waiters.values())]
          .reduce((sum, list) => sum + list.length, 0)
        if (waiterCount === 2_500) break
      }
      await jest.advanceTimersByTimeAsync(10)
      await drain()
      const subscribeFrames = ws.sentFrames().filter((f) => f['type'] === 'subscribe')
      expect(subscribeFrames).toHaveLength(initialFrames + 3)
      expect(subscribeFrames.slice(initialFrames).map((frame) => (frame['ids'] as Array<unknown>).length)).toEqual([1000, 1000, 500])
      await hub.detach()
      await Promise.all(waits)
    } finally {
      jest.useRealTimers()
    }
  })

  test('an id subscribed and released within one flush window sends neither subscribe nor unsubscribe', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { subscribeFlushMs: 10 } })
      const ws = fc.prepare()
    const bootstrap = hub.wait('bootstrap-regiona', startedPredicate(), { timeout: 30_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(10)
      await drain()
    ws.inject({ type: 'snapshot', id: 'bootstrap-regiona', status: 'running', version: 1 })
      await expect(bootstrap).resolves.toMatchObject({ state: 'started' })
      await jest.advanceTimersByTimeAsync(10)
      await drain()
      const before = ws.sentFrames().filter((f) => f['type'] === 'subscribe').length
      const unsubBefore = ws.sentFrames().filter((f) => f['type'] === 'unsubscribe').length
      const wait = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 1 }).catch(() => undefined)
      for (let i = 0; i < 10; i++) {
        await drain()
        const waiterCount = [...((hub as unknown as { waiters: Map<string, Array<unknown>> }).waiters.values())]
          .reduce((sum, list) => sum + list.length, 0)
        if (waiterCount === 1) break
      }
      await jest.advanceTimersByTimeAsync(1)
      await drain()
      await jest.advanceTimersByTimeAsync(9)
      await drain()
      expect(ws.sentFrames().filter((f) => f['type'] === 'subscribe')).toHaveLength(before)
      expect(ws.sentFrames().filter((f) => f['type'] === 'unsubscribe')).toHaveLength(unsubBefore)
      await wait
      await hub.detach()
    } finally {
      jest.useRealTimers()
    }
  })

  test('a released id re-awaited and dropped in one window is still unsubscribed', async () => {
    // release -> re-await -> drop within one flush window: the re-await cancels
    // the pending unsubscribe, the drop cancels the pending subscribe, but the
    // server still holds the id from the first wait.
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc, { timings: { subscribeFlushMs: 10 } })
      const ws = fc.prepare()
    const bootstrap = hub.wait('bootstrap-regiona', startedPredicate(), { timeout: 30_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(10)
      await drain()
    ws.inject({ type: 'snapshot', id: 'bootstrap-regiona', status: 'running', version: 1 })
      await expect(bootstrap).resolves.toMatchObject({ state: 'started' })

      const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 })
      await drain()
      await jest.advanceTimersByTimeAsync(10)
      await drain()
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
      await expect(first).resolves.toMatchObject({ state: 'started' })
      // The release's unsubscribe is now pending in this window.

      const again = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 2 }).catch(() => undefined)
      await drain()
      await jest.advanceTimersByTimeAsync(3)
      await drain()
      await again
      await jest.advanceTimersByTimeAsync(20)
      await drain()
      const unsubscribed = ws
        .sentFrames()
        .filter((f) => f['type'] === 'unsubscribe')
        .flatMap((f) => f['ids'] as string[])
        .filter((id) => id === SANDBOX_ID)
      expect(unsubscribed).toEqual([SANDBOX_ID])
      await hub.detach()
    } finally {
      jest.useRealTimers()
    }
  })
})

// A `4401` means "mint a fresh ticket" — once. If the mint keeps succeeding
// and the socket keeps being refused, minting again as fast as the loop
// allows is a hot loop against the API. Same scenario as the
// Python twin's TestCredentialRefusal.
describe('WaitHub: a repeatedly refused credential', () => {
  test('fails the waiters instead of spinning on fresh tickets', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const seen = new Set<unknown>()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30_000 })
    const rejection = expect(prom).rejects.toMatchObject({ statusCode: 401 })
    for (let i = 0; i < 40; i++) {
      await drain(5)
      const ws = fc.count > 0 ? fc.last : undefined
      if (ws !== undefined && !seen.has(ws)) {
        seen.add(ws)
        ws.close(4401)
      }
      await new Promise((r) => setTimeout(r, 60))
    }
    await rejection
    // It gave up rather than minting without end.
    expect(seen.size).toBeLessThanOrEqual(4)
  }, 15_000)

  test('resets credential refusals after a session delivers frames', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    const ws1 = fc.prepare()
    const ws2 = fc.prepare()
    const ws3 = fc.prepare()
    const ws4 = fc.prepare()

    const waiting = hub.wait(
      SANDBOX_ID,
      targetPredicate(new Set(['paused']), new Set(['destroying', 'destroyed', 'error'])),
      { timeout: 10_000 },
    )

    await drain()
    ws1.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1 })
    ws1.inject({ type: 'ping' })
    ws1.close(4401)

    await new Promise((resolve) => setTimeout(resolve, 250))
    await drain(20)
    ws2.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 2 })
    ws2.inject({ type: 'ping' })
    ws2.close(4401)

    await new Promise((resolve) => setTimeout(resolve, 250))
    await drain(20)
    ws3.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 3 })
    ws3.inject({ type: 'ping' })
    ws3.close(4401)

    await new Promise((resolve) => setTimeout(resolve, 250))
    await drain(20)
    ws4.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'paused', version: 4 })

    await expect(waiting).resolves.toMatchObject({ state: 'paused', rawState: 'paused' })
    expect(fc.count).toBe(4)
  }, 15_000)
})

describe('WaitHub: an oversized server frame', () => {
  test('closes the socket 1009 instead of parsing it', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 0 })
    const ws = fc.prepare()
    void hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 2_000 }).catch(() => undefined)
    await drain()
    ws.injectRaw('x'.repeat(MAX_SERVER_FRAME_BYTES + 1))
    await drain()
    expect(ws.readyState).toBe(3)
    expect(ws.closeCode).toBe(1009)
  })

  test('counts UTF-8 bytes, not UTF-16 units', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 0 })
    const ws = fc.prepare()
    void hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 2_000 }).catch(() => undefined)
    await drain()
    // Under the cap in UTF-16 units, three times it in UTF-8 bytes.
    ws.injectRaw('€'.repeat(MAX_SERVER_FRAME_BYTES / 2))
    await drain()
    expect(ws.closeCode).toBe(1009)
  })
})

describe('WaitHub: a frame nested past JSON_MAX_DEPTH', () => {
  // A snapshot (depth 1) carrying an unknown field nested to `depth`: 600 is
  // read, 601 is skipped like an undecodable frame, as in Python.
  const nestedSnapshot = (depth: number, version: number): string =>
    `{"type":"snapshot","id":"${SANDBOX_ID}","status":"running","version":${version},"extra":${'['.repeat(depth - 1)}${']'.repeat(depth - 1)}}`

  test('is ignored, and a later valid snapshot still resolves the wait', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 0 })
    const ws = fc.prepare()
    let settled = false
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 }).finally(() => { settled = true })
    await drain()
    ws.injectRaw(nestedSnapshot(601, 1))
    await drain()
    expect(settled).toBe(false)
    expect(ws.readyState).toBe(1)
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 2, error: null })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })

  test('reads a frame nested exactly JSON_MAX_DEPTH deep', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 0 })
    const ws = fc.prepare()
    const waiting = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 })
    await drain()
    ws.injectRaw(nestedSnapshot(600, 1))
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })
})

describe('WaitHub: idle close', () => {
  test('idleCloseMs: 0 keeps a socket with no waiters open', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 0 })
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
    await prom
    await new Promise((r) => setTimeout(r, 1_200))
    expect(ws.readyState).toBe(1)
  })

  test('a releasable socket stays open while idle and stops holding the event loop', async () => {
    // Spaced waits must reuse the socket (no ticket per wait), and an idle
    // socket must not keep the process alive.
    const fc = makeFakeConnector()
    const api = mockAxios()
    const hub = makeHub(fc, { api })
    const ws = fc.prepare()
    const calls: string[] = []
    trackLoopHandle(ws as unknown as WebSocket, { ref: () => calls.push('ref'), unref: () => calls.push('unref') })
    for (let i = 0; i < 3; i++) {
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
      await drain()
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: i + 1, error: null })
      await prom
      expect(calls[calls.length - 1]).toBe('unref')
    }
    expect(calls).toEqual(['unref', 'ref', 'unref', 'ref', 'unref'])
    expect(fc.count).toBe(1)
    expect((api.post as jest.Mock).mock.calls.length).toBe(1)
    expect(ws.readyState).toBe(1)
  })

  test('a socket that cannot be released closes after the fallback idle default', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = makeHub(fc)
      const ws = fc.prepare()
      const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 60_000 })
      await drain()
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
      await prom
      jest.advanceTimersByTime(DEFAULT_IDLE_CLOSE_WITHOUT_UNREF_MS - 1)
      expect(ws.readyState).toBe(1)
      jest.advanceTimersByTime(2)
      expect(ws.readyState).toBe(3)
    } finally {
      jest.useRealTimers()
    }
  })

  test('a socket whose waiters all left during the handshake is released at once', async () => {
    const fc = makeFakeConnector()
    let releaseMint!: () => void
    const gate = new Promise<void>((r) => { releaseMint = r })
    const api = mockAxios()
    const post = api.post as jest.Mock
    const original = post.getMockImplementation()
    post.mockImplementation(async (...args: unknown[]) => {
      await gate
      return original?.(...args)
    })
    // No final check: with the mint held the socket has no open connection,
    // so the final check's unsent read would run and decide the 30 ms wait.
    const hub = makeHub(fc, { api, timings: { finalCheckReserveMs: 0 } })
    const ws = fc.prepare()
    const calls: string[] = []
    trackLoopHandle(ws as unknown as WebSocket, { ref: () => calls.push('ref'), unref: () => calls.push('unref') })
    await expect(hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 30 })).rejects.toThrow()
    releaseMint()
    await drain()
    expect(fc.count).toBe(1)
    expect(calls).toEqual(['unref'])
  })

  test('a socket stays open past the client ping armed for a waiter that timed out', async () => {
    const fc = makeFakeConnector()
    const api = mockAxios()
    // No final check: the socket never answers the re-subscribe, so the
    // final check's read would decide the 100 ms wait.
    const hub = makeHub(fc, { api, idleCloseMs: 0, timings: { clientPingAfterMs: 150, finalCheckReserveMs: 0 } })
    const ws = fc.prepare()
    const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 100 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'booting', version: 1 })
    await expect(first).rejects.toThrow()
    await new Promise((r) => setTimeout(r, 200))
    expect(ws.readyState).toBe(1)
    expect(ws.sentFrames().some((f) => f['type'] === 'ping')).toBe(false)
    const second = hub.wait('other-regiona', startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: 'other-regiona', status: 'running', version: 1 })
    await second
    expect(fc.count).toBe(1)
    expect((api.post as jest.Mock).mock.calls.length).toBe(1)
    expect(ws.readyState).toBe(1)
  })

  test('idleCloseMs closes the socket once the last waiter leaves', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 20 })
    const ws = fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
    await prom
    expect(ws.readyState).toBe(1)
    await new Promise((r) => setTimeout(r, 60))
    expect(ws.readyState).toBe(3)
  })

  test('a new waiter before the deadline cancels the idle close', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc, { idleCloseMs: 60 })
    const ws = fc.prepare()
    const first = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5000 })
    await drain()
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'running', version: 1, error: null })
    await first
    const second = hub.wait('other-regiona', startedPredicate(), { timeout: 5000 })
    await drain()
    await new Promise((r) => setTimeout(r, 90))
    expect(ws.readyState).toBe(1)
    ws.inject({ type: 'snapshot', id: 'other-regiona', status: 'running', version: 1, error: null })
    await second
  })
})

describe('WaitHub: close', () => {
  test('detach() closes hub when last ref released and rejects waiters', async () => {
    const fc = makeFakeConnector()
    const hub = makeHub(fc)
    hub.attach()
    fc.prepare()
    const prom = hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 10_000 })
    await drain()
    await hub.detach()
    // The hub closes when its last client does.
    await expect(prom).rejects.toBeInstanceOf(ClientClosedError)
    expect(hub.closed).toBe(true)
  })

  test('ref-counted: two refs need two detaches to close', async () => {
    const hub = makeHub(makeFakeConnector())
    hub.attach()
    hub.attach()
    expect(hub.closed).toBe(false)
    await hub.detach()
    expect(hub.closed).toBe(false)
    await hub.detach()
    expect(hub.closed).toBe(true)
  })

  test('hub close terminates a ws socket whose close handshake stalls', async () => {
    jest.useFakeTimers({ doNotFake: ['setImmediate', 'nextTick', 'queueMicrotask'] })
    try {
      const fc = makeFakeConnector()
      const hub = new WaitHub(
        API_URL,
        API_KEY,
        { enabled: true, reconcileIntervalMs: 0 },
        fc.factory.bind(fc) as never,
        mockAxios(),
        { closeGraceMs: 5 },
      )
      hub.attach()
      const ws = fc.prepare() as FakeWebSocket & { terminate: jest.Mock }
      ws.close = jest.fn(() => { ws.readyState = 2 })
      ws.terminate = jest.fn(() => {
        ws.readyState = 3
        ws.onclose?.({ code: 1006, reason: '', wasClean: false } as CloseEvent)
      })
      void hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 5_000 }).catch(() => undefined)
      await drain()
      await hub.detach()
      await jest.advanceTimersByTimeAsync(5)
      expect(ws.terminate).toHaveBeenCalledTimes(1)
    } finally {
      jest.useRealTimers()
    }
  })
})

// ---------------------------------------------------------------------------
// Events destination header
// ---------------------------------------------------------------------------

describe('eventDestinationFromHeaders', () => {
  test('reads x-daytona-cell', () => {
    expect(eventDestinationFromHeaders({ 'x-daytona-cell': 'destination-a' })).toBe('destination-a')
  })
  test('ignores unrelated headers', () => {
    expect(eventDestinationFromHeaders({ 'x-test-header': 'unrelated' })).toBe('')
    expect(eventDestinationFromHeaders({ 'x-test-header': 'unrelated', 'x-daytona-cell': 'destination-new' })).toBe('destination-new')
  })
  test('matches the header name case-insensitively (axios keeps the wire case)', () => {
    expect(eventDestinationFromHeaders(new AxiosHeaders({ 'X-Daytona-Cell': 'destination-h' }))).toBe('destination-h')
    expect(eventDestinationFromHeaders({ 'X-Daytona-Cell': 'destination-p' })).toBe('destination-p')
  })
  test('nothing set, or no headers at all', () => {
    expect(eventDestinationFromHeaders({})).toBe('')
    expect(eventDestinationFromHeaders(undefined)).toBe('')
  })
})

describe('a terminal state the hub reports, on the real hub', () => {
  // A wait that rejects from a state the hub already holds for the sandbox
  // carries the reported wire status (its confirming read decides). The Python twin
  // is in tests/test_terminal_report.py.
  async function hold(state: string, api?: AxiosInstance) {
    const fc = makeFakeConnector()
    const ws = fc.prepare()
    const hub = makeHub(fc, api === undefined ? {} : { api })
    // A waiter that treats nothing as terminal keeps the subscription, and so
    // the state the hub holds, alive.
    const keeper = hub.wait(SANDBOX_ID, targetPredicate(new Set(['destroyed']), new Set()), { timeout: 30_000 }).catch(() => undefined)
    await waitUntil(() => subscribes(ws) === 1)
    ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: state, version: 1 })
    await drain()
    return { hub, keeper, ws }
  }
  const subscribes = (ws: FakeWebSocket): number => ws.sentFrames().filter((f) => f['type'] === 'subscribe').length

  test('runs the final check by default and reads once when the socket stays silent', async () => {
    // The production final check: with min(15 s, budget / 4) left the wait
    // re-subscribes; no frame follows, so it reads once, in a batch.
    const fc = makeFakeConnector()
    const ws = fc.prepare()
    const api = mockAxios()
    const hub = makeHub(fc, { api, timings: { pongDeadlineMs: 50 } })
    try {
      const outcome = await hub.wait(SANDBOX_ID, startedPredicate(), { timeout: 400 })
      expect(outcome.state).toBe('started')
      expect(subscribes(ws)).toBe(2)
      expect((api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
    } finally {
      await hub.detach()
    }
  })

  test.each(['failed', 'lost'])('a wait rejected from a held %s state carries its wire status', async (state) => {
    const { hub, keeper } = await hold(state, mockAxios({ sandboxStatus: state }))
    try {
      // The held state is confirmed by one plain read, which shows it too.
      const error: unknown = await hub.wait(SANDBOX_ID, targetPredicate(new Set(['started']), new Set(['destroying', 'destroyed', 'error'])), { timeout: 5_000 }).catch((caught: unknown) => caught)
      expect(error).toBeInstanceOf(SandboxTerminalStateError)
      expect(error).toMatchObject({ state: 'error', rawState: state })
    } finally {
      await hub.detach()
      await keeper
    }
  })

  test('a held terminal state whose confirming read fails throws the held state', async () => {
    const { createSandbox } = await import('./helpers/sandbox')
    const api = mockAxios({ getStatus: 503 })
    const { hub, keeper } = await hold('lost', api)
    try {
      const sandbox = createSandbox({ id: SANDBOX_ID, class: 'linux', status: 'running', region_id: 'regiona' }, api, undefined, 'key', undefined, {}, undefined, undefined, hub)
      const error: unknown = await sandbox.wait({ until: 'started', timeoutSeconds: 5 }).catch((caught: unknown) => caught)
      expect((api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual([`/sandboxes/${SANDBOX_ID}`])
      expect(error).toBeInstanceOf(SandboxTerminalStateError)
      expect(error).toMatchObject({ state: 'error', rawState: 'lost' })
      expect((error as { reason?: string }).reason).toBeUndefined()
    } finally {
      await hub.detach()
      await keeper
    }
  })

  test('a stale error snapshot ends a delete once the sandbox is gone', async () => {
    // delete() sends the DELETE, subscribes, and the snapshot still says
    // `failed` (taken before the DELETE moved the sandbox on). One read
    // confirms it and shows `deleting`, so the wait goes on, on the socket,
    // to the sandbox's end. The Python twin is in tests/test_terminal_report.py.
    const { createHttpClient } = await import('../src/v2/http')
    const { createSandbox } = await import('./helpers/sandbox')
    const { startFakeApi } = await import('./networkPolicyTestServer')
    const api = await startFakeApi([
      { status: 200, body: {} },
      { status: 200, body: { id: SANDBOX_ID, name: SANDBOX_ID, class: 'linux', status: 'deleting', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 2048, port_map: [], region_id: 'regiona' } },
    ])
    const fc = makeFakeConnector()
    const ws = fc.prepare()
    const hub = makeHub(fc)
    try {
      const sandbox = createSandbox({ id: SANDBOX_ID, class: 'linux', status: 'running', region_id: 'regiona' }, createHttpClient(api.url, 'key'), undefined, 'key', undefined, {}, undefined, undefined, hub)
      const deleting = sandbox.delete({ timeoutSeconds: 5 })
      await waitUntil(() => subscribes(ws) === 1)
      ws.inject({ type: 'snapshot', id: SANDBOX_ID, status: 'failed', version: 1, error: 'boom' })
      await waitUntil(() => api.requests.length === 2)
      await drain()
      ws.inject({ type: 'event', id: SANDBOX_ID, status: 'deleting', version: 2 })
      await drain()
      ws.inject({ type: 'error', id: SANDBOX_ID, code: 'NOT_FOUND', was_known: true })
      await deleting
      expect(api.requests.map((r) => `${r.method} ${r.path.split('?')[0]}`)).toEqual([`DELETE /sandboxes/${SANDBOX_ID}`, `GET /sandboxes/${SANDBOX_ID}`])
      expect([sandbox.state, sandbox.rawState]).toEqual(['destroyed', 'deleted'])
    } finally {
      await hub.detach()
      await api.close()
    }
  }, 15_000)
})
