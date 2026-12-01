/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Sandbox waits read sandboxes one by one only when nothing else can tell.
//
// The client rules of contract/sandbox-events-protocol.json: while the events
// socket works, a wait costs no HTTP read of its sandbox (`liveness`,
// `final_check`, `confirm`); when it does not, the waits of a socket are read
// together with `GET /sandboxes/batch-wait` (`fallback`, `mint_refused`).
// Every test counts the requests it sees. The Python twin is
// tests/test_events_socket_only.py; Go's is events_socket_only_test.go.

import { readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { AxiosInstance } from 'axios'
import { CLIENT_RULES, WaitHub, finalCheckSchedule, targetPredicate } from '../src/v2/events'
import type { EventsHubConfig, WaitOutcome } from '../src/v2/events'
import { waitForSandboxState } from '../src/v2/sandboxWait'
import type { SandboxWaitContext } from '../src/v2/sandboxWait'
import { BadRequestError, NotFoundError, RateLimitError, RequestTimeoutError, SandboxTerminalStateError, ServiceUnavailableError } from '../src/v2/errors/DaytonaError'
import type { SandboxDto, SandboxState } from '../src/v2/types'

const API_URL = 'https://api.test'

// The jest setup switches the hub off for the polling suites; this one runs
// with it on (a test that wants it off says so in its hub config).
const savedEventsEnv = process.env['DAYTONA_SANDBOX_EVENTS']
beforeAll(() => {
  delete process.env['DAYTONA_SANDBOX_EVENTS']
})
afterAll(() => {
  if (savedEventsEnv === undefined) delete process.env['DAYTONA_SANDBOX_EVENTS']
  else process.env['DAYTONA_SANDBOX_EVENTS'] = savedEventsEnv
})

function started() {
  return targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroying', 'destroyed', 'error']))
}

class FakeWebSocket {
  readyState = 1
  onopen: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: Event) => void) | null = null
  onclose: ((ev: CloseEvent) => void) | null = null
  readonly sent: string[] = []
  closed = false

  send(data: string): void {
    if (!this.closed) this.sent.push(data)
  }

  close(code = 1000): void {
    if (this.closed) return
    this.closed = true
    this.readyState = 3
    this.onclose?.({ code, reason: '', wasClean: code === 1000 } as CloseEvent)
  }

  inject(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent)
  }

  frames(): Record<string, unknown>[] {
    return this.sent.map((data) => JSON.parse(data) as Record<string, unknown>)
  }

  subscribed(): string[][] {
    return this.frames()
      .filter((frame) => frame['type'] === 'subscribe')
      .map((frame) => (frame['ids'] as { id: string }[]).map((entry) => entry.id))
  }
}

function detail(id: string, status: string): SandboxDto {
  return {
    id, name: id, status, class: 'linux', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 2048, port_map: [], region_id: 'regiona',
  } as unknown as SandboxDto
}

interface Api {
  readonly instance: AxiosInstance
  readonly singleReads: string[]
  readonly batches: Record<string, unknown>[]
  mints: number
  /** Response headers of each batch-wait answer (by request number). */
  batchHeaders: (n: number) => Record<string, string>
}

function fakeApi(status: (id: string) => string | undefined, mint: () => unknown = () => ({ ticket: 't', subprotocol: 'daytona.events.v1' })): Api {
  const api: Api = { instance: undefined as unknown as AxiosInstance, singleReads: [], batches: [], mints: 0, batchHeaders: () => ({}) }
  const instance = {
    defaults: { timeout: 30_000 },
    post: jest.fn(async (url: string) => {
      if (/\/events\/[^/]+\/ticket$/.test(url)) {
        api.mints += 1
        return { data: mint(), headers: {} }
      }
      return { data: {}, headers: {} }
    }),
    get: jest.fn(async (url: string, config?: { params?: Record<string, unknown> }) => {
      if (url === '/sandboxes/batch-wait') {
        const params = config?.params ?? {}
        api.batches.push(params)
        const ids = String(params['ids']).split(',')
        const found = ids.flatMap((id) => {
          const value = status(id)
          return value === undefined ? [] : [detail(id, value)]
        })
        return { data: { sandboxes: found }, headers: api.batchHeaders(api.batches.length) }
      }
      const id = url.split('/').pop() ?? ''
      api.singleReads.push(id)
      return { data: detail(id, status(id) ?? 'running'), headers: {} }
    }),
  }
  ;(api as { instance: AxiosInstance }).instance = instance as unknown as AxiosInstance
  return api
}

function hub(
  api: Api,
  sockets: FakeWebSocket[],
  timings: ConstructorParameters<typeof WaitHub>[5] = {},
  config: EventsHubConfig = { enabled: true, reconcileIntervalMs: 0 },
): WaitHub {
  const queue = [...sockets]
  return new WaitHub(API_URL, 'key', config, () => (queue.shift() ?? new FakeWebSocket()) as unknown as WebSocket, api.instance, {
    subscribeFlushMs: 5,
    staleSweepTickMs: 0,
    ...timings,
  })
}

async function until(condition: () => boolean, timeoutMs = 5_000): Promise<void> {
  const end = Date.now() + timeoutMs
  while (!condition()) {
    if (Date.now() > end) throw new Error('condition not met in time')
    await new Promise((r) => setTimeout(r, 5))
  }
}

/** Answer every subscribed id with a snapshot of `status(id)`. */
function answerSubscribes(ws: FakeWebSocket, status: (id: string) => string): () => void {
  let answered = 0
  let version = 0
  const timer = setInterval(() => {
    const frames = ws.subscribed()
    for (const ids of frames.slice(answered)) {
      version += 1
      for (const id of ids) ws.inject({ type: 'snapshot', id, status: status(id), version })
    }
    answered = frames.length
  }, 5)
  return () => { clearInterval(timer) }
}

describe('a healthy socket', () => {
  it('lets a thousand waits reach their final check with no HTTP read', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const stop = answerSubscribes(ws, () => 'booting')
    const ids = Array.from({ length: 1000 }, (_, index) => `sb${index}-regiona`)
    const results = await Promise.allSettled(ids.map((id) => h.wait(id, started(), { timeout: 1_200, reader: api.instance })))
    stop()
    expect(results.every((result) => result.status === 'rejected' && result.reason instanceof RequestTimeoutError)).toBe(true)
    expect(api.singleReads).toEqual([])
    expect(api.batches).toEqual([])
    expect(api.mints).toBe(1)
    const frames = ws.subscribed()
    expect(frames.every((frame) => frame.length <= 1000)).toBe(true)
    const counts = new Map<string, number>()
    for (const frame of frames) for (const id of frame) counts.set(id, (counts.get(id) ?? 0) + 1)
    // The first subscribe and the final check's re-subscribe.
    expect(ids.every((id) => (counts.get(id) ?? 0) >= 2)).toBe(true)
  }, 20_000)

  it('settles a transition the socket missed with the final check snapshot', async () => {
    let status = 'booting'
    const api = fakeApi(() => status)
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const stop = answerSubscribes(ws, () => status)
    const waiting = h.wait('abc-regiona', started(), { timeout: 2_000, reader: api.instance })
    await new Promise((r) => setTimeout(r, 300))
    status = 'running'
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
    stop()
    expect(api.singleReads).toEqual([])
    expect(api.batches).toEqual([])
  })

  it('confirms a terminal event with a snapshot, not a read', async () => {
    const api = fakeApi(() => 'failed')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2, error: 'boom' })
    await until(() => ws.subscribed().length === 2)
    let done = false
    void waiting.then(() => { done = true }, () => { done = true })
    await new Promise((r) => setTimeout(r, 30))
    expect(done).toBe(false)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 2, error: 'boom' })
    const error = await waiting.catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).toMatchObject({ state: 'error', rawState: 'failed', reason: 'boom' })
    expect(api.singleReads).toEqual([])
  })

  it('resolves when a target arrives while a terminal report is being confirmed', async () => {
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
    await until(() => ws.subscribed().length === 2)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 3 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
    expect(api.singleReads).toEqual([])
  })

  it('pings a silent socket and replaces it without reading sandboxes', async () => {
    const api = fakeApi(() => 'booting')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const h = hub(api, [first, second], { clientPingAfterMs: 50, pongDeadlineMs: 100 })
    const ids = Array.from({ length: 50 }, (_, index) => `sb${index}-regiona`)
    const waits = ids.map((id) => h.wait(id, started(), { timeout: 30_000, reader: api.instance }))
    await until(() => second.subscribed().flat().length === 50)
    expect(first.frames()).toContainEqual({ type: 'ping' })
    expect(first.closed).toBe(true)
    for (const id of ids) second.inject({ type: 'snapshot', id, status: 'running', version: 1 })
    await Promise.all(waits)
    expect(api.singleReads).toEqual([])
    expect(api.batches).toEqual([])
    expect(api.mints).toBe(2)
  })
})

describe('the batched reads', () => {
  it.each([1, 450])('read %i waits after a refused mint in batches of two hundred', async (count) => {
    const api = fakeApi(() => (Math.floor(api.batches.length / Math.ceil(count / 200)) >= 2 ? 'running' : 'booting'))
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      throw new NotFoundError('no', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    })
    const h = hub(api, [], { batchMinIntervalMs: 20, batchMaxIntervalMs: 40 })
    const ids = Array.from({ length: count }, (_, index) => `sb${index}-regiona`)
    const outcomes = await Promise.all(ids.map((id) => h.wait(id, started(), { timeout: 30_000, reader: api.instance })))
    expect(outcomes.every((outcome) => outcome.state === 'started' && outcome.detail !== undefined)).toBe(true)
    expect(api.singleReads).toEqual([])
    expect(api.batches.every((batch) => String(batch['ids']).split(',').length <= 200)).toBe(true)
    // One target: each request is held for it.
    expect(api.batches.every((batch) => batch['wait'] === 'running')).toBe(true)
    expect(api.batches.length).toBeLessThanOrEqual(3 * Math.ceil(count / 200))
  })

  it('are what disabled events use', async () => {
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const ids = Array.from({ length: 250 }, (_, index) => `sb${index}-regiona`)
    await Promise.all(ids.map((id) => h.wait(id, started(), { timeout: 30_000, reader: api.instance })))
    expect(api.singleReads).toEqual([])
    expect(api.mints).toBe(0)
    expect(api.batches).toHaveLength(2)
  })

  it('treat an omitted id as not found, and a delete as destroyed', async () => {
    const api = fakeApi(() => undefined)
    const h = hub(api, [], {}, { enabled: false })
    await expect(h.wait('missing-regiona', started(), { timeout: 10_000, reader: api.instance })).rejects.toBeInstanceOf(NotFoundError)
    let observed: WaitOutcome | undefined
    const context: SandboxWaitContext = {
      id: 'gone-regiona',
      hub: h,
      api: api.instance,
      read: async () => { throw new Error('no single read') },
      current: () => observed ?? { state: 'destroying', rawState: 'deleting' },
      observe: (outcome) => { observed = outcome },
      adopt: () => {},
    }
    await waitForSandboxState(context, ['destroyed'], { timeoutSeconds: 10, missingIsDestroyed: true })
    expect(observed).toMatchObject({ state: 'destroyed', rawState: 'deleted' })
    expect(api.singleReads).toEqual([])
  })

  it('share one pause for a 429 with a retry hint', async () => {
    let calls = 0
    const api = fakeApi(() => 'running')
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: unknown) => {
      calls += 1
      if (calls === 1) throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 300 })
      return original(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    const started = Date.now()
    await h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set()), { timeout: 10_000, reader: api.instance })
    expect(Date.now() - started).toBeGreaterThanOrEqual(290)
    expect(calls).toBe(2)
  })
})

describe('a held batch', () => {
  it('does not hold back a wait that starts while it is on the wire', async () => {
    const api = fakeApi(() => 'running')
    let release!: () => void
    const released = new Promise<void>((resolve) => { release = resolve })
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    const seen: string[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params: Record<string, unknown> }) => {
      seen.push(String(config.params['ids']))
      if (config.params['ids'] === 'held-regiona') await released
      return original(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    const held = h.wait('held-regiona', started(), { timeout: 30_000, reader: api.instance })
    await until(() => seen.length === 1)
    await expect(h.wait('late-regiona', started(), { timeout: 30_000, reader: api.instance })).resolves.toMatchObject({ state: 'started' })
    expect(seen).toEqual(['held-regiona', 'late-regiona'])
    release()
    await expect(held).resolves.toMatchObject({ state: 'started' })
  })
})

describe('the final check', () => {
  it('reads once and does not retry a transient failure', async () => {
    const api = fakeApi(() => 'booting')
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown> }) => {
      api.batches.push(config.params)
      throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' })
    })
    const ws = new FakeWebSocket()
    // Room for a retry before the deadline, were the read retried.
    const h = hub(api, [ws], { pongDeadlineMs: 50, batchMinIntervalMs: 50 })
    const error = await h.wait('abc-regiona', started(), { timeout: 2_000, reader: api.instance }).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(RequestTimeoutError)
    expect((error as { cause?: unknown }).cause).toBeInstanceOf(ServiceUnavailableError)
    expect(api.batches).toHaveLength(1)
  })
})

describe('a batched read the handle cannot take', () => {
  it('fails that wait once, with no storm of reads', async () => {
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const refused = new Error('labels must be strings')
    const waiting = h.wait('abc-regiona', started(), {
      timeout: 5_000,
      reader: api.instance,
      onObserved: () => { throw refused },
    })
    await expect(waiting).rejects.toBe(refused)
    await new Promise((r) => setTimeout(r, 50))
    expect(api.batches).toHaveLength(1)
  })
})

describe('a held batch nobody waits for', () => {
  it('is aborted when its last wait leaves, and when the hub closes', async () => {
    const api = fakeApi(() => 'booting')
    const signals: AbortSignal[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { signal: AbortSignal }) => {
      signals.push(config.signal)
      return await new Promise((_resolve, reject) => {
        config.signal.addEventListener('abort', () => { reject(new Error('aborted')) })
      })
    })
    const h = hub(api, [], {}, { enabled: false })
    const left = h.wait('left-regiona', started(), { timeout: 300, reader: api.instance })
    await until(() => signals.length === 1)
    await expect(left).rejects.toBeInstanceOf(RequestTimeoutError)
    await until(() => signals[0]!.aborted)
    const closing = h.wait('closing-regiona', started(), { timeout: 30_000, reader: api.instance })
    await until(() => signals.length === 2)
    h.attach()
    await h.detach()
    await expect(closing).rejects.toBeDefined()
    expect(signals[1]!.aborted).toBe(true)
  })
})

describe('a refused mint', () => {
  it('is no failed connect: waits are read in batches and the mint waits for its hint', async () => {
    let status = 'booting'
    const mintTimes: number[] = []
    const api = fakeApi(() => status)
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      mintTimes.push(Date.now())
      if (mintTimes.length <= 3) throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 200 })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { batchMinIntervalMs: 20, batchMaxIntervalMs: 40 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 30_000, reader: api.instance })
    await until(() => api.batches.length >= 1)
    await until(() => ws.subscribed().length >= 1, 10_000)
    // The socket opened: its waits are no longer read.
    const batches = api.batches.length
    await new Promise((r) => setTimeout(r, 200))
    expect(api.batches.length).toBeLessThanOrEqual(batches + 1)
    status = 'running'
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 9 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
    expect(api.singleReads).toEqual([])
    for (let index = 1; index < mintTimes.length; index++) expect(mintTimes[index]! - mintTimes[index - 1]!).toBeGreaterThanOrEqual(195)
  })
})

describe('the client constants', () => {
  it('follow the contract', () => {
    const contract = JSON.parse(readFileSync(join(resolve(__dirname, '../..'), 'contract/sandbox-events-protocol.json'), 'utf8')) as {
      client_rules: Record<string, Record<string, number>>
      limits: Record<string, number>
    }
    const rules = contract.client_rules
    expect(rules['early_probe']).toBeUndefined()
    expect(CLIENT_RULES.clientPingAfterMs).toBe(rules['liveness']!['client_ping_after_ms'])
    expect(CLIENT_RULES.clientPongDeadlineMs).toBe(rules['liveness']!['client_pong_deadline_ms'])
    const fallback = rules['fallback']!
    expect(CLIENT_RULES.afterFailedConnects).toBe(fallback['after_failed_connects'])
    expect(CLIENT_RULES.socketRetryMs).toBe(fallback['socket_retry_s']! * 1000)
    expect(CLIENT_RULES.batchMaxIds).toBe(fallback['batch_max_ids'])
    expect(CLIENT_RULES.batchHoldMs).toBe(fallback['held_timeout_ms'])
    expect(CLIENT_RULES.batchMinIntervalMs).toBe(fallback['min_interval_ms'])
    expect(CLIENT_RULES.batchMaxIntervalMs).toBe(fallback['max_interval_ms'])
    expect(CLIENT_RULES.maxIdsPerFrame).toBe(contract.limits['max_ids_per_frame'])
    expect(CLIENT_RULES.subscribeIdsPerSecond).toBe(contract.limits['subscribe_ids_per_second_per_socket'])
    expect(CLIENT_RULES.subscribeBurst).toBe(contract.limits['subscribe_burst_per_socket'])
    expect(CLIENT_RULES.backoffBaseMs).toBe(rules['reconnect_backoff']!['base_ms'])
    expect(CLIENT_RULES.backoffCapMs).toBe(rules['reconnect_backoff']!['cap_ms'])
  })
})

describe('round 2 contract rules', () => {
  it.each([[60_000, 45_000, 52_500], [10_000, 7_500, 8_750]])('runs the final check read inside a %i ms budget', (budget, resubscribe, read) => {
    const [after, silence] = finalCheckSchedule(budget, CLIENT_RULES.finalCheckReserveMs, CLIENT_RULES.clientPongDeadlineMs)
    expect(after).toBe(resubscribe)
    expect(after + silence).toBe(read)
    expect(read).toBeLessThan(budget)
  })

  it('keeps an id a partial batch omits waiting, and reads it again', async () => {
    let status: string | undefined
    const api = fakeApi(() => status)
    api.batchHeaders = (n): Record<string, string> => (n === 1 ? { 'x-daytona-cells-failed': 'cell-b' } : {})
    const h = hub(api, [], { batchMinIntervalMs: 10, batchMaxIntervalMs: 20 }, { enabled: false })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => api.batches.length === 1)
    status = 'running'
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
    expect(api.batches).toHaveLength(2)
    // A delete wait does not report destroyed for an unknown id either.
    status = undefined
    api.batchHeaders = () => ({ 'x-daytona-cells-failed': 'cell-b' })
    let observed: WaitOutcome | undefined
    const context: SandboxWaitContext = {
      id: 'kept-regiona', hub: h, api: api.instance,
      read: async () => { throw new Error('no single read') },
      current: () => observed ?? { state: 'destroying', rawState: 'deleting' },
      observe: (outcome) => { observed = outcome },
      adopt: () => {},
    }
    await expect(waitForSandboxState(context, ['destroyed'], { timeoutSeconds: 0.3, missingIsDestroyed: true })).rejects.toBeInstanceOf(RequestTimeoutError)
    expect(observed?.state).not.toBe('destroyed')
  })

  it('reads the ids of two endpoints in separate requests', async () => {
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    await Promise.all(['a1-regiona', 'a2-regiona', 'b1-regionb'].map((id) => h.wait(id, started(), { timeout: 10_000, reader: api.instance })))
    const groups = api.batches.map((batch) => String(batch['ids']).split(',').sort()).sort()
    expect(groups).toEqual([['a1-regiona', 'a2-regiona'], ['b1-regionb']])
  })

  it('splits a batch whose ids pass the byte limit', async () => {
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const ids = Array.from({ length: 100 }, (_, index) => `${'x'.repeat(140)}${String(index).padStart(3, '0')}-regiona`)
    await Promise.all(ids.map((id) => h.wait(id, started(), { timeout: 10_000, reader: api.instance })))
    expect(api.batches).toHaveLength(2)
    expect(api.batches.flatMap((batch) => String(batch['ids']).split(',')).sort()).toEqual([...ids].sort())
    for (const batch of api.batches) {
      const query = new URLSearchParams(Object.entries(batch).map(([key, value]) => [key, String(value)])).toString()
      expect(Buffer.byteLength(query)).toBeLessThan(CLIENT_RULES.batchMaxQueryBytes)
    }
  })

  it.each([400, 404])('never reads a failed batch request (%i) as a not-found', async (status) => {
    const api = fakeApi(() => undefined)
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown> }) => {
      api.batches.push(config.params)
      throw status === 404
        ? new NotFoundError('no route', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
        : new BadRequestError('bad', { statusCode: 400, code: 'BAD_REQUEST', source: 'DAYTONA_API' })
    })
    const h = hub(api, [], {}, { enabled: false })
    let observed: WaitOutcome | undefined
    const context: SandboxWaitContext = {
      id: 'abc-regiona', hub: h, api: api.instance,
      read: async () => { throw new Error('no single read') },
      current: () => observed ?? { state: 'destroying', rawState: 'deleting' },
      observe: (outcome) => { observed = outcome },
      adopt: () => {},
    }
    const error = await waitForSandboxState(context, ['destroyed'], { timeoutSeconds: 10, missingIsDestroyed: true }).catch((caught: unknown) => caught)
    expect(error).toMatchObject({ statusCode: status })
    expect(observed?.state).not.toBe('destroyed')
    expect(api.batches).toHaveLength(1)
  })
})

describe('a wait that leaves with a re-subscribe pending', () => {
  it('still unsubscribes the id the server holds', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const controller = new AbortController()
    const waiting = h.wait('abc-regiona', started(), { timeout: 30_000, reader: api.instance, signal: controller.signal })
    await until(() => ws.subscribed().length === 1)
    // A confirmation, the final check or the stale sweep queues a re-subscribe...
    ;(h as unknown as { enqueueSubscribeIds(sock: unknown, ids: string[]): void }).enqueueSubscribeIds(
      [...(h as unknown as { sockets: Map<string, unknown> }).sockets.values()][0],
      ['abc-regiona'],
    )
    // ...and the last wait leaves before it is flushed.
    controller.abort()
    await waiting.catch(() => undefined)
    await until(() => ws.frames().some((frame) => frame['type'] === 'unsubscribe' && (frame['ids'] as string[]).includes('abc-regiona')))
    expect(ws.subscribed()).toEqual([['abc-regiona']])
  })
})
