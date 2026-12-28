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
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { join, resolve } from 'node:path'
import type { AxiosInstance } from 'axios'
import { CLIENT_RULES, CONFIRM_RULES, WaitHub, refuseUnreadableId, regionOf, defaultWsFactory, fallbackRetryPauseMs, mintRefusedPauseMs, finalCheckSchedule, frameChunks, otherKind, sandboxIdentity, targetPredicate } from '../src/v2/events'
import type { EventsHubConfig, WaitOutcome } from '../src/v2/events'
import { waitForSandboxState } from '../src/v2/sandboxWait'
import { createSandbox as makeSandbox } from './helpers/sandbox'
import type { SandboxWaitContext } from '../src/v2/sandboxWait'
import { AuthenticationError, BadRequestError, ClientClosedError, ClientTimeoutError, ForbiddenError, NotFoundError, NotSupportedError, QueueTimeoutError, RateLimitError, RequestTimeoutError, SandboxTerminalStateError, ServiceUnavailableError, createDaytonaError } from '../src/v2/errors/DaytonaError'
import type { SandboxDto, SandboxState } from '../src/v2/types'

const API_URL = 'https://api.test'

// The UUID spellings of one sandbox the API decodes, and spellings it does not
// (each the same in all three SDKs).
const SPELLING_UUID = '0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70'
const DECODED_SPELLINGS = [
  SPELLING_UUID, SPELLING_UUID.toUpperCase(), SPELLING_UUID.replace(/-/g, ''), SPELLING_UUID.replace(/-/g, '').toUpperCase(),
  `{${SPELLING_UUID}}`, `{${SPELLING_UUID.toUpperCase()}}`, `urn:uuid:${SPELLING_UUID}`, `urn:uuid:${SPELLING_UUID.toUpperCase()}`,
]
const UNDECODED_SPELLINGS = [
  `URN:UUID:${SPELLING_UUID}`, `Urn:uuid:${SPELLING_UUID}`, `{${SPELLING_UUID.replace(/-/g, '')}}`, `urn:uuid:${SPELLING_UUID.replace(/-/g, '')}`,
  `urn:uuid:{${SPELLING_UUID}}`, `uuid:${SPELLING_UUID}`, `{${SPELLING_UUID}`, `${SPELLING_UUID}}`,
  '0b8e4a8e5-d0c-4c8a-9f3e-2d1c0b9a8e70', '0b8e-4a8e-5d0c-4c8a-9f3e2d1c0b9a8e70',
]

// Every test's own bound is above its inner waits (`until` waits up to 5 s by
// default, a few up to 10 s), so a slow runner fails on an assertion, never on
// a bare test timeout. Tests that need longer set their own, larger bound.
jest.setTimeout(20_000)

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
      // A restart is accepted with the status of a stop and a start.
      return { data: /\/restart$/.test(url) ? { status: 'stopping' } : {}, headers: {} }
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

afterEach(() => {
  jest.useRealTimers()
})

async function until(condition: () => boolean, timeoutMs = 5_000): Promise<void> {
  const end = Date.now() + timeoutMs
  while (!condition()) {
    if (Date.now() > end) throw new Error('condition not met in time')
    await new Promise((r) => setTimeout(r, 5))
  }
}

/** Fake timers for a test that measures time: its gaps are then exact,
 *  whatever the load on the machine running it. */
function useVirtualTime(): void {
  jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
}

/** On fake timers: advance in 1 ms steps until the condition holds. */
async function advanceUntil(condition: () => boolean, timeoutMs = 5_000): Promise<void> {
  for (let elapsed = 0; elapsed < timeoutMs && !condition(); elapsed++) await jest.advanceTimersByTimeAsync(1)
  if (!condition()) throw new Error('condition not met in time')
}

/** A socket that answers every subscribed id at once with a booting snapshot. */
function answeringSocket(): FakeWebSocket {
  const ws = new FakeWebSocket()
  let version = 0
  const plainSend = ws.send.bind(ws)
  ws.send = (data: string): void => {
    plainSend(data)
    const frame = JSON.parse(data) as { type?: string; ids?: Array<{ id: string }> }
    if (frame.type !== 'subscribe') return
    version += 1
    const answered = version
    setTimeout(() => {
      for (const { id } of frame.ids ?? []) ws.inject({ type: 'snapshot', id, status: 'booting', version: answered })
    }, 0)
  }
  return ws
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

/** Answer every subscribe frame with snapshots right after it is sent (once the hub has recorded its send time), with no timer in between (with `fixedVersion`, the unchanged state the server keeps reporting). */
function answerOnSend(ws: FakeWebSocket, status: (id: string) => string, fixedVersion?: number): void {
  const plainSend = ws.send.bind(ws)
  let version = 0
  ws.send = (data: string): void => {
    plainSend(data)
    const frame = JSON.parse(data) as { type?: string; ids?: Array<{ id: string }> }
    if (frame.type !== 'subscribe') return
    version = fixedVersion ?? version + 1
    const answered = version
    // The hub's first subscribe can go out before it listens for frames:
    // those answers wait until it does.
    const deliver = (): void => {
      if (ws.onmessage === null) {
        setTimeout(deliver, 1)
        return
      }
      for (const { id } of frame.ids ?? []) ws.inject({ type: 'snapshot', id, status: status(id), version: answered })
    }
    queueMicrotask(deliver)
  }
}

describe('a healthy socket', () => {
  it('lets a thousand waits reach their final check with no HTTP read', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    // The socket answers each subscribe as it is sent: no timer stands
    // between a re-subscribe and its answer, whatever the machine's load.
    answerOnSend(ws, () => 'booting')
    const ids = Array.from({ length: 1000 }, (_, index) => `sb${index}-regiona`)
    // A 4 s budget: its final check's window is 500 ms.
    const results = await Promise.allSettled(ids.map((id) => h.wait(id, started(), { timeout: 4_000, reader: api.instance })))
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

  it('does not reset the liveness clock when a wait registers on a held state', async () => {
    useVirtualTime()
    // The socket's last frame is the snapshot; a second wait registers on the
    // held state mid-silence. The ping still goes out one silence window after
    // that frame, not after the second wait registered.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { clientPingAfterMs: 300, pongDeadlineMs: 10_000 })
    try {
      const first = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      first.catch(() => undefined)
      await advanceUntil(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      const framedAt = Date.now()
      await jest.advanceTimersByTimeAsync(200)
      const second = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      second.catch(() => undefined)
      await advanceUntil(() => ws.frames().some((frame) => (frame as { type?: string }).type === 'ping'), 2_000)
      expect(Date.now() - framedAt).toBe(300)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
      await expect(first).resolves.toMatchObject({ state: 'started' })
      await expect(second).resolves.toMatchObject({ state: 'started' })
    } finally {
      await h.detach()
    }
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

  it.each([[1_000, 1, 1], [1_000, 250, 2]] as const)('grow with sandboxes, not waits (%d waits on %d sandboxes)', async (waits, sandboxes, requests) => {
    // Many waits on few sandboxes: a batch counts (and charges id bytes for)
    // each sandbox once, however many waits it has.
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    try {
      const ids = Array.from({ length: waits }, (_, index) => `sb${index % sandboxes}-regiona`)
      await Promise.all(ids.map((id) => h.wait(id, started(), { timeout: 30_000, reader: api.instance })))
      expect(api.batches).toHaveLength(requests)
      const asked = api.batches.flatMap((batch) => String(batch['ids']).split(','))
      expect(asked.sort()).toEqual(Array.from({ length: sandboxes }, (_, index) => `sb${index}-regiona`).sort())
    } finally {
      await h.detach()
    }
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
    // Two waits in separate batches (an unheld query and a held one). The
    // first batch's request is refused with 429 and a 300 ms hint: from then
    // on neither batch sends anything until the hint has passed, though the
    // second one's own interval (20 ms) is shorter. On fake timers, every
    // jitter drawn at 0: the times are exact whatever the runner's load.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'running')
    const requests: Array<{ at: number; ids: string }> = []
    let refusedAt: number | undefined
    let unheldCalls = 0
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown> }) => {
      const ids = String(config.params['ids'])
      requests.push({ at: Date.now(), ids })
      if (ids === 'a-regiona' && ++unheldCalls === 1) {
        refusedAt = Date.now()
        throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 300 })
      }
      // The held batch answers `booting` until the pause has passed.
      const status = ids === 'b-regiona' && (refusedAt === undefined || Date.now() < refusedAt + 300) ? 'booting' : 'running'
      return { data: { sandboxes: [detail(ids, status)] }, headers: {} }
    })
    const h = hub(api, [], { batchMinIntervalMs: 20, batchMaxIntervalMs: 20 }, { enabled: false })
    const unheld = h.wait('a-regiona', targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set()), { timeout: 10_000, reader: api.instance })
    const held = h.wait('b-regiona', started(), { timeout: 10_000, reader: api.instance })
    const both = Promise.all([unheld, held])
    let done = false
    void both.then(() => { done = true })
    await advanceUntil(() => done, 1_000)
    expect(refusedAt).toBeDefined()
    // Nothing between the refusal and the end of its hint; then both read.
    const refused = refusedAt!
    expect(requests.filter((request) => request.at > refused && request.at < refused + 300)).toEqual([])
    const after = requests.filter((request) => request.at >= refused + 300)
    expect(after.map((request) => request.ids).sort()).toEqual(['a-regiona', 'b-regiona'])
    expect(after.every((request) => request.at === refused + 300)).toBe(true)
    await h.detach()
    jest.restoreAllMocks()
  })
})

describe('a held batch', () => {
  it('takes a wait that starts while it is on the wire into a re-issued request', async () => {
    const api = fakeApi(() => 'running')
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    const seen: string[] = []
    const issued: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params: Record<string, unknown>; signal: AbortSignal }) => {
      seen.push(String(config.params['ids']))
      issued.push(Date.now())
      if (config.params['ids'] === 'held-regiona') {
        await new Promise((_resolve, reject) => { config.signal.addEventListener('abort', () => { reject(new Error('aborted')) }) })
      }
      return original(url, config)
    })
    const h = hub(api, [], { batchMinIntervalMs: 200 }, { enabled: false })
    const held = h.wait('held-regiona', started(), { timeout: 30_000, reader: api.instance })
    await until(() => seen.length === 1)
    await expect(h.wait('late-regiona', started(), { timeout: 30_000, reader: api.instance })).resolves.toMatchObject({ state: 'started' })
    await expect(held).resolves.toMatchObject({ state: 'started' })
    expect(seen.map((ids) => ids.split(',').sort())).toEqual([['held-regiona'], ['held-regiona', 'late-regiona']])
    expect(issued[1]! - issued[0]!).toBeGreaterThanOrEqual(195)
  })
})

describe('a refused mint', () => {
  it('is no failed connect: waits are read in batches and the mint waits for its hint', async () => {
    // On fake timers, every jitter drawn at 0: each refused mint waits its
    // 200 ms hint exactly.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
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
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 30_000, reader: api.instance })
      const outcome = waiting.then((o) => o.state, (error: unknown) => error)
      await advanceUntil(() => api.batches.length >= 1)
      await advanceUntil(() => ws.subscribed().length >= 1)
      // Three refused mints, each retried when its hint has passed; the
      // fourth opens the socket.
      expect(mintTimes).toEqual([0, 200, 400, 600])
      // The socket opened and sent its first frame: its waits are no longer read.
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(50)
      const batches = api.batches.length
      await jest.advanceTimersByTimeAsync(200)
      expect(api.batches.length).toBeLessThanOrEqual(batches + 1)
      status = 'running'
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 9 })
      await jest.advanceTimersByTimeAsync(0)
      expect(await outcome).toBe('started')
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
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
    // The confirm back-off and the two jitters.
    const confirm = (contract.client_rules as unknown as Record<string, string>)['confirm']!
    const steps = CONFIRM_RULES.rereadMs.map((ms) => `${ms / 1000} s`).join(', ')
    const pct = Math.round(CONFIRM_RULES.jitter * 100)
    expect(confirm).toContain(`a back-off of ${steps}, then every ${CONFIRM_RULES.rereadMaxMs / 1000} s, each step lengthened by a random 0-${Math.round(CONFIRM_RULES.rereadSpreadMax * 100)}%, never shortened`)
    expect(confirm).toContain('The lengthening is drawn once per confirming request and shared by every id that request read')
    expect((fallback as unknown as Record<string, string>)['jitter']).toBe(`+0-${Math.round(CONFIRM_RULES.batchJitterMax * 100)}%`)
    expect((rules['final_check'] as unknown as Record<string, string>)['jitter']).toBe(`+-${pct}%`)
    // The confirming reads' collection window, and the two retry jitters.
    expect(confirm).toContain(`fall due within a ${CONFIRM_RULES.windowMs} ms collection window`)
    const fallbackRule = (fallback as unknown as Record<string, string>)['rule']!
    // The mint's only permanent 501 is the code the hub keys on.
    expect(fallbackRule).toContain('or 501 with code WORKLOAD_PLANE_ELSEWHERE (this base URL serves no sandboxes), all permanent for that socket')
    // The fallback is per socket; a permanent one is never tried again, and a
    // frame version_rule drops is no report.
    expect(fallbackRule).toContain("the socket's waiters, and only that socket's")
    expect(fallbackRule).toContain('a socket whose mint answered a permanent 404 or 501 is not tried again')
    expect(confirm).toContain('A frame version_rule drops is no report: it triggers no read and leaves the back-off')
    expect(fallbackRule).toContain('a 501 with another code included, counts as a failed connect')
    expect(confirm).toContain('at most fallback.batch_max_ids ids')
    // A burst's cost is a lower bound: the confirming batches are cut at the
    // query-string limit too.
    expect(confirm).toContain(
      "costs at least ceil(N / batch_max_ids) requests per round per endpoint, not N, and more when the ids' " +
        `encoded length reaches the ${CLIENT_RULES.batchMaxQueryBytes.toLocaleString('en-US')}-byte query-string limit first`,
    )
    const spread = Math.round(CONFIRM_RULES.batchJitterMax * 100)
    const mintRefused = (contract.client_rules as unknown as Record<string, string>)['mint_refused']!
    expect(mintRefused).toContain(`the Retry-After lengthened by a random 0-${spread}%`)
    expect(mintRefused).toContain('the backoff resets only when a socket opens')
    expect((fallback as unknown as Record<string, string>)['socket_retry_jitter']).toBe(`+0-${spread}%`)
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
    api.batchHeaders = (n): Record<string, string> => (n === 1 ? { 'x-daytona-cells-failed': 'endpoint-b' } : {})
    const h = hub(api, [], { batchMinIntervalMs: 10, batchMaxIntervalMs: 20 }, { enabled: false })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => api.batches.length === 1)
    status = 'running'
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
    expect(api.batches).toHaveLength(2)
    // A delete wait does not report destroyed for an unknown id either.
    status = undefined
    api.batchHeaders = () => ({ 'x-daytona-cells-failed': 'endpoint-b' })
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
    if (status === 404) {
      // The API (or a proxy) serves no batched reads: that is no missing
      // sandbox, so it is not a NotFoundError.
      expect(error).not.toBeInstanceOf(NotFoundError)
      expect(error).toBeInstanceOf(NotSupportedError)
      expect(error).toMatchObject({ statusCode: 501, code: 'NOT_IMPLEMENTED', source: 'SDK', cause: { statusCode: 404 } })
      // A plain wait gets the same error, not a not-found.
      await expect(h.wait('def-regiona', started(), { timeout: 10_000, reader: api.instance })).rejects.toBeInstanceOf(NotSupportedError)
    } else {
      expect(error).toMatchObject({ statusCode: status })
    }
    expect(observed?.state).not.toBe('destroyed')
    expect(api.batches.length).toBeGreaterThanOrEqual(1)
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

describe('review round', () => {
  function base58(bytes: Uint8Array): string {
    const alphabet = '123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz'
    let value = 0n
    for (const byte of bytes) value = value * 256n + BigInt(byte)
    let digits = ''
    while (value > 0n) {
      digits = alphabet[Number(value % 58n)]! + digits
      value /= 58n
    }
    let zeros = 0
    while (zeros < bytes.length && bytes[zeros] === 0) zeros++
    return '1'.repeat(zeros) + digits
  }
  const UUID = '3f2b8c4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f'
  const RAW = Uint8Array.from(Buffer.from(UUID.replace(/-/g, ''), 'hex'))

  it.each(['failed', 'running', 'booting'])('confirms a live terminal event with one read (the read shows %s)', async (readStatus) => {
    const api = fakeApi(() => readStatus)
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    let observed: WaitOutcome | undefined
    const context: SandboxWaitContext = {
      id: 'abc-regiona', hub: h, api: api.instance,
      read: async () => {
        api.singleReads.push('abc-regiona')
        const state = readStatus === 'failed' ? 'error' : readStatus === 'running' ? 'started' : 'starting'
        observed = { state: state as SandboxState, rawState: readStatus }
        return observed
      },
      current: () => observed ?? { state: 'starting', rawState: 'booting' },
      observe: (outcome) => { observed = outcome },
      adopt: () => {},
    }
    const waiting = waitForSandboxState(context, ['started'], { timeoutSeconds: 10 })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2, error: 'boom' })
    if (readStatus === 'failed') {
      await expect(waiting).rejects.toMatchObject({ state: 'error', rawState: 'failed' })
    } else if (readStatus === 'running') {
      await expect(waiting).resolves.toBeUndefined()
    } else {
      await until(() => api.singleReads.length === 1)
      await new Promise((r) => setTimeout(r, 50))
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 3 })
      await expect(waiting).resolves.toBeUndefined()
    }
    expect(api.singleReads).toEqual(['abc-regiona'])
    expect(api.batches).toEqual([])
  })

  it('lets waits that register one after another share held requests', async () => {
    const api = fakeApi(() => 'booting')
    let inflight = 0
    let maxInflight = 0
    let requests = 0
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; signal: AbortSignal }) => {
      requests++
      inflight++
      maxInflight = Math.max(maxInflight, inflight)
      const ids = String(config.params['ids']).split(',')
      expect(ids.length).toBeLessThanOrEqual(200)
      let open = true
      const leave = (): void => {
        if (open) inflight--
        open = false
      }
      try {
        await new Promise((resolve, reject) => {
          const t = setTimeout(resolve, Number(config.params['timeout_ms']))
          // A cancelled request leaves the server at once.
          config.signal.addEventListener('abort', () => { clearTimeout(t); leave(); reject(new Error('aborted')) })
        })
        return { data: { sandboxes: ids.map((id) => detail(id, 'booting')) }, headers: {} }
      } finally {
        leave()
      }
    })
    const h = hub(api, [], { batchMinIntervalMs: 50, batchMaxIntervalMs: 100 }, { enabled: false })
    const waits: Promise<unknown>[] = []
    for (let index = 0; index < 1000; index++) {
      waits.push(h.wait(`sb${index}-regiona`, started(), { timeout: 1_500, reader: api.instance }).catch((error: unknown) => error))
      await new Promise((r) => setImmediate(r))
      if (index % 25 === 0) await new Promise((r) => setTimeout(r, 1))
    }
    const results = await Promise.all(waits)
    expect(results.every((result) => result instanceof RequestTimeoutError)).toBe(true)
    expect(maxInflight).toBeLessThanOrEqual(5)
    expect(requests).toBeLessThanOrEqual(5 * 40)
  }, 20_000)

  it.each([['uuid', UUID], ['base58-tagged', `${base58(RAW)}-regiona`], ['base58-bare', base58(RAW)]])('matches a handle id in another spelling (%s) to the canonical answer', async (_name, handleId) => {
    const canonical = `sbx_${base58(RAW)}-regiona`
    const answers: (string | undefined)[] = ['deleting', undefined]
    const api = fakeApi(() => undefined)
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown> }) => {
      api.batches.push(config.params)
      const status = answers.length > 0 ? answers.shift() : undefined
      return { data: { sandboxes: status === undefined ? [] : [detail(canonical, status)] }, headers: {} }
    })
    const h = hub(api, [], { batchMinIntervalMs: 20 }, { enabled: false })
    let observed: WaitOutcome | undefined
    const context: SandboxWaitContext = {
      id: handleId, hub: h, api: api.instance,
      read: async () => { throw new Error('no single read') },
      current: () => observed ?? { state: 'destroying', rawState: 'deleting' },
      observe: (outcome) => { observed = outcome },
      adopt: () => {},
    }
    await waitForSandboxState(context, ['destroyed'], { timeoutSeconds: 10, missingIsDestroyed: true })
    // Still deleting at the first answer: only the second (empty) one finds it gone.
    expect(api.batches).toHaveLength(2)
    expect(observed?.state).toBe('destroyed')
    // And a wait for started takes the canonical answer as its own.
    answers.push('running')
    let adopted: string | undefined
    const starting: SandboxWaitContext = { ...context, current: () => ({ state: 'starting', rawState: 'booting' }), adopt: (item) => { adopted = item.status } }
    await expect(waitForSandboxState(starting, ['started'], { timeoutSeconds: 3 })).resolves.toBeUndefined()
    expect(adopted).toBe('running')
  })

  it('gives every spelling of a sandbox id one identity', () => {
    const body = base58(RAW)
    const hex = UUID.replace(/-/g, '')
    for (const spelling of [UUID, hex, `sbx_${body}-regiona`, `${body}-us-west-1`, `sbx_${body}`, body]) {
      expect(sandboxIdentity(spelling)).toBe(hex)
    }
    expect(sandboxIdentity('sb1-regiona')).toBe('sb1-regiona')
  })

  it.each([
    ['confirming read', 'wait'],
    ['confirming read', 'delete'],
    ['batched read', 'stop'],
    ['final check', 'wait'],
    ['spent budget', 'pause'],
    ['restart step', 'restart'],
    ['refuted report re-read', 'wait'],
  ] as const)('names the operation in a terminal-state error on every wait path (%s, %s)', async (path, call) => {
    // Whichever path of the wait raises the terminal state (a confirming read
    // of a stream report, a batched read with no stream, the final check's one
    // read, a spent budget with the report unconfirmed, a restart step, a
    // re-read of a refuted report), the error names the call:
    // "<call> did not complete: sandbox <id> is <state>[: <reason>]". On fake
    // timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const id = 'abc-regiona'
    let reads = 0
    const failed = (sandboxId: string): SandboxDto => ({ ...detail(sandboxId, 'failed'), error: 'the host failed' } as unknown as SandboxDto)
    const api = fakeApi(() => 'failed')
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      reads++
      if (path === 'spent budget') await new Promise((r) => setTimeout(r, 5_000))
      const status = path === 'refuted report re-read' && reads === 1 ? 'booting' : 'failed'
      const item = status === 'failed' ? failed(id) : detail(id, status)
      if (url === '/sandboxes/batch-wait') {
        api.batches.push(config?.params ?? {})
        return { data: { sandboxes: [item] }, headers: {} }
      }
      api.singleReads.push(id)
      return { data: item, headers: {} }
    })
    ;(api.instance as unknown as { delete: jest.Mock }).delete = jest.fn(async () => ({ data: {}, headers: {} }))
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { confirmRereadMs: [20, 40, 80, 160], confirmRereadMaxMs: 300, pongDeadlineMs: 200, finalCheckReserveMs: path === 'final check' ? 1_000_000 : 0 }, path === 'batched read' ? { enabled: false } : undefined)
    const sandbox = makeSandbox(detail(id, 'booting'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
    let outcome: unknown
    try {
      const run = (sandbox as unknown as Record<string, (options: { timeoutSeconds: number }) => Promise<unknown>>)[call]!
      void run.call(sandbox, { timeoutSeconds: path === 'spent budget' ? 1 : 10 }).then(() => { outcome = 'returned' }, (error: unknown) => { outcome = error })
      if (call === 'restart') {
        // The first step ends on stopping; the next step subscribes again and
        // is answered with the failure.
        await jest.advanceTimersByTimeAsync(50)
        expect(ws.subscribed()).toHaveLength(1)
        ws.inject({ type: 'snapshot', id, status: 'running', version: 1 })
        ws.inject({ type: 'event', id, status: 'stopping', version: 2 })
        await jest.advanceTimersByTimeAsync(50)
        expect(ws.subscribed()).toHaveLength(2)
        ws.inject({ type: 'snapshot', id, status: 'failed', version: 3, error: 'the host failed' })
      } else if (path !== 'batched read' && path !== 'final check') {
        await jest.advanceTimersByTimeAsync(50)
        expect(ws.subscribed()).toHaveLength(1)
        ws.inject({ type: 'snapshot', id, status: 'booting', version: 1 })
        ws.inject({ type: 'event', id, status: 'failed', version: 3, error: 'the host failed' })
      }
      await jest.advanceTimersByTimeAsync(10_000)
      expect(outcome).toBeInstanceOf(SandboxTerminalStateError)
      expect(outcome).toMatchObject({ operation: call, state: 'error', rawState: 'failed', statusCode: 409, code: 'CONFLICT', source: 'SDK' })
      expect((outcome as Error).message).toBe(`${call} did not complete: sandbox ${id} is error: the host failed`)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('reads once when a reconnect falls inside the final check window', async () => {
    // The final check re-subscribes, then the socket drops and reconnects
    // within the check's window: the one read is still had, once. The
    // reconnect back-off (up to 250 ms) and the read (about 250 ms after the
    // re-subscribe) race; the read's answer is held until the new socket has
    // subscribed, so either order ends the same way. On fake timers, the
    // mark's jitter and the reconnect back-off pinned (0.5): the
    // re-subscribe is queued at 4.5 s and goes out with the next flush (5 ms).
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'running')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const answer = (api.instance.get as jest.Mock).getMockImplementation()!
    const readAt: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: unknown) => {
      readAt.push(Date.now())
      await until(() => second.subscribed().length >= 1)
      return answer(url, config)
    })
    const h = hub(api, [first, second], { clientPingAfterMs: 60_000, pongDeadlineMs: 300 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 6_000, reader: api.instance })
      const outcome = waiting.then((o) => o.state, (error: unknown) => error)
      await advanceUntil(() => first.subscribed().length === 1)
      first.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      // The final check's re-subscribe, then the socket drops.
      await advanceUntil(() => first.subscribed().length === 2, 6_000)
      expect(Date.now()).toBe(4_505)
      first.close(1006)
      await advanceUntil(() => second.subscribed().length >= 1)
      await jest.advanceTimersByTimeAsync(1_000)
      expect(await outcome).toBe('started')
      expect(api.batches).toHaveLength(1)
      // The one read: the re-subscribe's window (the 300 ms pong deadline,
      // under half the budget left), then the final reads' 5 ms gathering.
      expect(readAt).toEqual([4_505 + 300 + 5])
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('takes a server-shaped batch item without wiping the fields it lacks', async () => {
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const { createSandbox } = await import('./helpers/sandbox')
    const full = {
      ...detail('abc-regiona', 'booting'), labels: { team: 'a' }, persistent: true, spot: true, forked_from: 'src-regiona',
      started_at: '2026-12-01T10:00:00Z', lifecycle_policy: { idle_expiry_seconds: 900, on_idle_timeout: 'stop', wake_on_request: false },
      ssh_gateway_host: 'ssh.old.example', ssh_gateway_port: 22,
    }
    // As the API serves it: no extras, the run timestamps null, and a field it
    // does carry (a changed cpu) replaces the handle's.
    ;(api.instance.get as jest.Mock).mockImplementation(async () => ({
      data: { sandboxes: [{ ...detail('abc-regiona', 'running'), cpu: 4, started_at: null, stopped_at: null, updated_at: null }] },
      headers: {},
    }))
    const sandbox = createSandbox(full, api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
    await sandbox.wait({ timeoutSeconds: 10 })
    expect(sandbox.state).toBe('started')
    expect(sandbox.cpu).toBe(4)
    expect(sandbox.labels).toEqual({ team: 'a' })
    expect(sandbox.persistent).toBe(true)
    expect(sandbox.spot).toBe(true)
    expect(sandbox.forkedFrom).toBe('src-regiona')
    expect(sandbox.startedAt).toBe('2026-12-01T10:00:00Z')
    expect(sandbox.lifecyclePolicy?.idleExpirySeconds).toBe(900)
    expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual(['ssh.old.example', 22])
  })

  it.each([['an empty host', { ssh_gateway_host: '' }, [undefined, 22]], ['port 0', { ssh_gateway_port: 0 }, ['ssh.old.example', undefined]]] as const)('clears the SSH gateway a batch item carries as none (%s)', async (_name, carried, expected) => {
    // A batch item that carries the field with an empty value (a blank host,
    // port 0) clears the handle's, as Python and Go take it; an omitted one
    // keeps it.
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const { createSandbox } = await import('./helpers/sandbox')
    const full = { ...detail('abc-regiona', 'booting'), ssh_gateway_host: 'ssh.old.example', ssh_gateway_port: 22 }
    ;(api.instance.get as jest.Mock).mockImplementation(async () => ({
      data: { sandboxes: [{ ...detail('abc-regiona', 'running'), ...carried }] },
      headers: {},
    }))
    const sandbox = createSandbox(full, api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
    await sandbox.wait({ timeoutSeconds: 10 })
    expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual(expected)
  })

  it('backs a refused mint off with its retry hint as the floor', async () => {
    const mints: number[] = []
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      mints.push(Date.now())
      if (mints.length <= 3) throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 100 })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    // On fake timers, with a fixed draw: the hint, 100 ms lengthened by
    // 0.4 x 20%, is 108 ms; the back-off windows 250, 500, 1000 ms give 100,
    // 200, 400 ms.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const random = jest.spyOn(Math, 'random').mockReturnValue(0.4)
    try {
      const h = hub(api, [ws], { batchMinIntervalMs: 20 })
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      for (let step = 0; step < 300 && ws.subscribed().length === 0; step++) await jest.advanceTimersByTimeAsync(10)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await jest.advanceTimersByTimeAsync(0)
      await waiting
      await h.detach()
    } finally {
      jest.useRealTimers()
      random.mockRestore()
    }
    const gaps = mints.slice(1).map((at, index) => at - mints[index]!)
    // max(hint, back-off): 108, 200, 400; never hint + back-off (208, 308, 508).
    expect(gaps).toEqual([108, 200, 400])
  })

  it('moves an id the server answers at once out of the held batch', async () => {
    const api = fakeApi(() => undefined)
    const requests: Record<string, unknown>[] = []
    const statuses: Record<string, string> = { 'a-regiona': 'stopped', 'b-regiona': 'booting' }
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; signal: AbortSignal }) => {
      requests.push(config.params)
      const ids = String(config.params['ids']).split(',')
      if (config.params['wait'] !== undefined && !ids.includes('a-regiona')) {
        await new Promise((resolve, reject) => {
          const t = setTimeout(resolve, Number(config.params['timeout_ms']))
          config.signal.addEventListener('abort', () => { clearTimeout(t); reject(new Error('aborted')) })
        })
      }
      return { data: { sandboxes: ids.map((id) => detail(id, statuses[id]!)) }, headers: {} }
    })
    const h = hub(api, [], { batchMinIntervalMs: 20, batchMaxIntervalMs: 40 }, { enabled: false })
    await Promise.all(['a-regiona', 'b-regiona'].map((id) => h.wait(id, started(), { timeout: 1_000, reader: api.instance }).catch(() => undefined)))
    const unheldA = requests.filter((q) => q['ids'] === 'a-regiona' && q['wait'] === undefined)
    const heldB = requests.filter((q) => String(q['ids']).includes('b-regiona') && q['wait'] !== undefined)
    expect(unheldA.length).toBeGreaterThan(0)
    expect(heldB.length).toBeLessThanOrEqual(6)
  })

  it('fails only the wait whose batch item is malformed', async () => {
    const api = fakeApi(() => undefined)
    ;(api.instance.get as jest.Mock).mockImplementation(async () => ({
      data: { sandboxes: [{ ...detail('bad-regiona', 'running'), cpu: 'many' }, detail('good-regiona', 'running')] }, headers: {},
    }))
    const h = hub(api, [], {}, { enabled: false })
    const results = await Promise.allSettled(['bad-regiona', 'good-regiona'].map((id) => h.wait(id, started(), { timeout: 5_000, reader: api.instance })))
    expect(results[0]).toMatchObject({ status: 'rejected', reason: { statusCode: 400 } })
    expect(results[1]).toMatchObject({ status: 'fulfilled', value: { state: 'started' } })
  })

  it('ends the final check read after one partial answer', async () => {
    const api = fakeApi(() => undefined)
    api.batchHeaders = () => ({ 'x-daytona-cells-failed': 'b' })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { pongDeadlineMs: 50, batchMinIntervalMs: 20 })
    const error = await h.wait('abc-regiona', started(), { timeout: 1_000, reader: api.instance }).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(RequestTimeoutError)
    expect(api.batches).toHaveLength(1)
    // The partial answer is the timeout's cause.
    expect((error as RequestTimeoutError).cause).toMatchObject({ code: 'SERVICE_UNAVAILABLE', message: expect.stringContaining('some endpoints went unread') })
  })

  it('keeps subscribe frames under the frame byte limit', () => {
    const entries = Array.from({ length: 1000 }, (_, index) => ({ id: `sbx_${'x'.repeat(60)}${String(index).padStart(4, '0')}-regiona`, known: false }))
    const frames = frameChunks(entries, 'subscribe')
    expect(frames.length).toBeGreaterThan(1)
    expect(frames.reduce((total, frame) => total + frame.length, 0)).toBe(1000)
    for (const frame of frames) expect(Buffer.byteLength(JSON.stringify({ type: 'subscribe', ids: frame }))).toBeLessThanOrEqual(65_536)
  })

  /** On fake timers, the final-check mark's jitter pinned (0.5: no change). */
  async function finalCheckScene(afterResubscribe: (ws: FakeWebSocket) => void, timeoutMs: number, pongDeadlineMs: number): Promise<{ api: Api; resubscribedAt: number; readAt: number }> {
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'booting')
    const reads: number[] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: unknown) => {
      reads.push(Date.now())
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { pongDeadlineMs })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: timeoutMs, reader: api.instance })
      const outcome = waiting.then(() => undefined, (error: unknown) => error)
      await advanceUntil(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      await advanceUntil(() => ws.subscribed().length === 2, timeoutMs + 1_000)
      const resubscribedAt = Date.now()
      afterResubscribe(ws)
      await jest.advanceTimersByTimeAsync(timeoutMs + 1_000)
      expect(await outcome).toBeInstanceOf(RequestTimeoutError)
      return { api, resubscribedAt, readAt: reads[0] ?? Infinity }
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  }

  it('reads at the final check unless its own id answers the re-subscribe', async () => {
    // Another id's event and a pong arrive, but no snapshot of this id.
    const { api } = await finalCheckScene((ws) => {
      ws.inject({ type: 'event', id: 'other-regiona', status: 'running', version: 1 })
      ws.inject({ type: 'pong' })
    }, 1_000, 50)
    // One read of the sandbox as it is now: no hold and no target.
    expect(api.batches).toEqual([{ ids: 'abc-regiona' }])
  })

  it('skips the final check read when its own id answers', async () => {
    const { api } = await finalCheckScene((ws) => ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 2 }), 1_000, 50)
    expect(api.batches).toEqual([])
  })

  it('reads at once when the re-subscribed id is refused with LIMIT', async () => {
    // The window is half the 1 s left (500 ms); the LIMIT reads at once:
    // after the final reads' 5 ms gathering, not at the window's end.
    const { api, resubscribedAt, readAt } = await finalCheckScene((ws) => ws.inject({ type: 'error', id: 'abc-regiona', code: 'LIMIT', message: 'retry' }), 4_000, 10_000)
    expect(api.batches).toHaveLength(1)
    expect(readAt - resubscribedAt).toBe(5)
  })

  it('puts a ±10% jitter on the final check mark', () => {
    expect(finalCheckSchedule(60_000, 15_000, 10_000, 1.1)[0]).toBeCloseTo(43_500)
    expect(finalCheckSchedule(60_000, 15_000, 10_000, 0.9)[0]).toBeCloseTo(46_500)
  })
})

describe('review round 2', () => {
  function context(api: Api, h: WaitHub, id = 'abc-regiona'): SandboxWaitContext & { observed: () => WaitOutcome | undefined } {
    let observed: WaitOutcome | undefined
    return {
      id, hub: h, api: api.instance,
      read: async () => {
        const value = (await api.instance.get(`/sandboxes/${id}`)) as { data: SandboxDto }
        const status = value.data.status as string
        observed = { state: (status === 'deleted' ? 'destroyed' : status === 'running' ? 'started' : 'starting') as SandboxState, rawState: status }
        return observed
      },
      current: () => observed ?? { state: 'starting', rawState: 'booting' },
      observe: (outcome) => { observed = outcome },
      adopt: () => {},
      observed: () => observed,
    }
  }

  it('lets a close that began win over a wait that ended with it', async () => {
    // The hub wait resolves, and the client begins closing before the waiter
    // resumes: the wait throws ClientClosedError, not its result.
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const closing = new AbortController()
    jest.spyOn(h, 'wait').mockImplementation(async () => {
      queueMicrotask(() => closing.abort())
      return { state: 'started', rawState: 'running' }
    })
    try {
      await expect(waitForSandboxState({ ...context(api, h), closed: closing.signal }, ['started'], { timeoutSeconds: 10 })).rejects.toBeInstanceOf(ClientClosedError)
    } finally {
      await h.detach()
    }
  })

  it.each(['terminal', 'not found', 'timeout'] as const)('lets a close that began win over a wait that ended with a %s rejection', async (kind) => {
    // The hub wait rejects, and the client begins closing before the waiter
    // resumes: the wait throws ClientClosedError, not the rejection.
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    const closing = new AbortController()
    jest.spyOn(h, 'wait').mockImplementation(async () => {
      queueMicrotask(() => closing.abort())
      if (kind === 'terminal') throw new SandboxTerminalStateError('abc-regiona', 'error', { rawState: 'failed' })
      if (kind === 'not found') throw new NotFoundError('gone', { statusCode: 404, code: 'NOT_FOUND', source: 'SDK' })
      throw new RequestTimeoutError('late', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
    })
    try {
      await expect(waitForSandboxState({ ...context(api, h), closed: closing.signal }, ['started'], { timeoutSeconds: 10 })).rejects.toBeInstanceOf(ClientClosedError)
    } finally {
      await h.detach()
    }
  })

  it.each([['deleted', 'destroyed'], ['gone', 'destroyed'], ['running', undefined]] as const)('confirms a live destroyed event with one read (the read shows %s)', async (readStatus, raised) => {
    const api = fakeApi(() => readStatus)
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: unknown) => {
      if (readStatus === 'gone' && url !== '/sandboxes/batch-wait') {
        api.singleReads.push(url.split('/').pop() ?? '')
        throw new NotFoundError('gone', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
      }
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const waiting = waitForSandboxState(context(api, h), ['started'], { timeoutSeconds: 10 })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'deleted', version: 2 })
    if (raised === undefined) await expect(waiting).resolves.toBeUndefined()
    // A 404 of the confirming read confirms a reported `destroyed`: the report
    // throws, never a NotFoundError.
    else await expect(waiting).rejects.toMatchObject({ state: raised, rawState: 'deleted' })
    // Exactly one plain read of the sandbox, never a batched read.
    const calls = (api.instance.get as jest.Mock).mock.calls as Array<[string, { params?: unknown }?]>
    expect(calls.map(([url, config]) => [url, config?.params])).toEqual([['/sandboxes/abc-regiona', undefined]])
    expect(api.batches).toHaveLength(0)
  })

  it.each(['deleted', 'failed'])('confirms a held %s state with one read', async (heldStatus) => {
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const keeper = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>()), { timeout: 10_000 }).catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: heldStatus, version: 1 })
    await new Promise((r) => setTimeout(r, 20))
    await expect(h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })).resolves.toMatchObject({ state: 'started' })
    expect(api.singleReads).toEqual(['abc-regiona'])
    expect(ws.subscribed()).toHaveLength(1)
    await h.detach()
    await keeper
  })

  it('reads in batches when the mint answers 501 WORKLOAD_PLANE_ELSEWHERE', async () => {
    const api = fakeApi(() => 'running')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      throw new ServiceUnavailableError('elsewhere', { statusCode: 501, code: 'WORKLOAD_PLANE_ELSEWHERE', source: 'DAYTONA_API' })
    })
    let sockets = 0
    const h = new WaitHub(API_URL, 'key', { enabled: true, reconcileIntervalMs: 0 }, () => { sockets++; return new FakeWebSocket() as unknown as WebSocket }, api.instance, { subscribeFlushMs: 5, staleSweepTickMs: 0 })
    await expect(h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })).resolves.toMatchObject({ state: 'started' })
    await new Promise((r) => setTimeout(r, 100))
    expect([api.mints, api.batches.length, sockets]).toEqual([1, 1, 0])
    await h.detach()
  })

  it('retries a mint that answers 501 with another code, like a failed connect', async () => {
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      if (api.mints === 1) throw createDaytonaError('later', 501, 'NOT_IMPLEMENTED', 'DAYTONA_API')
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
    expect(api.mints).toBe(2)
    await h.detach()
  })

  it('fails a wait whose id is too long for any batch, sending nothing', async () => {
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    await expect(h.wait('x'.repeat(11_000), started(), { timeout: 5_000, reader: api.instance })).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST' })
    expect(api.batches).toEqual([])
  })

  it('refuses an id with a lone surrogate with BadRequestError, sending nothing', async () => {
    // A lone surrogate cannot be URL-encoded: no request can carry the id.
    // The wait refuses it with the SDK's error, not the runtime's URIError.
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    await expect(h.wait('ab\uD800c', started(), { timeout: 5_000, reader: api.instance })).rejects.toBeInstanceOf(BadRequestError)
    expect(() => refuseUnreadableId('ab\uDFFFc')).toThrow(BadRequestError)
    const sandbox = makeSandbox('ab\uD800c', api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
    await expect(sandbox.wait({ timeoutSeconds: 1 })).rejects.toBeInstanceOf(BadRequestError)
    await expect(sandbox.delete({ timeoutSeconds: 1 })).rejects.toBeInstanceOf(BadRequestError)
    expect(api.batches).toEqual([])
    expect(api.singleReads).toEqual([])
  })

  it('starts the final check silence window when the re-subscribe goes out', async () => {
    // The re-subscribe is held back (here by a slow send) for less than the
    // silence window counted from when it was queued: no read happens until
    // the frame has gone out and the socket then stayed silent for the window
    // (min of 2.5 s and half the budget left when it went out). On fake
    // timers, with the mark's jitter fixed (a 20 s wait marks at 15 s).
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { clientPingAfterMs: 1_000_000 })
    let outcome: unknown
    try {
      h.wait('abc-regiona', started(), { timeout: 20_000, reader: api.instance }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      // The hub only learns a send went out when ws.send returns: hold every
      // send from 14.9 s to 16.5 s.
      await jest.advanceTimersByTimeAsync(14_800)
      const sockets = (h as unknown as { sockets: Map<string, { sendChain: Promise<void> }> }).sockets
      const sock = [...sockets.values()][0]!
      sock.sendChain = sock.sendChain.then(() => new Promise<void>((resolve) => { setTimeout(resolve, 1_600) }))
      await jest.advanceTimersByTimeAsync(1_500)
      expect(api.batches).toEqual([])
      await jest.advanceTimersByTimeAsync(100)
      // Sent at 16.5 s: the window is min(2.5, (20 - 16.5) / 2) = 1.75 s.
      await jest.advanceTimersByTimeAsync(1_600)
      expect(api.batches).toEqual([])
      expect(outcome).toBeUndefined()
      await jest.advanceTimersByTimeAsync(200)
      expect(outcome).toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it.each(['final check', 'restart step'] as const)('leaves no stale answer times after refused subscribes (%s)', async (kind) => {
    // A wait holds the id; its subscribes are refused with a per-id LIMIT for
    // 20 s (retried every 2 s), then answered. Each refusal drops one send
    // time, so none piles up: a later bounded wait's final check, whose
    // re-subscribe is answered, reads nothing, and a restart step confirming
    // a held target settles on its own re-subscribe's answer. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    let refusing = true
    const plainSend = ws.send.bind(ws)
    ws.send = (data: string): void => {
      plainSend(data)
      const frame = JSON.parse(data) as { type?: string; ids?: Array<{ id: string }> }
      if (frame.type !== 'subscribe') return
      setTimeout(() => {
        for (const { id } of frame.ids ?? []) {
          ws.inject(refusing ? { type: 'error', id, code: 'LIMIT', message: 'rate' } : { type: 'snapshot', id, status: kind === 'restart step' ? 'running' : 'booting', version: 1 })
        }
      }, 1)
    }
    const h = hub(api, [ws], { clientPingAfterMs: 1_000_000, staleAfterMinMs: 1_000_000, staleAfterMs: 1_000_000, staleAfterSlowMs: 1_000_000 })
    try {
      h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>()), { timeout: 0, reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(20_000)
      refusing = false
      await jest.advanceTimersByTimeAsync(5_000)
      const sock = [...(h as unknown as { sockets: Map<string, { sentAt: Map<string, number[]> }> }).sockets.values()][0]!
      expect(sock.sentAt.get('abc-regiona') ?? []).toHaveLength(0)
      let outcome: unknown
      if (kind === 'final check') {
        h.wait('abc-regiona', started(), { timeout: 20_000, reader: api.instance }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
        await jest.advanceTimersByTimeAsync(21_000)
        expect(outcome).toBeInstanceOf(RequestTimeoutError)
        expect(api.batches).toEqual([])
      } else {
        h.wait('abc-regiona', started(), { timeout: 60_000, reader: api.instance, confirmHeld: true }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
        await jest.advanceTimersByTimeAsync(200)
        expect(outcome).toMatchObject({ state: 'started' })
        expect(api.batches).toEqual([])
      }
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it.each(['mint', 'upgrade'] as const)('reads in the final check when its re-subscribe cannot go out (the %s hangs)', async (hangs) => {
    // The socket drops just before the final check's mark, and the reconnect
    // hangs (its back-off is short, so the waits are not read in batches
    // meanwhile): the re-subscribe never goes out. Once the silence window
    // (2.5 s) has passed since it was queued, the one read runs anyway,
    // inside the budget, unheld. On fake timers, with the mark's jitter fixed
    // (a 20 s wait marks at 15 s).
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    let mints = 0
    const api = fakeApi(() => 'running')
    const answer = (api.instance.post as jest.Mock).getMockImplementation()!
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string, ...rest: unknown[]) => {
      if (/\/ticket$/.test(url) && ++mints > 1 && hangs === 'mint') return new Promise(() => undefined)
      return answer(url, ...rest)
    })
    const ws = new FakeWebSocket()
    const stuck = new FakeWebSocket()
    stuck.readyState = 0 // never opens
    const h = hub(api, [ws, stuck], { clientPingAfterMs: 1_000_000 })
    let outcome: unknown
    try {
      h.wait('abc-regiona', started(), { timeout: 20_000, reader: api.instance }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(14_800)
      ws.close(1001)
      // The mark at 15 s queues the re-subscribe; nothing reads before the
      // window has passed.
      await jest.advanceTimersByTimeAsync(2_500)
      expect(api.batches).toEqual([])
      await jest.advanceTimersByTimeAsync(200)
      expect(outcome).toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
      expect(api.batches[0]).not.toHaveProperty('wait')
      expect(api.batches[0]).not.toHaveProperty('wait_exact')
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it.each([20_000, 60_000])('reads in the final check when its re-subscribe cannot go out, with a fractional window (%i ms budget)', async (budget) => {
    // Math.random 0.123 makes the window to send the re-subscribe fractional
    // (its end is not a whole millisecond); a timer set for it can fire just
    // before it. The check is armed again rather than given up: the socket
    // dropped and its reconnect hangs, so the one read runs. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.123)
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const stuck = new FakeWebSocket()
    stuck.readyState = 0 // never opens
    const h = hub(api, [ws, stuck], { clientPingAfterMs: 1_000_000 })
    let outcome: unknown
    try {
      h.wait('abc-regiona', started(), { timeout: budget, reader: api.instance }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(2_900)
      ws.close(1001)
      await jest.advanceTimersByTimeAsync(budget)
      expect(outcome).toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it.each([50, 200, 390, 500])('reads nothing on a healthy socket with a %i ms budget', async (budget) => {
    // The socket answers every subscribe at once; each final check's window
    // is shorter than the subscribe flush delay, so its re-subscribe goes out
    // at once and is answered. Default flush delay and stale sweep. On fake
    // timers, with the mark's jitter fixed (whole-millisecond windows).
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'booting')
    const ws = answeringSocket()
    const h = hub(api, [ws], { subscribeFlushMs: undefined, staleSweepTickMs: undefined })
    try {
      const all = Array.from({ length: 10 }, (_, index) => h.wait(`ab${index}-regiona`, started(), { timeout: budget, reader: api.instance }).catch((error: unknown) => error))
      await jest.advanceTimersByTimeAsync(budget + 1_000)
      for (const result of await Promise.all(all)) expect(result).toBeInstanceOf(RequestTimeoutError)
      expect(api.batches).toEqual([])
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it('knows whether a socket has waiters without scanning its subscriptions', async () => {
    // 1,000 waits on one socket, resolved by their answers one frame each:
    // each frame and each release asks whether the socket still has a
    // waiter. That is a count kept as waiters and subscriptions change; it
    // never walks the subscriptions. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { clientPingAfterMs: 1_000_000, staleSweepTickMs: 0 })
    try {
      const ids = Array.from({ length: 1_000 }, (_, index) => `ab${index}-regiona`)
      const all = ids.map((id) => h.wait(id, started(), { timeout: 0, reader: api.instance }))
      await jest.advanceTimersByTimeAsync(100)
      const sock = [...(h as unknown as { sockets: Map<string, { subscriptions: Set<string> }> }).sockets.values()][0]!
      let iterations = 0
      const iterate = Set.prototype[Symbol.iterator]
      const counted = new Set(sock.subscriptions)
      counted[Symbol.iterator] = function (this: Set<string>): SetIterator<string> {
        iterations++
        return iterate.call(this)
      }
      counted.values = counted[Symbol.iterator]
      ;(sock as { subscriptions: Set<string> }).subscriptions = counted
      for (const id of ids) ws.inject({ type: 'snapshot', id, status: 'running', version: 1 })
      await jest.advanceTimersByTimeAsync(100)
      await Promise.all(all)
      expect(iterations).toBe(0)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  describe('short final-check windows keep the flush pace', () => {
    // Every frame the client sends, with when it went out.
    const clocked = (): { ws: FakeWebSocket; at: Array<{ at: number; type: string }> } => {
      const ws = answeringSocket()
      const at: Array<{ at: number; type: string }> = []
      const send = ws.send.bind(ws)
      ws.send = (data: string): void => {
        at.push({ at: Date.now(), type: (JSON.parse(data) as { type: string }).type })
        send(data)
      }
      return { ws, at }
    }
    const mostInASecond = (at: number[]): number => {
      let most = 0
      let first = 0
      for (let last = 0; last < at.length; last++) {
        while (at[last]! - at[first]! >= 1_000) first++
        most = Math.max(most, last - first + 1)
      }
      return most
    }
    const subscribes = (at: Array<{ at: number; type: string }>): number[] => at.filter((f) => f.type === 'subscribe').map((f) => f.at)

    it('1,000 waits with a 300 ms budget together send a handful of subscribe frames', async () => {
      // Their final checks' windows (about 37 ms) are shorter than the flush
      // delay; the flushes they bring forward stay one flush delay apart.
      jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
      const api = fakeApi(() => 'booting')
      const { ws, at } = clocked()
      const h = hub(api, [ws], { subscribeFlushMs: undefined, staleSweepTickMs: undefined, clientPingAfterMs: 1_000_000 })
      try {
        const all = Array.from({ length: 1_000 }, (_, index) => h.wait(`ab${index}-regiona`, started(), { timeout: 300, reader: api.instance }).catch(() => undefined))
        await jest.advanceTimersByTimeAsync(1_300)
        await Promise.all(all)
        expect(subscribes(at).length).toBeLessThanOrEqual(3)
        expect(ws.subscribed().flat()).toHaveLength(2_000)
        expect(api.batches).toEqual([])
      } finally {
        await h.detach()
        jest.useRealTimers()
      }
    })

    it('10,000 waits with a 300 ms budget, one a millisecond, send at most 21 subscribe frames in any second', async () => {
      jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
      const api = fakeApi(() => 'booting')
      const { ws, at } = clocked()
      const h = hub(api, [ws], { subscribeFlushMs: undefined, staleSweepTickMs: undefined, clientPingAfterMs: 1_000_000 })
      try {
        const all: Array<Promise<unknown>> = []
        for (let index = 0; index < 10_000; index++) {
          all.push(h.wait(`ab${index}-regiona`, started(), { timeout: 300, reader: api.instance }).catch(() => undefined))
          await jest.advanceTimersByTimeAsync(1)
        }
        await jest.advanceTimersByTimeAsync(1_000)
        await Promise.all(all)
        expect(mostInASecond(subscribes(at))).toBeLessThanOrEqual(21)
        expect(mostInASecond(at.map((f) => f.at))).toBeLessThanOrEqual(100)
        expect(api.batches).toEqual([])
      } finally {
        await h.detach()
        jest.useRealTimers()
      }
    }, 120_000)

    it('50 loops of 200 ms waits send at most 21 subscribe frames in any second', async () => {
      // A bound check, not the guard of the paced short-window flush: it also
      // held before the pace (about 13 frames a second, these loops' final
      // checks rarely sharing an instant). The 10,000 staggered waits above
      // are the guard.
      jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
      const api = fakeApi(() => 'booting')
      const { ws, at } = clocked()
      const h = hub(api, [ws], { subscribeFlushMs: undefined, staleSweepTickMs: undefined, clientPingAfterMs: 1_000_000 })
      let stop = false
      try {
        const loops = Array.from({ length: 50 }, async (_, index) => {
          while (!stop) await h.wait(`ab${index}-regiona`, started(), { timeout: 200, reader: api.instance }).catch(() => undefined)
        })
        await jest.advanceTimersByTimeAsync(5_000)
        stop = true
        await jest.advanceTimersByTimeAsync(1_000)
        await Promise.all(loops)
        expect(subscribes(at).length).toBeGreaterThanOrEqual(40)
        expect(mostInASecond(subscribes(at))).toBeLessThanOrEqual(21)
        expect(mostInASecond(at.map((f) => f.at))).toBeLessThanOrEqual(100)
        expect(api.batches).toEqual([])
      } finally {
        await h.detach()
        jest.useRealTimers()
      }
    })
  })

  it('reads nothing while an open connection holds back the re-subscribe, and once when it then closes', async () => {
    // The final check queues its re-subscribe at 15 s, behind a send that
    // waits for the subscribe budget (more ids than the burst), so it is
    // still unsent when its 2.5 s window ends: the connection is open, so
    // nothing reads then. At 19 s the connection closes and the reconnect
    // hangs: the re-subscribe can no longer go out, and the one read runs
    // then. On fake timers, with the mark's jitter fixed.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const stuck = new FakeWebSocket()
    stuck.readyState = 0 // never opens
    const h = hub(api, [ws, stuck], { clientPingAfterMs: 1_000_000 })
    let outcome: unknown
    try {
      h.wait('abc-regiona', started(), { timeout: 20_000, reader: api.instance }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      // Spend the socket's subscribe budget: the next send waits ~1 s per
      // 8,000 ids beyond it.
      const sock = [...(h as unknown as { sockets: Map<string, { subscribeTokens: number; subscribeTokensAt: number }> }).sockets.values()][0]!
      await jest.advanceTimersByTimeAsync(14_890)
      sock.subscribeTokens = -40_000
      sock.subscribeTokensAt = Date.now()
      await jest.advanceTimersByTimeAsync(3_000)
      expect(ws.subscribed()).toHaveLength(1)
      expect(api.batches).toEqual([])
      await jest.advanceTimersByTimeAsync(1_000)
      ws.close(1001)
      await jest.advanceTimersByTimeAsync(10)
      expect(outcome).toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it('handles the answers to a new socket\'s first subscribe frames while the rest wait for budget', async () => {
    // 33,000 waits: a new socket's resubscribe sends 32 frames of 1,000 ids
    // (its burst), then waits ~125 ms for budget for the last one. Every
    // answer is handled, the first ones before that frame goes out. On fake
    // timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'booting')
    const ws = answeringSocket()
    const h = hub(api, [ws], { clientPingAfterMs: 1_000_000, finalCheckReserveMs: 0, staleSweepTickMs: 0 })
    try {
      const ids = Array.from({ length: 33_000 }, (_, index) => `ab${index}-regiona`)
      for (const id of ids) h.wait(id, started(), { timeout: 60_000, reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(60)
      const sock = [...(h as unknown as { sockets: Map<string, { answeredAt: Map<string, number> }> }).sockets.values()][0]!
      expect(ws.subscribed()).toHaveLength(32)
      expect(sock.answeredAt.size).toBe(32_000)
      await jest.advanceTimersByTimeAsync(200)
      expect(ws.subscribed()).toHaveLength(33)
      expect(sock.answeredAt.size).toBe(33_000)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('keeps reading in batches until a new socket sends its first frame', async () => {
    const api = fakeApi(() => 'booting')
    let mints = 0
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      mints++
      // The next mint is further away than the (scaled) minimum interval.
      if (mints === 1) throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 200 })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { batchMinIntervalMs: 20, batchMaxIntervalMs: 20, finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => ws.subscribed().length === 1)
    const seen = api.batches.length
    await new Promise((r) => setTimeout(r, 200))
    expect(api.batches.length).toBeGreaterThanOrEqual(seen + 2)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
    await new Promise((r) => setTimeout(r, 50))
    const settled = api.batches.length
    await new Promise((r) => setTimeout(r, 200))
    expect(api.batches.length).toBeLessThanOrEqual(settled + 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })

  it('gives each new socket the full subscribe burst', async () => {
    const api = fakeApi(() => undefined)
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const h = hub(api, [first, second], { finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => first.subscribed().length === 1)
    const sock = [...(h as unknown as { sockets: Map<string, { subscribeTokens: number }> }).sockets.values()][0]!
    sock.subscribeTokens = -5_000
    first.close(1006)
    await until(() => second.subscribed().length === 1, 3_000)
    expect(sock.subscribeTokens).toBeGreaterThan(30_000)
    second.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
    await expect(waiting).resolves.toMatchObject({ state: 'started' })
  })

  it('never lets an unsubscribe overtake a subscribe waiting for budget', async () => {
    const api = fakeApi(() => undefined)
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance }).catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    const sock = [...(h as unknown as { sockets: Map<string, { subscribeTokens: number; subscribeTokensAt: number }> }).sockets.values()][0]!
    sock.subscribeTokens = -800
    sock.subscribeTokensAt = Date.now()
    const internals = h as unknown as { sendSubscribeIds: (s: unknown, ids: string[]) => Promise<void>; sendUnsubscribeIds: (s: unknown, ws: unknown, ids: string[]) => Promise<void> }
    const subscribe = internals.sendSubscribeIds(sock, ['abc-regiona'])
    await internals.sendUnsubscribeIds(sock, ws, ['abc-regiona'])
    await subscribe
    expect(ws.frames().slice(1).map((frame) => frame['type'])).toEqual(['subscribe', 'unsubscribe'])
    await h.detach()
    await waiting
  })

  it('spaces subscribe frames by the budget even when their sleeps end together', async () => {
    const api = fakeApi(() => undefined)
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance }).catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    const sock = [...(h as unknown as { sockets: Map<string, { subscribeTokens: number; subscribeTokensAt: number; subscriptions: Set<string> }> }).sockets.values()][0]!
    sock.subscribeTokens = 0
    sock.subscribeTokensAt = Date.now()
    const internals = h as unknown as { sendSubscribeIds: (s: unknown, ids: string[]) => Promise<void> }
    // Ids the socket holds subscriptions for (a send skips any it no longer does).
    const ids = (n: number): string[] => Array.from({ length: 800 }, (_, i) => `sb${n}-${i}-regiona`)
    for (const n of [1, 2, 3]) for (const id of ids(n)) sock.subscriptions.add(id)
    const sent: number[] = []
    const send = ws.send.bind(ws)
    ws.send = (data: string): void => { sent.push(Date.now()); send(data) }
    const began = Date.now()
    await Promise.all([internals.sendSubscribeIds(sock, ids(1)), internals.sendSubscribeIds(sock, ids(2)), internals.sendSubscribeIds(sock, ids(3))])
    // 2,400 ids at 8,000/s from an empty bucket: the last goes out ~300 ms in.
    expect(sent).toHaveLength(3)
    expect(sent[2]! - began).toBeGreaterThanOrEqual(280)
    await h.detach()
    await waiting
  })

  it('refuses a wait on a client already closed, before a held state could answer it', async () => {
    const api = fakeApi(() => undefined)
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const keeper = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>()), { timeout: 10_000 }).catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
    await new Promise((r) => setTimeout(r, 20))
    const closed = new AbortController()
    closed.abort()
    await expect(h.wait('abc-regiona', started(), { timeout: 10_000, signal: closed.signal })).rejects.toThrow('closed')
    await h.detach()
    await keeper
  })
})

describe('review round 3', () => {
  function answerAll(ws: FakeWebSocket, status: string, version: number): () => void {
    let answered = 0
    const timer = setInterval(() => {
      const frames = ws.subscribed()
      for (const ids of frames.slice(answered)) for (const id of ids) ws.inject({ type: 'snapshot', id, status, version })
      answered = frames.length
    }, 5)
    return () => { clearInterval(timer) }
  }

  it('reads a refuted report twice in its first 3.5 s, not on every snapshot', async () => {
    // Every snapshot says `failed` (provisional, never committed); every read
    // says `booting`: one read, one re-read about 2 s later, the next 4 s
    // after that (the back-off), never on a repeated snapshot.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, staleSweepTickMs: 20, staleAfterMinMs: 50, staleAfterMs: 50, staleAfterSlowMs: 50 })
    const stop = answerAll(ws, 'failed', 1)
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    void waiting.catch(() => undefined)
    await new Promise((r) => setTimeout(r, 3_500))
    expect(api.singleReads).toEqual(['abc-regiona', 'abc-regiona'])
    expect(ws.subscribed().length).toBeGreaterThan(5)
    stop()
    await h.detach()
  }, 10_000)

  it('throws when the re-read finds the report committed', async () => {
    const answers = ['booting', 'failed']
    const api = fakeApi(() => answers.shift() ?? 'failed')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
    await expect(waiting).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect(api.singleReads).toEqual(['abc-regiona', 'abc-regiona'])
  }, 10_000)

  it('lets two waits on one sandbox agree on a refuted report', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const first = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
    await until(() => api.singleReads.length === 1)
    await new Promise((r) => setTimeout(r, 20))
    const second = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    await new Promise((r) => setTimeout(r, 50))
    expect(api.singleReads).toEqual(['abc-regiona'])
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 3 })
    await expect(Promise.all([first, second])).resolves.toMatchObject([{ state: 'started' }, { state: 'started' }])
    await h.detach()
  })

  it('reads at the final check when its snapshot repeats a refuted report', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { pongDeadlineMs: 100 })
    const stop = answerAll(ws, 'failed', 1)
    // A budget shorter than the re-read's earliest time (1.8 s), so only the
    // first confirming read and the final check's read run.
    await expect(h.wait('abc-regiona', started(), { timeout: 1_500, reader: api.instance })).rejects.toBeInstanceOf(RequestTimeoutError)
    stop()
    expect(api.singleReads).toEqual(['abc-regiona'])
    expect(api.batches).toHaveLength(1)
    await h.detach()
  }, 10_000)

  it('reads a wait that joins a batch just after a re-issue within about a second', async () => {
    useVirtualTime()
    // A held at 0, C at 20 ms (re-issue at 1 s with both), B just after:
    // B's first read follows within about a second, not after the 30 s hold.
    const api = fakeApi(() => 'booting')
    const reads: Record<string, number> = {}
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; signal: AbortSignal }) => {
      const ids = String(config.params['ids']).split(',')
      for (const id of ids) reads[id] ??= Date.now()
      await new Promise((resolve, reject) => {
        const t = setTimeout(resolve, Number(config.params['timeout_ms']))
        config.signal.addEventListener('abort', () => { clearTimeout(t); reject(new Error('aborted')) })
      })
      return { data: { sandboxes: ids.map((id) => detail(id, 'booting')) }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    const began = Date.now()
    const waits = [h.wait('a-regiona', started(), { timeout: 30_000, reader: api.instance }).catch(() => undefined)]
    await jest.advanceTimersByTimeAsync(20)
    waits.push(h.wait('c-regiona', started(), { timeout: 30_000, reader: api.instance }).catch(() => undefined))
    await advanceUntil(() => reads['c-regiona'] !== undefined, 3_000)
    await jest.advanceTimersByTimeAsync(1)
    const joined = Date.now()
    waits.push(h.wait('b-regiona', started(), { timeout: 30_000, reader: api.instance }).catch(() => undefined))
    await advanceUntil(() => reads['b-regiona'] !== undefined, 3_000)
    expect(reads['b-regiona']! - joined).toBeLessThan(1_500)
    expect(reads['c-regiona']! - began).toBeGreaterThanOrEqual(995)
    await h.detach()
    await Promise.all(waits)
  }, 10_000)

  it('starts no two rounds of a batch closer than the minimum interval', async () => {
    const random = jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    const h = hub(api, [], { batchMinIntervalMs: 200, batchMaxIntervalMs: 200 }, { enabled: false })
    const starts: number[] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    // Measured where the SDK times its rounds: as each request goes out (the
    // adapter's onSend).
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      starts.push(Date.now())
      return original(url, config)
    })
    try {
      const multi = targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set<SandboxState>(['error']))
      await expect(h.wait('abc-regiona', multi, { timeout: 1_200, reader: api.instance })).rejects.toBeInstanceOf(RequestTimeoutError)
    } finally {
      random.mockRestore()
    }
    const gaps = starts.slice(1).map((at, index) => at - starts[index]!)
    expect(gaps.length).toBeGreaterThanOrEqual(3)
    expect(Math.min(...gaps)).toBeGreaterThanOrEqual(198)
  })

  it('skips an item that names no id, deciding nothing from it', async () => {
    const api = fakeApi(() => undefined)
    let round = 0
    ;(api.instance.get as jest.Mock).mockImplementation(async () => {
      round++
      if (round === 1) {
        const nameless = { ...detail('x', 'running'), id: undefined }
        return { data: { sandboxes: [nameless, detail('good-regiona', 'running')] }, headers: {} }
      }
      return { data: { sandboxes: [detail('other-regiona', 'running')] }, headers: {} }
    })
    const h = hub(api, [], { batchMinIntervalMs: 20, batchMaxIntervalMs: 20 }, { enabled: false })
    const results = await Promise.all([
      h.wait('good-regiona', started(), { timeout: 5_000, reader: api.instance }),
      h.wait('other-regiona', started(), { timeout: 5_000, reader: api.instance }),
    ])
    expect(results.map((result) => result.state)).toEqual(['started', 'started'])
    expect(round).toBe(2)
  })

  it.each([[503, 'SERVICE_UNAVAILABLE', false], [429, 'LIMIT_EXCEEDED', false], [400, 'BAD_REQUEST', true], [501, 'WORKLOAD_PLANE_ELSEWHERE', true]] as const)('retries a failed batch request only when transient (%s)', async (status, code, ends) => {
    const api = fakeApi(() => 'running')
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    let round = 0
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: unknown) => {
      round++
      if (round === 1) throw createDaytonaError('refused', status, code, 'DAYTONA_API')
      return original(url, config)
    })
    const h = hub(api, [], { batchMinIntervalMs: 20, batchMaxIntervalMs: 20 }, { enabled: false })
    const waiting = h.wait('abc-regiona', started(), { timeout: 5_000, reader: api.instance })
    if (ends) {
      const error = await waiting.catch((caught: unknown) => caught)
      expect(error).toMatchObject({ code })
      expect(error).not.toBeInstanceOf(NotFoundError)
      expect(round).toBe(1)
    } else {
      await expect(waiting).resolves.toMatchObject({ state: 'started' })
      expect(round).toBe(2)
    }
  })

  it('ends a wait whose mint and batch both answer 501 with one batch read', async () => {
    const api = fakeApi(() => 'running')
    ;(api.instance.post as jest.Mock).mockRejectedValue(createDaytonaError('elsewhere', 501, 'WORKLOAD_PLANE_ELSEWHERE', 'DAYTONA_API'))
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown> }) => {
      api.batches.push(config.params)
      throw createDaytonaError('elsewhere', 501, 'WORKLOAD_PLANE_ELSEWHERE', 'DAYTONA_API')
    })
    const h = hub(api, [])
    await expect(h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })).rejects.toMatchObject({ code: 'WORKLOAD_PLANE_ELSEWHERE' })
    expect(api.batches).toHaveLength(1)
    await h.detach()
  })

  it('fails a wait whose id no request can carry before any subscribe', async () => {
    let sockets = 0
    const api = fakeApi(() => 'running')
    const h = new WaitHub(API_URL, 'key', { enabled: true, reconcileIntervalMs: 0 }, () => { sockets++; return new FakeWebSocket() as unknown as WebSocket }, api.instance)
    await expect(h.wait('x'.repeat(70_000), started(), { timeout: 5_000 })).rejects.toMatchObject({ code: 'BAD_REQUEST' })
    expect(sockets).toBe(0)
    await h.detach()
  })
})

it('rethrows a closed client from the macOS read after the target', async () => {
  const api = fakeApi(() => 'running')
  const h = hub(api, [], {}, { enabled: false })
  const context: SandboxWaitContext = {
    id: 'abc-regiona', hub: h, api: api.instance,
    read: async () => { throw new ClientClosedError() },
    current: () => ({ state: 'starting', rawState: 'booting' }),
    observe: () => {},
    adopt: () => {},
  }
  await expect(waitForSandboxState(context, ['started'], { timeoutSeconds: 10, readAfterTarget: () => true })).rejects.toBeInstanceOf(ClientClosedError)
})

it.each([
  ['a target', 'running'],
  ['a terminal state', 'deleted'],
  ['a failure', '503'],
  ['a state that polls on, then a target', 'booting'],
  ['a state that polls on, then a failure', 'booting-503'],
] as const)('lets a close that began during the macOS read after the target win over %s', async (_name, answer) => {
  // The batched reads decide the target; the read after it (and, for a
  // state behind the target, the poll after that) is on the wire when the
  // client starts closing; it then answers. The wait throws
  // ClientClosedError, whatever the answer.
  const api = fakeApi(() => 'running')
  const h = hub(api, [], {}, { enabled: false })
  const closed = new AbortController()
  let reads = 0
  const context: SandboxWaitContext = {
    id: 'abc-regiona', hub: h, api: api.instance, closed: closed.signal,
    read: async () => {
      reads += 1
      const first = reads === 1
      if (first || !answer.startsWith('booting')) closed.abort()
      if (answer === '503' || (answer === 'booting-503' && !first)) {
        throw createDaytonaError('busy', 503, 'SERVICE_UNAVAILABLE', 'DAYTONA_API')
      }
      const status = answer.startsWith('booting') ? (first ? 'booting' : 'running') : answer
      return { state: status === 'running' ? 'started' : status === 'deleted' ? 'destroyed' : 'starting', rawState: status }
    },
    current: () => ({ state: 'starting', rawState: 'booting' }),
    observe: () => {},
    adopt: () => {},
  }
  try {
    await expect(waitForSandboxState(context, ['started'], { timeoutSeconds: 10, readAfterTarget: () => true })).rejects.toBeInstanceOf(ClientClosedError)
  } finally {
    await h.detach()
  }
})

describe('review round 4', () => {
  it.each([
    // The older snapshot still answers the final check's re-subscribe: nothing is read.
    ['final check', (): string | undefined => 'booting', 60_000, 0],
    // A newer terminal event before the older snapshot: the replayed terminal
    // state decides nothing by itself; one read refutes it.
    ['terminal', (n: number): string | undefined => (n === 1 ? 'failed' : undefined), 1_000, 1],
  ] as const)('answers an older snapshot after a newer event with the newer state (%s)', async (_name, event, budget, reads) => {
    // Every subscribe gets a newer event, then the older snapshot that
    // answers it (the stream leaves their order open). On fake timers, the
    // mark's jitter fixed.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    let version = 0
    let subscribes = 0
    const plainSend = ws.send.bind(ws)
    ws.send = (data: string): void => {
      plainSend(data)
      const frame = JSON.parse(data) as { type?: string; ids?: Array<{ id: string }> }
      if (frame.type !== 'subscribe') return
      subscribes += 1
      const status = event(subscribes)
      version += status === undefined ? 1 : 2
      const at = version
      setTimeout(() => {
        for (const { id } of frame.ids ?? []) {
          if (status !== undefined) {
            ws.inject({ type: 'event', id, status, version: at })
            ws.inject({ type: 'snapshot', id, status: 'booting', version: at - 1 })
          } else {
            ws.inject({ type: 'snapshot', id, status: 'booting', version: at })
          }
        }
      }, 0)
    }
    const h = hub(api, [ws], { clientPingAfterMs: 1_000_000 })
    try {
      const result = h.wait('abc-regiona', started(), { timeout: budget, reader: api.instance }).catch((error: unknown) => error)
      await jest.advanceTimersByTimeAsync(budget + 1_000)
      expect(await result).toBeInstanceOf(RequestTimeoutError)
      expect(api.singleReads.length + api.batches.reduce((n, b) => n + String(b['ids']).split(',').length, 0)).toBe(reads)
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it('does not let an older snapshot confirm a newer subscribe after a per-id LIMIT', async () => {
    // Subscribe #1 goes out; an event makes the hub hold `running`. A restart
    // step's held target re-subscribes (#2). The server refuses #2 with a
    // LIMIT before #1's queued snapshot: that snapshot predates the step and
    // must not confirm it.
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const keeper = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>()), { timeout: 10_000 }).catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 1 })
    await new Promise((r) => setTimeout(r, 20))
    let done = false
    const step = h.wait('abc-regiona', started(), { timeout: 10_000, confirmHeld: true }).then(() => { done = true }, () => { done = true })
    await until(() => ws.subscribed().length === 2)
    ws.inject({ type: 'error', id: 'abc-regiona', code: 'LIMIT' })
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
    await new Promise((r) => setTimeout(r, 200))
    expect(done).toBe(false)
    await h.detach()
    await Promise.all([keeper, step])
  })

  it('orders a subscribe sent in the same millisecond as a restart step before the step', async () => {
    // Two subscribes of the id go out in one millisecond; the first's snapshot
    // (running) makes the hub hold it. A restart step registers in that same
    // millisecond on the held target and re-subscribes. The second earlier
    // subscribe's snapshot then arrives: it was sent before the step, so it
    // must not confirm it, although the wall clock cannot tell the two apart.
    // The clock stands still (fake timers, never advanced past the
    // millisecond until the end).
    jest.useFakeTimers({ now: 1_000, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, subscribeFlushMs: 0 })
    const inner = h as unknown as { sockets: Map<string, unknown>; sendSubscribeIds: (sock: unknown, ids: string[]) => Promise<void> }
    const settle = async (): Promise<void> => {
      for (let pass = 0; pass < 20; pass++) {
        await jest.advanceTimersByTimeAsync(0)
        await new Promise((r) => setImmediate(r))
      }
    }
    try {
      h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['paused']), new Set<SandboxState>()), { timeout: 0 }).catch(() => undefined)
      await settle()
      expect(ws.subscribed()).toHaveLength(1)
      const sock = [...inner.sockets.values()][0]!
      await inner.sendSubscribeIds(sock, ['abc-regiona'])
      // The first subscribe's answer: the hub holds running.
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await settle()
      let outcome: string | undefined
      void h.wait('abc-regiona', started(), { timeout: 0, confirmHeld: true }).then((result) => { outcome = result.state }, () => { outcome = 'failed' })
      await settle()
      expect(Date.now()).toBe(1_000)
      // The second earlier subscribe's answer arrives after the step began.
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await settle()
      expect(outcome).toBeUndefined()
      // The step's own subscribe went out; its answer decides.
      expect(ws.subscribed()).toHaveLength(3)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await settle()
      expect(outcome).toBe('started')
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('does not let a snapshot already on its way decide a restart step', async () => {
    // The hub holds `running`; another re-subscribe of the id is outstanding
    // (its snapshot hides the held state) when a restart step registers. That
    // subscribe's snapshot predates the step and must not confirm it: the
    // step re-subscribes, and only the answer to that decides. On fake
    // timers, so the send times are distinct whatever the runner's speed.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const inner = h as unknown as { sockets: Map<string, { snapshotPending: Map<string, unknown> }>; sendSubscribeIds: (sock: unknown, ids: string[]) => Promise<void> }
    try {
      const keeper = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['paused']), new Set<SandboxState>()), { timeout: 0 })
      keeper.catch(() => undefined)
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await jest.advanceTimersByTimeAsync(100)
      const sock = [...inner.sockets.values()][0]!
      await inner.sendSubscribeIds(sock, ['abc-regiona'])
      expect(sock.snapshotPending.has('abc-regiona')).toBe(true)
      await jest.advanceTimersByTimeAsync(100)
      let outcome: string | undefined
      void h.wait('abc-regiona', started(), { timeout: 0, confirmHeld: true }).then((result) => { outcome = result.state }, () => { outcome = 'failed' })
      await jest.advanceTimersByTimeAsync(100)
      // The earlier subscribe's snapshot arrives after the step began.
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await jest.advanceTimersByTimeAsync(100)
      expect(outcome).toBeUndefined()
      // The step re-subscribed; the answer to that decides.
      expect(ws.subscribed()).toHaveLength(3)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await jest.advanceTimersByTimeAsync(100)
      expect(outcome).toBe('started')
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it.each([30, 2])('reads waits in batches while the next connect is far away (Retry-After %s)', async (retryAfter) => {
    useVirtualTime()
    // The mint answers 503 with a retry hint: the next connect is more than
    // the batch minimum interval away, so the wait is read in batches within
    // about a second. Once a socket opens, its first frame stops the reads.
    const api = fakeApi(() => 'booting')
    let mints = 0
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      mints++
      if (mints === 1) throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API', retryAfterSeconds: retryAfter })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const began = Date.now()
    const waiting = h.wait('abc-regiona', started(), { timeout: 60_000, reader: api.instance }).catch(() => undefined)
    await advanceUntil(() => api.batches.length >= 1, 3_000)
    expect(Date.now() - began).toBeLessThan(1_500)
    expect(ws.subscribed()).toHaveLength(0)
    if (retryAfter === 2) {
      await advanceUntil(() => ws.subscribed().length === 1, 5_000)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(50)
      const afterFrame = api.batches.length
      await jest.advanceTimersByTimeAsync(2_500)
      expect(api.batches).toHaveLength(afterFrame)
    }
    await h.detach()
    await waiting
  }, 15_000)

  it('learns the region endpoint of a sandbox whose id has no region tag', async () => {
    const h = hub(fakeApi(() => 'running'), [])
    const bare = '0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e7f'
    const keyFor = (id: string, region?: string): [string, string] => (h as unknown as { socketKeyFor(id: string, region?: string): [string, string] }).socketKeyFor(id, region)
    h.learn(bare, 'endpoint-b', 'regiona')
    // A wait on it, and on a tagged id of its region, rides that endpoint.
    expect(keyFor(bare, 'regiona')).toEqual(['l:endpoint-b', 'regiona'])
    expect(keyFor('abc-regiona')).toEqual(['l:endpoint-b', 'regiona'])
    // An id with no tag and no known region learns nothing.
    h.learn('0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70', 'endpoint-c')
    expect(keyFor('0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70')).toEqual(['r:_', '_'])
    await h.detach()
  })

  /** The hub's waiter record, opaque to these tests. */
  interface OpaqueWaiter { readonly sandboxId: string }
  interface FinalCheckInternals {
    readonly waiters: Map<string, OpaqueWaiter[]>
    readonly subscribeSentListeners: Set<() => void>
    whenSubscribeSent(waiter: OpaqueWaiter, since: number, sendBy: number, unsent: () => void, then: (sentAt: number) => void): void
  }

  it('stops waiting for the final check re-subscribe when the waiter settles', async () => {
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const internals = h as unknown as FinalCheckInternals
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000 })
    await until(() => ws.subscribed().length === 1)
    const waiter = internals.waiters.get('abc-regiona')![0]!
    // A re-subscribe that has not gone out yet (a send time in the future).
    internals.whenSubscribeSent(waiter, Date.now() + 60_000, Date.now() + 120_000, () => {}, () => {})
    expect(internals.subscribeSentListeners.size).toBe(1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 1 })
    await waiting
    expect(internals.subscribeSentListeners.size).toBe(0)
    await h.detach()
  })

  it('sees the final check re-subscribe go out on a socket created after it was queued', async () => {
    const api = fakeApi(() => 'booting')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const h = hub(api, [first, second], { finalCheckReserveMs: 0 })
    const internals = h as unknown as FinalCheckInternals
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000 }).catch(() => undefined)
    await until(() => first.subscribed().length === 1)
    // The first learned endpoint keeps the socket (it is only re-keyed).
    h.learn('abc-regiona', 'endpoint-x')
    await new Promise((r) => setTimeout(r, 10))
    const waiter = internals.waiters.get('abc-regiona')![0]!
    let sentAt: number | undefined
    internals.whenSubscribeSent(waiter, Date.now(), Date.now() + 10_000, () => undefined, (at) => { sentAt = at })
    // A changed endpoint moves the id to a new socket, which subscribes it.
    h.learn('abc-regiona', 'endpoint-y')
    await until(() => second.subscribed().length === 1)
    await until(() => sentAt !== undefined, 1_000)
    await h.detach()
    await waiting
  })

  it('does not settle a wait with a batch answer that arrives after its deadline', async () => {
    // The answer arrives 60 ms after the deadline, before the wait's own
    // timer has run (the event loop was busy): the timeout still decides.
    const api = fakeApi(() => 'running')
    let deadline = 0
    ;(api.instance.get as jest.Mock).mockImplementation(async () => {
      await new Promise((r) => setTimeout(r, Math.max(0, deadline - Date.now() - 20)))
      while (Date.now() < deadline + 60) { /* the event loop is busy */ }
      return { data: { sandboxes: [detail('abc-regiona', 'running')] }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    deadline = Date.now() + 300
    await expect(h.wait('abc-regiona', started(), { timeout: 300, reader: api.instance })).rejects.toBeInstanceOf(RequestTimeoutError)
    await h.detach()
  })

  it('subscribes nothing for a wait whose short budget is spent at registration', async () => {
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const realNow = Date.now.bind(Date)
    const t0 = realNow()
    let calls = 0
    // The clock moves 5 ms between the deadline's computation and the
    // waiter's registration: a 1 ms budget is already spent there.
    const now = jest.spyOn(Date, 'now').mockImplementation(() => (calls++ === 0 ? t0 : t0 + 5 + (realNow() - t0)))
    try {
      await expect(h.wait('abc-regiona', started(), { timeout: 1 })).rejects.toBeInstanceOf(RequestTimeoutError)
    } finally {
      now.mockRestore()
    }
    const sockets = (h as unknown as { sockets: Map<string, { subscriptions: Set<string> }> }).sockets
    expect([...sockets.values()].some((sock) => sock.subscriptions.has('abc-regiona'))).toBe(false)
    await new Promise((r) => setTimeout(r, 30))
    expect(ws.subscribed()).toHaveLength(0)
    await h.detach()
  })
})

describe('review round 5', () => {
  const B58 = '123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz'
  function base58(bytes: Uint8Array): string {
    let value = 0n
    for (const byte of bytes) value = value * 256n + BigInt(byte)
    let text = ''
    while (value > 0n) {
      text = B58[Number(value % 58n)] + text
      value /= 58n
    }
    return text
  }
  const uuidBody = (): string => base58(crypto.getRandomValues(new Uint8Array(16)).map((b, i) => (i === 0 ? b | 1 : b)))

  it('fails an id of another kind alone, never poisoning a batch', async () => {
    const api = fakeApi(() => 'running')
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown> }) => {
      const ids = String(config.params['ids']).split(',')
      api.batches.push(config.params)
      if (ids.some((id) => id.startsWith('vol_'))) throw createDaytonaError('a volume id is not a sandbox id', 400, 'BAD_REQUEST', 'DAYTONA_API')
      return { data: { sandboxes: ids.map((id) => detail(id, 'running')) }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    const ids = Array.from({ length: 199 }, () => crypto.randomUUID())
    const volume = `vol_${uuidBody()}`
    const results = await Promise.allSettled([...ids, volume].map((id) => h.wait(id, started(), { timeout: 10_000, reader: api.instance })))
    expect(results.slice(0, -1).every((result) => result.status === 'fulfilled')).toBe(true)
    const last = results[results.length - 1]!
    expect(last.status).toBe('rejected')
    expect((last as PromiseRejectedResult).reason).toMatchObject({ code: 'BAD_REQUEST' })
    expect(String((last as PromiseRejectedResult).reason.message)).toContain('volume')
    expect(api.batches.every((params) => !String(params['ids']).includes('vol_'))).toBe(true)
    await h.detach()
  })

  it.each(['volume', 'too long'] as const)('refuses a fork of an unreadable id (%s) before it reads its source', async (kind) => {
    // The preflight of every lifecycle call: no source read, no fork request.
    const api = fakeApi(() => 'running')
    const id = kind === 'volume' ? `vol_${uuidBody()}` : 'x'.repeat(11_000)
    for (const sandboxClass of [undefined, 'linux'] as const) {
      const sandbox = makeSandbox(sandboxClass === undefined ? id : { ...detail(id, 'running'), class: sandboxClass }, api.instance, undefined, 'key')
      for (const waitSeconds of [5, 0]) {
        await expect(sandbox.fork({ waitSeconds })).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
      }
    }
    expect((api.instance.get as jest.Mock).mock.calls).toHaveLength(0)
    expect((api.instance.post as jest.Mock).mock.calls).toHaveLength(0)
  })

  it('refuses only well-formed ids of another kind', () => {
    const body = uuidBody()
    expect(otherKind(`vol_${body}`)).toBe('volume')
    expect(otherKind(`snap_${body}-regiona`)).toBe('snapshot')
    expect(otherKind(`img_${body}`)).toBe('image')
    expect(otherKind(`fn_${body}`)).toBe('function')
    // A separator with no region tag after it is no well-formed id.
    for (const id of [`sbx_${body}`, body, 'vol_short', 'volume-regiona', crypto.randomUUID(), `vol_${body}-`]) expect(otherKind(id)).toBeUndefined()
  })

  const scaled = { confirmRereadMs: [20, 40, 80, 160], confirmRereadMaxMs: 300 }
  function answerAllRefuted(ws: FakeWebSocket): () => void {
    let answered = 0
    const timer = setInterval(() => {
      const frames = ws.subscribed()
      for (const ids of frames.slice(answered)) for (const id of ids) ws.inject({ type: 'snapshot', id, status: 'failed', version: 1 })
      answered = frames.length
    }, 5)
    return () => { clearInterval(timer) }
  }

  it('re-reads a refuted report on a back-off shared by its waits', async () => {
    useVirtualTime()
    // Every snapshot repeats `failed`; every read shows `booting`. The report
    // is read again on a back-off (2, 4, 8, 16 s, then every 30 s, each lengthened by 0-20%;
    // scaled 1:25), each counted from the end of the previous read, never on
    // a repeated snapshot, and the three waits share the reads. A slow read
    // pushes every later one back, so the test waits for the reads and
    // checks the gaps between them.
    const delays = [80, 160, 320, 640, 1_200, 1_200]
    const api = fakeApi(() => 'booting')
    const readAt: number[] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: unknown) => {
      if (url !== '/sandboxes/batch-wait') readAt.push(Date.now())
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, staleSweepTickMs: 20, staleAfterMinMs: 50, staleAfterMs: 50, staleAfterSlowMs: 50, confirmRereadMs: delays.slice(0, 4), confirmRereadMaxMs: 1_200 })
    const stop = answerAllRefuted(ws)
    const waits = [0, 1, 2].map(() => h.wait('abc-regiona', started(), { reader: api.instance }).catch(() => undefined))
    try {
      await advanceUntil(() => readAt.length > delays.length, 30_000)
      // Snapshots kept repeating the report meanwhile; none read.
      expect(ws.subscribed().length).toBeGreaterThan(20)
      delays.forEach((delay, index) => {
        const gap = readAt[index + 1]! - readAt[index]!
        // Never sooner than the back-off step (lengthened, never shortened;
        // one read for the three waits), and later by at most its
        // lengthening and the collection window: on fake timers nothing
        // else delays it.
        expect(gap).toBeGreaterThanOrEqual(delay)
        expect(gap).toBeLessThanOrEqual(Math.ceil(delay * (1 + CONFIRM_RULES.rereadSpreadMax)) + CONFIRM_RULES.windowMs)
      })
    } finally {
      stop()
      await h.detach()
      await Promise.all(waits)
    }
  }, 40_000)

  it('ends an unbounded wait when the platform commits a refuted report', async () => {
    // Two reads show `booting`; the platform then commits `failed`, which
    // sends no frame. A wait with no deadline (no final check) learns it at
    // the next re-read.
    const answers = ['booting', 'booting']
    const api = fakeApi(() => answers.shift() ?? 'failed')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { staleSweepTickMs: 20, staleAfterMinMs: 50, staleAfterMs: 50, staleAfterSlowMs: 50, ...scaled })
    const stop = answerAllRefuted(ws)
    await expect(h.wait('abc-regiona', started(), { reader: api.instance })).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect(api.singleReads).toHaveLength(3)
    stop()
    await h.detach()
  })

  it('stops re-reading a refuted report when the report changes', async () => {
    // The next re-read would be due 200 ms after the second read: the change
    // reaches the hub well before it, however loaded the runner.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, confirmRereadMs: [100, 200, 400, 800], confirmRereadMaxMs: 1_500 })
    const waiting = h.wait('abc-regiona', started(), { reader: api.instance }).catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
    await until(() => api.singleReads.length === 2)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'booting', version: 3 })
    await new Promise((r) => setTimeout(r, 500))
    expect(api.singleReads).toHaveLength(2)
    await h.detach()
    await waiting
  })

  it('fails only the waits of a closed client when the confirming read goes through it', async () => {
    const api = fakeApi(() => 'failed')
    const closedReader = { defaults: { timeout: 30_000 }, get: jest.fn(async () => { throw new ClientClosedError() }) } as unknown as AxiosInstance
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const closed = h.wait('abc-regiona', started(), { timeout: 10_000, reader: closedReader })
    void closed.catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    const other = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
    void other.catch(() => undefined)
    await new Promise((r) => setTimeout(r, 20))
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
    await expect(closed).rejects.toBeInstanceOf(ClientClosedError)
    await expect(other).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect(api.singleReads).toEqual(['abc-regiona'])
    await h.detach()
  })

  it.each(['same', 'other', 'confirmHeld', 'laggingTerminal'] as const)('lets a newcomer on a sandbox the held request carries ride it (%s)', async (kind) => {
    // A held request (2 s, the first wait's budget) is on the wire; a new wait
    // arrives every 100 ms for 1.5 s. On the same sandbox each rides that
    // request (no re-issue) and takes its answer; on other sandboxes they are
    // re-issued with, no sooner than 1 s after it went out. A newcomer the
    // answer could mislead because it may predate the newcomer's operation
    // never rides: one confirming held states (restart), and one with a
    // terminal state a lagging read can show (stopped for a resume).
    const sameId = kind !== 'other'
    const newcomer = kind === 'laggingTerminal' ? targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['error', 'stopped'])) : started()
    const api = fakeApi(() => 'running')
    let release!: () => void
    const released = new Promise<void>((resolve) => { release = resolve })
    const sent: string[][] = []
    const sentAt: number[] = []
    // When each newcomer was registered, by sandbox id.
    const registered = new Map<string, number>()
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; signal?: AbortSignal; daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      const ids = String(config.params['ids']).split(',')
      sent.push(ids)
      sentAt.push(Date.now())
      await new Promise<void>((resolve, reject) => {
        void released.then(resolve)
        config.signal?.addEventListener('abort', () => reject(new ClientClosedError()), { once: true })
      })
      return { data: { sandboxes: ids.map((id) => detail(id, 'running')) }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    try {
      const waits = [h.wait('same-regiona', started(), { timeout: 2_000, reader: api.instance })]
      await until(() => sent.length === 1)
      const began = Date.now()
      for (let index = 0; index < 15; index++) {
        await new Promise((r) => setTimeout(r, 100))
        const id = sameId ? 'same-regiona' : `sb${index}-regiona`
        waits.push(h.wait(id, newcomer, { timeout: 10_000, reader: api.instance, confirmHeld: kind === 'confirmHeld' }))
        registered.set(id, Date.now())
      }
      await new Promise((r) => setTimeout(r, Math.max(0, 1_600 - (Date.now() - began))))
      const whileHeld = sent.length
      release()
      const outcomes = await Promise.all(waits)
      expect(outcomes.map((outcome) => outcome.state)).toEqual(Array(16).fill('started'))
      if (kind === 'same') expect(sent).toEqual([['same-regiona']])
      // Newcomers on other sandboxes, and those that never ride, still
      // re-issue it.
      else expect(sent.length).toBeGreaterThanOrEqual(2)
      if (kind === 'other') {
        // Each re-issue while the request was held carries every newcomer
        // registered before it went out (a 20 ms margin for the scheduler),
        // sb0 included.
        expect(sent[1]).toContain('sb0-regiona')
        for (let request = 1; request < whileHeld; request++) {
          for (const [id, at] of registered) if (at < sentAt[request]! - 20) expect(sent[request]).toContain(id)
        }
      }
    } finally {
      await h.detach()
    }
  }, 15_000)

  it("does not answer a final check's read with the request on the wire", async () => {
    // An unheld request carrying the sandbox (a wait for several states) is
    // answered 500 ms after it went out, before a re-issue could abort it (1 s
    // after it went out). A plain wait for started, which could ride
    // otherwise, makes its final check's read while that request is on the
    // wire: that answer, from before it read, does not end it; it is read in
    // a request sent after.
    const api = fakeApi(() => 'running')
    const sentAt: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      sentAt.push(Date.now())
      await new Promise((r) => setTimeout(r, 500))
      const ids = String(config.params['ids']).split(',')
      return { data: { sandboxes: ids.map((id) => detail(id, 'running')) }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    // The second wait is read as a final check reads it: once, unheld.
    const finalCheck = started()
    const internals = h as unknown as { readWaiter: (waiter: { predicate: unknown }, once?: boolean) => void }
    const readWaiter = internals.readWaiter.bind(h)
    internals.readWaiter = (waiter, once = false): void => { readWaiter(waiter, once || waiter.predicate === finalCheck) }
    try {
      const several = targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set<SandboxState>(['error']))
      const first = h.wait('same-regiona', several, { timeout: 10_000, reader: api.instance })
      await until(() => sentAt.length === 1)
      await new Promise((r) => setTimeout(r, 100))
      const readAt = Date.now()
      const second = h.wait('same-regiona', finalCheck, { timeout: 10_000, reader: api.instance })
      const outcomes = await Promise.all([first, second])
      expect(outcomes.map((outcome) => outcome.state)).toEqual(['started', 'started'])
      expect(sentAt).toHaveLength(2)
      expect(sentAt[1]!).toBeGreaterThan(readAt)
    } finally {
      await h.detach()
    }
  })

  it('does not answer a newcomer that must not ride with the request on the wire', async () => {
    // A held request carrying the sandbox is answered 500 ms after it went
    // out, before a re-issue could abort it (1 s after it went out). A
    // newcomer that must not ride (a resume: stopped is a terminal
    // state a lagging read can show) joins while it is on the wire: that
    // answer, from before it joined, does not end it; it is read in a request
    // sent after.
    const api = fakeApi(() => 'running')
    const sentAt: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      sentAt.push(Date.now())
      await new Promise((r) => setTimeout(r, 500))
      const ids = String(config.params['ids']).split(',')
      return { data: { sandboxes: ids.map((id) => detail(id, 'running')) }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    try {
      const first = h.wait('same-regiona', started(), { timeout: 10_000, reader: api.instance })
      await until(() => sentAt.length === 1)
      await new Promise((r) => setTimeout(r, 100))
      const joinedAt = Date.now()
      const joinedStart = targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['error', 'stopped']))
      const second = h.wait('same-regiona', joinedStart, { timeout: 10_000, reader: api.instance })
      const outcomes = await Promise.all([first, second])
      expect(outcomes.map((outcome) => outcome.state)).toEqual(['started', 'started'])
      expect(sentAt).toHaveLength(2)
      expect(sentAt[1]!).toBeGreaterThan(joinedAt)
    } finally {
      await h.detach()
    }
  })

  it('pulls an idle batch round in to the minimum interval when a newcomer joins', async () => {
    useVirtualTime()
    // The batch's interval has grown (nothing changed for several rounds); a
    // wait that joins right after a round starts is read at that round's
    // start + 1 s, not after the grown interval (up to 2.4 s).
    jest.spyOn(Math, 'random').mockReturnValue(0.99)
    const api = fakeApi(() => 'booting')
    const starts: Array<{ at: number, ids: string }> = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params: Record<string, unknown> }) => {
      starts.push({ at: Date.now(), ids: String(config.params['ids']) })
      return original(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    const multi = targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set<SandboxState>(['error']))
    try {
      const first = h.wait('a-regiona', multi, { timeout: 30_000, reader: api.instance }).catch(() => undefined)
      // Rounds at 0, ~1.2, ~3.6 s: the interval is now 2 s (+20%).
      await advanceUntil(() => starts.length === 3, 10_000)
      await jest.advanceTimersByTimeAsync(20)
      const second = h.wait('b-regiona', multi, { timeout: 30_000, reader: api.instance }).catch(() => undefined)
      await advanceUntil(() => starts.length === 4, 5_000)
      expect(starts[3]!.ids).toContain('b-regiona')
      expect(starts[3]!.at - starts[2]!.at).toBeLessThan(1_300)
      await h.detach()
      await Promise.all([first, second])
    } finally {
      jest.restoreAllMocks()
    }
  }, 20_000)

  it.each([['absent', 'an earlier failure'], [null, undefined], ['disk full', 'disk full']] as const)('follows the presence of a batch item error (%s)', async (sent, expected) => {
    const api = fakeApi(() => 'running')
    const item: Record<string, unknown> = { ...detail('abc-regiona', 'running') }
    if (sent !== 'absent') item['error'] = sent
    ;(api.instance.get as jest.Mock).mockImplementation(async () => ({ data: { sandboxes: [item] }, headers: {} }))
    const h = hub(api, [], {}, { enabled: false })
    const { createSandbox } = await import('./helpers/sandbox')
    const sandbox = createSandbox({ ...detail('abc-regiona', 'booting'), error: 'an earlier failure' }, api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
    await sandbox.wait({ timeoutSeconds: 10 })
    expect(sandbox.error).toBe(expected)
    await h.detach()
  })

  it('times a batch round from when its request goes out', async () => {
    // The first round's request leaves 80 ms after it was scheduled
    // (resolving its credential, say); later ones leave at once. The second
    // round is still sent no sooner than the minimum interval after the first.
    const random = jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    const sends: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { params: Record<string, unknown>; daytona?: { onSend?: () => void } }) => {
      if (sends.length === 0) await new Promise((r) => setTimeout(r, 80))
      sends.push(Date.now())
      config.daytona?.onSend?.()
      return { data: { sandboxes: String(config.params['ids']).split(',').map((id) => detail(id, 'booting')) }, headers: {} }
    })
    const h = hub(api, [], { batchMinIntervalMs: 200, batchMaxIntervalMs: 200 }, { enabled: false })
    try {
      const multi = targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set<SandboxState>(['error']))
      await expect(h.wait('abc-regiona', multi, { timeout: 900, reader: api.instance })).rejects.toBeInstanceOf(RequestTimeoutError)
    } finally {
      random.mockRestore()
    }
    const gaps = sends.slice(1).map((at, index) => at - sends[index]!)
    expect(gaps.length).toBeGreaterThanOrEqual(2)
    expect(Math.min(...gaps)).toBeGreaterThanOrEqual(199)
    await h.detach()
  })

  it('records no subscribe send time for a frame the socket refused to send', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    ws.send = () => { throw new Error('socket closing') }
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 5_000 }).catch(() => undefined)
    await new Promise((r) => setTimeout(r, 50))
    const sockets = (h as unknown as { sockets: Map<string, { lastSent: Map<string, number>; sentAt: Map<string, number[]> }> }).sockets
    for (const sock of sockets.values()) {
      expect(sock.lastSent.has('abc-regiona')).toBe(false)
      expect(sock.sentAt.has('abc-regiona')).toBe(false)
    }
    await h.detach()
    await waiting
  })

  it('handles an upgrade refused with 429 as a refused mint, resetting the back-off only when a socket opens', async () => {
    // Every mint succeeds; the server answers the first two upgrades 429 (the
    // socket cap, claimed at the upgrade) and the third 503. The two 429s count
    // as refused mints, not failed connects, so the count grows across the
    // successful mints.
    let upgrades = 0
    const server = createServer((_req, res) => res.writeHead(404).end())
    server.on('upgrade', (_req, socket) => {
      // The hub closes a socket still connecting when it detaches, which can
      // reset this side of the connection: the server's socket must handle
      // that, or the reset escapes the test.
      socket.on('error', () => undefined)
      upgrades += 1
      const status = upgrades <= 2 ? '429 Too Many Requests\r\nRetry-After: 0.01' : '503 Service Unavailable'
      socket.end(`HTTP/1.1 ${status}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n`)
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
    const api = fakeApi(() => 'booting')
    const seen: Array<{ refusals: number; failures: number }> = []
    let h: WaitHub
    const factory = async (target: string, protocols: readonly string[]): Promise<WebSocket> => {
      const sock = [...(h as unknown as { sockets: Map<string, { mintRefusals: number; consecutiveFailures: number }> }).sockets.values()][0]!
      seen.push({ refusals: sock.mintRefusals, failures: sock.consecutiveFailures })
      return defaultWsFactory(target, protocols)
    }
    h = new WaitHub(url, 'key', { enabled: true, reconcileIntervalMs: 0 }, factory, api.instance, { subscribeFlushMs: 5, staleSweepTickMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance }).catch(() => undefined)
    try {
      await until(() => seen.length >= 3, 8_000)
      expect(seen.slice(0, 3)).toEqual([
        { refusals: 0, failures: 0 },
        { refusals: 1, failures: 0 },
        { refusals: 2, failures: 0 },
      ])
      expect(api.mints).toBeGreaterThanOrEqual(3)
    } finally {
      await h.detach()
      await waiting
      await new Promise((resolve) => server.close(resolve))
    }
  }, 15_000)

  it('resets the refused-mint back-off when a socket opens', async () => {
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      if (api.mints === 1) throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 1 })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      await until(() => ws.subscribed().length === 1)
      const sock = [...(h as unknown as { sockets: Map<string, { mintRefusals: number }> }).sockets.values()][0]!
      expect(sock.mintRefusals).toBe(0)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await expect(waiting).resolves.toMatchObject({ state: 'started' })
    } finally {
      await h.detach()
    }
  })

  it('spreads a fleet refused together over a fifth of the retry hint', () => {
    for (const refusals of [0, 3, 6]) {
      const pauses = Array.from({ length: 400 }, () => mintRefusedPauseMs(10_000, refusals))
      expect(Math.min(...pauses)).toBeGreaterThanOrEqual(10_000)
      expect(Math.max(...pauses) - Math.min(...pauses)).toBeGreaterThanOrEqual(0.2 * 10_000 * 0.8)
      const windows = new Map<number, number>()
      for (const pause of pauses) windows.set(Math.floor(pause / 100), (windows.get(Math.floor(pause / 100)) ?? 0) + 1)
      expect(Math.max(...windows.values())).toBeLessThan(100)
    }
  })

  it('never turns a huge retry hint into an early mint', () => {
    const random = jest.spyOn(Math, 'random').mockReturnValue(1)
    try {
      for (const hint of [Number.MAX_VALUE, Number.MAX_VALUE / 1.1, 1e300]) {
        // A sum past the largest double is Infinity, never a wrapped value;
        // the hub then waits the longest timer.
        expect(mintRefusedPauseMs(hint, 0)).toBeGreaterThanOrEqual(hint)
      }
    } finally {
      random.mockRestore()
    }
  })

  it('lengthens the socket retry after failed connects by up to a fifth', () => {
    const pauses = Array.from({ length: 400 }, () => fallbackRetryPauseMs())
    expect(Math.min(...pauses)).toBeGreaterThanOrEqual(60_000)
    expect(Math.max(...pauses)).toBeLessThanOrEqual(72_000)
    expect(Math.max(...pauses) - Math.min(...pauses)).toBeGreaterThanOrEqual(60_000 * 0.2 * 0.8)
  })

  it('reads nothing while a refused mint\'s next mint is only the minimum interval away', async () => {
    const random = jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      if (api.mints === 1) throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 300 })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { batchMinIntervalMs: 300, finalCheckReserveMs: 0 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 1 })
      await expect(waiting).resolves.toMatchObject({ state: 'started' })
      expect(api.mints).toBe(2)
      expect(api.batches).toEqual([])
    } finally {
      random.mockRestore()
      await h.detach()
    }
  })

  it('lets a wait joining a refuted report judge the shared read for itself', async () => {
    // A wait for stopped sees failed (provisional); its read shows running,
    // which refutes the report for it. A wait for started that registers while
    // the socket holds that report takes the same read: running is its
    // target, so it ends at once, with no new read.
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const forStopped = targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>(['destroying', 'destroyed', 'error']))
    try {
      const first = h.wait('abc-regiona', forStopped, { timeout: 0, reader: api.instance })
      first.catch(() => undefined)
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      await until(() => api.singleReads.length === 1)
      await new Promise((resolve) => setTimeout(resolve, 50))
      const second = await Promise.race([
        h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance }),
        new Promise<never>((_resolve, reject) => setTimeout(() => reject(new Error('the joining wait did not end')), 500)),
      ])
      expect(second.state).toBe('started')
      expect(api.singleReads).toHaveLength(1)
    } finally {
      await h.detach()
    }
  })

  it('lets a bounded wait joining a report the shared read refutes for it time out', async () => {
    // As above, but the read shows booting: it refutes the report for the
    // joining wait too, so that wait ends with its own timeout, never with the
    // report, and no new read is made.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const forStopped = targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>(['destroying', 'destroyed', 'error']))
    try {
      const first = h.wait('abc-regiona', forStopped, { timeout: 0, reader: api.instance })
      first.catch(() => undefined)
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      await until(() => api.singleReads.length === 1)
      await new Promise((resolve) => setTimeout(resolve, 50))
      await expect(h.wait('abc-regiona', started(), { timeout: 200, reader: api.instance })).rejects.toBeInstanceOf(RequestTimeoutError)
      expect(api.singleReads).toHaveLength(1)
    } finally {
      await h.detach()
    }
  })

  it('raises a report whose confirming read failed only for the waits it is a terminal state of', async () => {
    const api = fakeApi(() => 'running')
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string) => {
      api.singleReads.push(url.split('/').pop() ?? '')
      throw createDaytonaError('busy', 500, 'INTERNAL_ERROR', 'DAYTONA_API')
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    // A wait the reported state does not concern (no terminal states).
    const unconcerned = targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>())
    try {
      const other = h.wait('abc-regiona', unconcerned, { timeout: 0, reader: api.instance })
      other.catch(() => undefined)
      let otherSettled = false
      void other.finally(() => { otherSettled = true }).catch(() => undefined)
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 1 })
      await expect(waiting).rejects.toMatchObject({ state: 'error', rawState: 'failed' })
      await expect(waiting).rejects.toBeInstanceOf(SandboxTerminalStateError)
      expect(api.singleReads).toHaveLength(1)
      await new Promise((resolve) => setTimeout(resolve, 20))
      expect(otherSettled).toBe(false)
    } finally {
      await h.detach()
    }
  })

  it('confirms a burst of terminal reports in batches, re-reads included', async () => {
    // 500 waits see failed at once (provisional; every read shows booting):
    // unheld batch-wait requests of at most 200 ids, 3 in all, no plain read.
    // On fake timers, with no lengthening, so the 500 reports fall in one
    // collection window and their re-reads in one more.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, confirmRereadMs: [100, 200, 400, 800], confirmRereadMaxMs: 1_500 })
    const ids = Array.from({ length: 500 }, (_, index) => `sb${index}-regiona`)
    const read = (): number => api.batches.reduce((total, params) => total + String(params['ids']).split(',').length, 0)
    try {
      const waits = ids.map((id) => h.wait(id, started(), { timeout: 0, reader: api.instance }))
      for (const waiting of waits) waiting.catch(() => undefined)
      await advanceUntil(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= 500)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      await jest.advanceTimersByTimeAsync(CONFIRM_RULES.windowMs)
      expect(read()).toBe(500)
      expect(api.batches).toHaveLength(3)
      for (const params of api.batches) {
        expect(params['wait']).toBeUndefined()
        expect(params['wait_exact']).toBeUndefined()
        expect(params['timeout_ms']).toBeUndefined()
      }
      // The re-reads, 100 ms later, are batched the same way.
      await jest.advanceTimersByTimeAsync(100 + CONFIRM_RULES.windowMs)
      expect(read()).toBe(1000)
      expect(api.singleReads).toEqual([])
      expect(api.batches).toHaveLength(6)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      const results = await Promise.all(waits)
      expect(results.every((result) => result.state === 'started')).toBe(true)
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('splits a confirming batch whose ids pass the byte limit', async () => {
    // 100 long region-tagged ids report failed at once: fewer than 200, but
    // their encoded length passes the id budget, so the confirming reads take
    // two requests, each under the query-string limit.
    const api = fakeApi(() => 'running')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const ids = Array.from({ length: 100 }, (_, index) => `${'x'.repeat(140)}${String(index).padStart(3, '0')}-regiona`)
    try {
      const waits = ids.map((id) => h.wait(id, started(), { timeout: 0, reader: api.instance }))
      await until(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= 100)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      const results = await Promise.all(waits)
      expect(results.every((result) => result.state === 'started')).toBe(true)
      expect(api.singleReads).toEqual([])
      expect(api.batches).toHaveLength(2)
      expect(api.batches.flatMap((batch) => String(batch['ids']).split(',')).sort()).toEqual([...ids].sort())
      for (const batch of api.batches) {
        const query = new URLSearchParams(Object.entries(batch).map(([key, value]) => [key, String(value)])).toString()
        expect(Buffer.byteLength(query)).toBeLessThan(CLIENT_RULES.batchMaxQueryBytes)
      }
    } finally {
      await h.detach()
    }
  }, 20_000)

  it('keeps the plain read for a lone terminal report', async () => {
    const api = fakeApi(() => 'failed')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 1 })
      await expect(waiting).rejects.toBeInstanceOf(SandboxTerminalStateError)
      expect(api.singleReads).toEqual(['abc-regiona'])
      expect(api.batches).toEqual([])
    } finally {
      await h.detach()
    }
  })

  it('decides each id of a batched confirmation as its plain read would', async () => {
    const statuses: Record<string, string | undefined> = { 'a1-regiona': 'failed', 'a2-regiona': undefined, 'a3-regiona': 'running' }
    const api = fakeApi((id) => statuses[id])
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const waits = Object.keys(statuses).map((id) => h.wait(id, started(), { timeout: 10_000, reader: api.instance }))
      await until(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= 3)
      for (const id of Object.keys(statuses)) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      const [a1, a2, a3] = await Promise.allSettled(waits)
      expect(a1).toMatchObject({ status: 'rejected', reason: expect.any(SandboxTerminalStateError) })
      expect(a2).toMatchObject({ status: 'rejected', reason: expect.any(NotFoundError) })
      expect(a3).toMatchObject({ status: 'fulfilled', value: { state: 'started' } })
      expect(api.batches).toHaveLength(1)
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
    }
  })

  it('takes a missing sandbox after a reported destroyed as its confirmation, without missingIsDestroyed', async () => {
    const api = fakeApi(() => 'booting')
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string) => {
      api.singleReads.push(url.split('/').pop() ?? '')
      throw new NotFoundError('gone', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'deleted', version: 1 })
      await expect(waiting).rejects.toMatchObject({ state: 'destroyed' })
      await expect(waiting).rejects.toBeInstanceOf(SandboxTerminalStateError)
      expect(api.singleReads).toEqual(['abc-regiona'])
    } finally {
      await h.detach()
    }
  })

  it('resubscribes at once on a new socket after a LIMIT cooldown on the old one', async () => {
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const h = hub(api, [first, second], { clientPingAfterMs: 60_000 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      waiting.catch(() => undefined)
      await advanceUntil(() => first.subscribed().length === 1)
      first.inject({ type: 'error', id: 'abc-regiona', code: 'LIMIT', message: 'retry' })
      await jest.advanceTimersByTimeAsync(50)
      const dropped = Date.now()
      first.close(1006)
      await advanceUntil(() => second.subscribed().length >= 1, 1_500)
      expect(Date.now() - dropped).toBeLessThan(1_500)
      expect(second.subscribed()[0]).toEqual(['abc-regiona'])
    } finally {
      await h.detach()
    }
  })

  it('aborts a confirming batch once every wait riding it has left', async () => {
    useVirtualTime()
    // Two waits' confirming reads share one batch request the server never
    // answers. The waits run out at 300 ms (the reports raise); the request
    // is aborted then, not left to the client's request timeout.
    const api = fakeApi(() => 'booting')
    const aborted: number[] = []
    let sentAt = 0
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params?: Record<string, unknown>; signal?: AbortSignal }) => {
      if (url !== '/sandboxes/batch-wait') throw new Error(`unexpected ${url}`)
      api.batches.push(config.params ?? {})
      sentAt = Date.now()
      return new Promise((_resolve, reject) => {
        config.signal?.addEventListener('abort', () => {
          aborted.push(Date.now())
          reject(new Error('aborted'))
        })
      })
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const waits = ['a1-regiona', 'a2-regiona'].map((id) => h.wait(id, started(), { timeout: 300, reader: api.instance }))
      for (const waiting of waits) waiting.catch(() => undefined)
      await advanceUntil(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= 2)
      for (const id of ['a1-regiona', 'a2-regiona']) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      const settled = waits.map((waiting) => waiting.then(() => undefined, (error: unknown) => error))
      await advanceUntil(() => aborted.length === 1, 1_000)
      for (const outcome of settled) expect(await outcome).toBeInstanceOf(SandboxTerminalStateError)
      expect(api.batches).toHaveLength(1)
      expect(aborted[0]! - sentAt).toBeLessThan(500)
    } finally {
      await h.detach()
    }
  })

  it('keeps a confirming batch running while one of its waits still waits', async () => {
    const api = fakeApi(() => 'booting')
    let aborted = false
    let answer: ((value: unknown) => void) | undefined
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params?: Record<string, unknown>; signal?: AbortSignal }) => {
      if (url !== '/sandboxes/batch-wait') throw new Error(`unexpected ${url}`)
      api.batches.push(config.params ?? {})
      config.signal?.addEventListener('abort', () => {
        aborted = true
      })
      return new Promise((resolve) => {
        answer = resolve
      })
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const short = h.wait('a1-regiona', started(), { timeout: 300, reader: api.instance })
      short.catch(() => undefined)
      const long = h.wait('a2-regiona', started(), { timeout: 10_000, reader: api.instance })
      await until(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= 2)
      for (const id of ['a1-regiona', 'a2-regiona']) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      await expect(short).rejects.toBeInstanceOf(SandboxTerminalStateError)
      await new Promise((resolve) => setTimeout(resolve, 100))
      expect(aborted).toBe(false)
      answer?.({ data: { sandboxes: [detail('a2-regiona', 'running')] }, headers: {} })
      await expect(long).resolves.toMatchObject({ state: 'started' })
    } finally {
      await h.detach()
    }
  })

  it('keeps a LIMIT refusal a final check has not handled across the socket closing', async () => {
    const api = fakeApi(() => 'booting')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const h = hub(api, [first, second], { clientPingAfterMs: 60_000 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      waiting.catch(() => undefined)
      await until(() => first.subscribed().length === 1)
      first.inject({ type: 'error', id: 'abc-regiona', code: 'LIMIT', message: 'retry' })
      const sock = [...(h as unknown as { sockets: Map<string, { limitedAt: Map<string, number> }> }).sockets.values()][0]!
      const refused = sock.limitedAt.get('abc-regiona')
      expect(refused).toBeDefined()
      first.close(1006)
      await until(() => second.subscribed().length >= 1, 2_000)
      expect(sock.limitedAt.get('abc-regiona')).toBe(refused)
    } finally {
      await h.detach()
    }
  })

  it('starts a final check over on the socket its id moved to', async () => {
    // A's final check re-subscribed on its socket; the id then moves to the
    // keeper's socket, which answers only the subscribe the move itself sent.
    // That answers none of A's requests: the check re-subscribes on the new
    // socket and, with no answer to that, reads once. On fake timers, the
    // mark's jitter pinned (0.5): the re-subscribe is queued 3 s after the
    // wait registered and goes out with the next flush (5 ms).
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = fakeApi(() => 'booting')
    const keeperSocket = new FakeWebSocket()
    const waitSocket = new FakeWebSocket()
    const h = hub(api, [keeperSocket, waitSocket], { clientPingAfterMs: 60_000 })
    try {
      const keeper = h.wait('x-regionb', started(), { timeout: 30_000, reader: api.instance })
      keeper.catch(() => undefined)
      await advanceUntil(() => keeperSocket.subscribed().length >= 1)
      const began = Date.now()
      const waiting = h.wait('abc-regiona', started(), { timeout: 4_000, reader: api.instance })
      const outcome = waiting.then(() => undefined, (error: unknown) => error)
      await advanceUntil(() => waitSocket.subscribed().length >= 1)
      h.learn('x-regionb', 'endpoint-b')
      const abcOn = (ws: FakeWebSocket): number => ws.subscribed().filter((ids) => ids.includes('abc-regiona')).length
      waitSocket.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      // The final check's re-subscribe goes out on the wait's socket.
      await advanceUntil(() => abcOn(waitSocket) >= 2, 4_000)
      expect(Date.now() - began).toBe(3_005)
      h.learn('abc-regiona', 'endpoint-b')
      await advanceUntil(() => abcOn(keeperSocket) >= 1)
      keeperSocket.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 2 })
      await jest.advanceTimersByTimeAsync(4_000)
      expect(await outcome).toBeInstanceOf(RequestTimeoutError)
      expect(abcOn(keeperSocket)).toBeGreaterThanOrEqual(2)
      expect(api.batches).toHaveLength(1)
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('keeps a final check read one until answered, then holds the batched reads', () => {
    // The final check's one read is unheld; when the socket then stops
    // deciding, it stays that one read until it is answered, and the
    // waiter's batched reads that follow hold for its target.
    const api = fakeApi(() => 'booting')
    const h = hub(api, [])
    const placed: unknown[] = []
    const inner = h as unknown as {
      place: (waiter: { slot?: { query: unknown } }, query: unknown) => void
      stopReading: (waiter: { slot?: unknown }) => void
      readWaiter: (waiter: unknown, once?: boolean) => void
      endReadOnce: (waiter: unknown) => void
      findSocketForSandbox: (id: string) => unknown
    }
    inner.findSocketForSandbox = () => ({ reading: true })
    inner.place = (waiter, query) => {
      placed.push(query)
      waiter.slot = { query }
    }
    inner.stopReading = (waiter) => {
      waiter.slot = undefined
    }
    const waiter = { settled: false, readOnce: false, slot: undefined, readQuery: () => ['wait', 'running'] }
    inner.readWaiter(waiter, true)
    inner.readWaiter(waiter)
    expect(placed).toEqual([undefined])
    expect(waiter.readOnce).toBe(true)
    // Its answer ends it; no socket decides, so the batched reads follow.
    inner.endReadOnce(waiter)
    expect(placed).toEqual([undefined, ['wait', 'running']])
    expect(waiter.readOnce).toBe(false)
  })

  it.each(['fallbackAnswers', 'socketRecovers', 'noFallback'] as const)("keeps the final check's read through the socket's fallback (%s)", async (mode) => {
    // The final check's one read is on the wire (unheld). With
    // fallbackAnswers, no socket can decide any more before its answer
    // (booting): nothing else is sent while it is on the wire, and the held
    // batched reads follow it. With socketRecovers, the socket is back before
    // the answer (running): that answer still ends the wait. With noFallback
    // the socket decides throughout: the one read is all that is sent.
    const api = fakeApi(() => 'running')
    let release!: () => void
    let released = false
    const answered = new Promise<void>((resolve) => { release = () => { released = true; resolve() } })
    // Each request: whether it was held, and whether the first was answered when it went out.
    const sent: [boolean, boolean][] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params: Record<string, unknown>; daytona?: { onSend?: () => void } }) => {
      if (url !== '/sandboxes/batch-wait') throw new Error(`unexpected ${url}`)
      config.daytona?.onSend?.()
      sent.push(['wait' in config.params || 'wait_exact' in config.params, released])
      let status = 'running'
      if (sent.length === 1) {
        await answered
        if (mode !== 'socketRecovers') status = 'booting'
      }
      const ids = String(config.params['ids']).split(',')
      return { data: { sandboxes: ids.map((id) => detail(id, status)) }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, batchMinIntervalMs: 50 })
    type Sock = { reading: boolean }
    const inner = h as unknown as {
      sockets: Map<string, Sock>
      waiters: Map<string, unknown[]>
      readWaiter: (waiter: unknown, once?: boolean) => void
      startSocketReads: (sock: Sock) => void
      stopSocketReads: (sock: Sock) => void
    }
    let settled = false
    try {
      const wait = h.wait('abc-regiona', started(), { timeout: 60_000, reader: api.instance })
      void wait.then(() => { settled = true }, () => { settled = true })
      await until(() => ws.subscribed().flat().length >= 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      const sock = [...inner.sockets.values()][0]!
      await until(() => !sock.reading)
      // The final check reads once.
      inner.readWaiter(inner.waiters.get('abc-regiona')![0], true)
      await until(() => sent.length === 1)
      if (mode !== 'noFallback') inner.startSocketReads(sock)
      if (mode === 'socketRecovers') inner.stopSocketReads(sock)
      await new Promise((r) => setTimeout(r, 200))
      expect(sent).toHaveLength(1)
      release()
      if (mode === 'noFallback') {
        await new Promise((r) => setTimeout(r, 300))
        expect(settled).toBe(false)
        expect(sent).toEqual([[false, false]])
        return
      }
      const outcome = await wait
      expect(outcome.state).toBe('started')
      expect(sent).toEqual(mode === 'socketRecovers' ? [[false, false]] : [[false, false], [true, true]])
    } finally {
      await h.detach()
    }
  })

  type ConfirmFetch = (...args: unknown[]) => Promise<readonly [SandboxDto, boolean]>
  const fakeConfirms = (h: WaitHub, fetch: ConfirmFetch): void => {
    ;(h as unknown as { confirmFetch: ConfirmFetch }).confirmFetch = fetch
  }

  it.each(['unavailable', 'unexpected'] as const)('hands a confirming read that fails (%s) to the waits that joined it', async (failure) => {
    // Wait A (no deadline) sees failed@1 and its confirming read goes out;
    // wait B (no deadline) registers while it is on the wire. The read fails:
    // both take the failed read, and so does wait C, which registers after
    // it while a wait the report is no terminal state of keeps it alive.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    let reads = 0
    let release!: () => void
    const gate = new Promise<void>((resolve) => { release = resolve })
    fakeConfirms(h, async () => {
      reads++
      await gate
      if (failure === 'unavailable') throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' })
      throw new Error('boom')
    })
    const expected = failure === 'unavailable' ? SandboxTerminalStateError : Error
    const frame = { type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 }
    try {
      const keeper = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0, reader: api.instance })
      keeper.catch(() => undefined)
      const first = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      first.catch(() => undefined)
      await until(() => ws.subscribed().length > 0)
      ws.inject(frame)
      await until(() => reads === 1)
      const late = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      late.catch(() => undefined)
      release()
      await expect(first).rejects.toBeInstanceOf(expected)
      await expect(late).rejects.toBeInstanceOf(expected)
      if (failure === 'unexpected') {
        await expect(keeper).rejects.toBeInstanceOf(Error)
      } else {
        // The hub holds the report: C takes the failed read as it registers.
        await expect(h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })).rejects.toBeInstanceOf(SandboxTerminalStateError)
      }
      expect(reads).toBe(1)
    } finally {
      await h.detach()
    }
  })

  it.each([401, 403] as const)('reads a report again for a later wait once every read was refused (%d)', async (status) => {
    // Wait A's confirming read is refused by its own client: A fails and no
    // wait is left. A later wait is read again, not left unread.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    let reads = 0
    const refusal = status === 401
      ? new AuthenticationError('no', { statusCode: 401, code: 'UNAUTHORIZED', source: 'DAYTONA_API' })
      : new ForbiddenError('no', { statusCode: 403, code: 'FORBIDDEN', source: 'DAYTONA_API' })
    fakeConfirms(h, async () => {
      reads++
      if (reads === 1) throw refusal
      return [detail('abc-regiona', 'running'), true] as const
    })
    const frame = { type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 }
    try {
      const first = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      await until(() => ws.subscribed().length > 0)
      ws.inject(frame)
      await expect(first).rejects.toBe(refusal)
      const later = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      await new Promise((r) => setTimeout(r, 20))
      ws.inject(frame)
      await expect(later).resolves.toMatchObject({ state: 'started' })
      expect(reads).toBe(2)
    } finally {
      await h.detach()
    }
  })

  it.each(['reconnect', 'move', 'not-found move', 'shared re-learn'] as const)('does not raise a report superseded after a %s at the deadline', async (mode) => {
    // failed@2 arrives and its confirming read is on the wire; the socket
    // reconnects, or the id moves to another socket, whose snapshot shows
    // booting: the whole socket (a re-learn nothing else shares), or only
    // this region's ids (a learned-endpoint NOT_FOUND, or a re-learn while
    // another region stays on the shared endpoint). The report is no longer
    // pending: the wait times out.
    const api = fakeApi(() => 'booting')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const send = second.send.bind(second)
    second.send = (data: string): void => {
      send(data)
      if ((JSON.parse(data) as { type: string }).type === 'subscribe') {
        queueMicrotask(() => second.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 3 }))
      }
    }
    // On fake timers, the reconnect back-off pinned (0.5): the new socket's
    // snapshot comes well inside the 1.5 s budget, whatever the runner's
    // speed.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const h = hub(api, [first, second], { clientPingAfterMs: 60_000 })
    let reading = false
    fakeConfirms(h, () => {
      reading = true
      return new Promise(() => undefined)
    })
    const partial = mode === 'not-found move' || mode === 'shared re-learn'
    if (partial) {
      h.learn('abc-regiona', 'shared')
      h.learn('other-regionb', 'shared')
    }
    try {
      const result = h.wait('abc-regiona', started(), { timeout: 1_500, reader: api.instance }).catch((error: unknown) => error)
      if (partial) void h.wait('other-regionb', started(), { reader: api.instance }).catch(() => undefined)
      await advanceUntil(() => first.subscribed().flat().length === (partial ? 2 : 1))
      first.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      first.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
      await advanceUntil(() => reading)
      if (mode === 'move') {
        h.learn('abc-regiona', 'endpoint-one')
        h.learn('abc-regiona', 'endpoint-two')
      } else if (mode === 'not-found move') {
        first.inject({ type: 'error', id: 'abc-regiona', code: 'NOT_FOUND', was_known: true })
      } else if (mode === 'shared re-learn') {
        h.learn('abc-regiona', 'replacement')
      } else {
        first.close(1006)
      }
      await advanceUntil(() => second.subscribed().length >= 1, 1_000)
      expect(Date.now()).toBeLessThan(1_500)
      await jest.advanceTimersByTimeAsync(1_500)
      expect(await result).toBeInstanceOf(RequestTimeoutError)
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('keeps a refuted report and its back-off across a reconnect', async () => {
    // The report's read refutes it; the socket reconnects and the new
    // connection repeats the same report: no new read (the back-off holds).
    const api = fakeApi(() => 'booting')
    const first = new FakeWebSocket()
    const second = new FakeWebSocket()
    const h = hub(api, [first, second], { clientPingAfterMs: 60_000 })
    let reads = 0
    fakeConfirms(h, async () => {
      reads++
      return [detail('abc-regiona', 'booting'), true] as const
    })
    const frame = { type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 }
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      waiting.catch(() => undefined)
      await until(() => first.subscribed().length === 1)
      first.inject(frame)
      await until(() => reads === 1)
      first.close(1006)
      await until(() => second.subscribed().length >= 1, 3_000)
      second.inject(frame)
      await new Promise((r) => setTimeout(r, 100))
      expect(reads).toBe(1)
    } finally {
      await h.detach()
    }
  }, 10_000)

  it.each([1, 3])('waits out the server retry hint after failed connect %i', async (failure) => {
    // Every mint fails with a 120 s retry hint. Each failure waits at least
    // 120 s, the third in a row (which starts the 60-72 s fallback window)
    // included.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'booting')
    const mintedAt: number[] = []
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      mintedAt.push(Date.now())
      throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API', retryAfterMs: 120_000 })
    })
    const h = hub(api, [])
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      waiting.catch(() => undefined)
      for (let step = 0; step < 400 && mintedAt.length <= failure; step++) await jest.advanceTimersByTimeAsync(1_000)
      expect(mintedAt.length).toBe(failure + 1)
      expect(mintedAt[failure]! - mintedAt[failure - 1]!).toBeGreaterThanOrEqual(120_000)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it.each(['re-issue', 'idle wake'] as const)('lengthens a newcomer\'s round by the round\'s spread (%s)', async (kind) => {
    // A wait that joins a batch is read 1 s, lengthened by the round's spread,
    // after the round went out: a re-issue of a held request on
    // the wire, and the next round of an idle batch, alike. Clients refused
    // together, each gaining a wait, then do not send in step. On fake
    // timers, with the draw fixed (0.99: a spread of 1.198).
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0.99)
    const api = fakeApi(() => 'booting')
    const sent: Array<{ at: number, ids: string }> = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { params: Record<string, unknown>; signal?: AbortSignal; daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      sent.push({ at: Date.now(), ids: String(config.params['ids']) })
      if (kind === 're-issue') {
        await new Promise((resolve, reject) => {
          const t = setTimeout(resolve, 30_000)
          config.signal?.addEventListener('abort', () => { clearTimeout(t); reject(new Error('aborted')) })
        })
      }
      return original(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    const predicate = kind === 're-issue' ? started() : targetPredicate(new Set<SandboxState>(['started', 'stopped']), new Set<SandboxState>(['error']))
    try {
      h.wait('a-regiona', predicate, { timeout: 0, reader: api.instance }).catch(() => undefined)
      // The re-issue case joins while the held request is on the wire; the
      // idle case after the rounds at 0, 1.198 and 3.594 s (the interval grew
      // to 2 s).
      await jest.advanceTimersByTimeAsync(kind === 're-issue' ? 500 : 3_700)
      h.wait('b-regiona', predicate, { timeout: 0, reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(2_000)
      const joined = sent.filter((s) => s.ids.includes('b-regiona'))
      expect(joined.length).toBeGreaterThan(0)
      expect(joined[0]!.at).toBeCloseTo(kind === 're-issue' ? 1_198 : 3_594 + 1_198, -1)
    } finally {
      await h.detach()
      jest.useRealTimers()
      jest.restoreAllMocks()
    }
  })

  it('keeps a newcomer re-issue at least the minimum interval after the read was sent', async () => {
    // The first batched read resolves its credential slowly (it goes out
    // 160 ms after it was scheduled); a newcomer joins 10 ms after
    // scheduling. The re-issue with it still goes out no sooner than the
    // minimum interval (200 ms here) after the first read was sent.
    const api = fakeApi(() => 'booting')
    const sends: number[] = []
    let entered = false
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config: { signal?: AbortSignal; daytona?: { onSend?: () => void } }) => {
      entered = true
      if (sends.length === 0) await new Promise((r) => setTimeout(r, 160))
      config.daytona?.onSend?.()
      sends.push(Date.now())
      await new Promise((_resolve, reject) => config.signal?.addEventListener('abort', () => reject(new Error('aborted'))))
      return { data: { sandboxes: [] }, headers: {} }
    })
    const h = hub(api, [], { batchMinIntervalMs: 200 }, { enabled: false })
    try {
      const first = h.wait('a-regiona', started(), { timeout: 4_000, reader: api.instance })
      first.catch(() => undefined)
      await until(() => entered)
      await new Promise((r) => setTimeout(r, 10))
      const second = h.wait('b-regiona', started(), { timeout: 4_000, reader: api.instance })
      second.catch(() => undefined)
      await until(() => sends.length >= 2, 3_000)
      expect(sends[1]! - sends[0]!).toBeGreaterThanOrEqual(195)
    } finally {
      await h.detach()
    }
  })

  it.each([['deleting', 'destroying'], ['deleted', 'destroyed']] as const)('raises the read when a failed report is confirmed by a read showing %s', async (status, state) => {
    // The sandbox moved on between the frame and the read: the read decides,
    // so the error is the read's state with the read's reason.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    fakeConfirms(h, async () => [{ ...detail('abc-regiona', status), error: 'stale' } as SandboxDto, true] as const)
    try {
      const waiting = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['error', 'destroying', 'destroyed'])), { timeout: 10_000, reader: api.instance })
      await until(() => ws.subscribed().length > 0)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
      await expect(waiting).rejects.toMatchObject({ state, rawState: status, reason: 'stale' })
    } finally {
      await h.detach()
    }
  })

  it.each([0, 1])('keeps a refuted burst batched through its re-reads (%d ms for each wait to resume)', async (processingMs) => {
    // 500 waits (no deadline) see failed@1 at once; every read shows booting,
    // so every report is refuted and re-read on the back-off. Each re-read is
    // counted from when the read's answer arrived, the same instant for every
    // sandbox one request read, so ids read together fall due together
    // whatever time each wait takes to resume after it (here 1 ms per wait,
    // as on a loaded client): every back-off step is ceil(500 / 200) batch
    // requests, with no plain read. Five minutes on fake timers, the spread
    // fixed.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    const sent: Array<{ at: number, ids: number }> = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      if (url === '/sandboxes/batch-wait') sent.push({ at: Date.now(), ids: String(config?.params?.['ids']).split(',').length })
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, clientPingAfterMs: 1_000_000 })
    // The re-read due times taken at the first back-off step (2 s). Each
    // re-read timer is followed by the next wait's resumption, which takes
    // `processingMs` (the clock moves; nothing falls due in that time).
    const due: number[] = []
    const timeout = globalThis.setTimeout
    jest.spyOn(globalThis, 'setTimeout').mockImplementation(((callback: () => void, ms?: number) => {
      const timer = timeout(callback, ms)
      if (ms !== undefined && ms > 1_000 && ms <= 40_000) {
        if (ms <= 2_500) due.push(Date.now() + ms)
        if (processingMs > 0) jest.advanceTimersByTime(processingMs)
      }
      return timer
    }) as typeof setTimeout)
    const ids = Array.from({ length: 500 }, (_, index) => `sb${index}-regiona`)
    try {
      const waits = ids.map((id) => h.wait(id, started(), { timeout: 0, reader: api.instance }).catch(() => undefined))
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed().reduce((total, frame) => total + frame.length, 0)).toBeGreaterThanOrEqual(500)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      await jest.advanceTimersByTimeAsync(1_000)
      // The first read, answered: every sandbox's next read is due at the
      // same instant.
      expect(due).toHaveLength(500)
      expect(new Set(due).size).toBe(1)
      await jest.advanceTimersByTimeAsync(300_000)
      expect(api.singleReads).toEqual([])
      const steps = new Map<number, number[]>()
      for (const { at, ids: count } of sent) steps.set(at, [...(steps.get(at) ?? []), count])
      // The first read and the steps at 2, 6, 14, 30 s, then every 30 s.
      expect(steps.size).toBeGreaterThanOrEqual(12)
      for (const counts of steps.values()) expect([...counts].sort((a, b) => a - b)).toEqual([100, 200, 200])
      await h.detach()
      await Promise.all(waits)
    } finally {
      await h.detach()
      // The setTimeout spy wraps the fake timer: restore it first.
      jest.restoreAllMocks()
      jest.useRealTimers()
    }
  })

  it.each(['plain', 'batched'] as const)('fails a wait whose %s confirming read breaks the contract, with no floating rejection', async (readKind) => {
    // The confirming read returns a booting sandbox whose label value is not
    // a string: the wait ends with BadRequestError, and nothing escapes.
    const api = fakeApi(() => 'booting')
    const broken = { ...detail('abc-regiona', 'booting'), labels: { broken: 123 } }
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      if (url === '/sandboxes/batch-wait') {
        const ids = String(config?.params?.['ids']).split(',')
        return { data: { sandboxes: ids.map((id) => ({ ...detail(id, 'booting'), labels: { broken: 123 } })) }, headers: {} }
      }
      api.singleReads.push(url)
      return { data: broken, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const unhandled: unknown[] = []
    const onUnhandled = (error: unknown): void => { unhandled.push(error) }
    process.on('unhandledRejection', onUnhandled)
    const { createSandbox } = await import('./helpers/sandbox')
    const ids = readKind === 'plain' ? ['abc-regiona'] : ['abc-regiona', 'def-regiona']
    try {
      const waits = ids.map((id) => createSandbox(detail(id, 'booting'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h).wait({ timeoutSeconds: 0 }).then(() => undefined, (error: unknown) => error))
      await until(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= ids.length)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      for (const result of await Promise.race([Promise.all(waits), new Promise<unknown[]>((r) => setTimeout(() => r(['PENDING']), 2_000))])) {
        expect(result).toBeInstanceOf(BadRequestError)
      }
      await new Promise((r) => setTimeout(r, 50))
      expect(unhandled).toEqual([])
    } finally {
      process.off('unhandledRejection', onUnhandled)
      await h.detach()
    }
  })

  it('does not conclude an omitted id missing beside a malformed unrequested item', async () => {
    // The batch answer omits the requested id and carries a malformed item no
    // request named, in a spelling that names no sandbox identity: the
    // omitted id may be its other spelling, so a delete does not succeed.
    const api = fakeApi(() => undefined)
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config?: { params?: Record<string, unknown> }) => {
      api.batches.push(config?.params ?? {})
      return { data: { sandboxes: [{ id: 'unexpected' }] }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    try {
      const outcome = await h.wait('victim-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 1_500, reader: api.instance }).catch((error: unknown) => error)
      expect(outcome).toBeInstanceOf(RequestTimeoutError)
      expect(api.batches.length).toBeGreaterThanOrEqual(1)
    } finally {
      await h.detach()
    }
  })

  it('decodes the UUID spellings the API accepts, and only those', () => {
    const hex = SPELLING_UUID.replace(/-/g, '')
    for (const spelling of DECODED_SPELLINGS) expect([spelling, sandboxIdentity(spelling)]).toEqual([spelling, hex])
    for (const spelling of UNDECODED_SPELLINGS) expect(sandboxIdentity(spelling)).toBe(spelling)
  })

  it.each(['{' + SPELLING_UUID + '}', 'urn:uuid:' + SPELLING_UUID])('matches a wait by %s to the canonical answer', async (spelling) => {
    // The API decodes the spelling and answers with the sandbox's canonical
    // id, still deleting: a wait for destroyed is not done while the item is
    // present.
    const canonical = `sbx_${base58(Buffer.from(SPELLING_UUID.replace(/-/g, ''), 'hex'))}`
    const api = fakeApi(() => undefined)
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config?: { params?: Record<string, unknown> }) => {
      api.batches.push(config?.params ?? {})
      return { data: { sandboxes: [detail(canonical, 'deleting')] }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    try {
      const outcome = await h.wait(spelling, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 1_500, reader: api.instance }).catch((error: unknown) => error)
      expect(outcome).toBeInstanceOf(RequestTimeoutError)
      expect(api.batches.length).toBeGreaterThanOrEqual(1)
    } finally {
      await h.detach()
    }
  })

  it.each([['victim', false], [SPELLING_UUID, true]] as const)('leaves an omitted %s unknown beside an unrequested item only when the SDK cannot decode it', async (requested, concludedMissing) => {
    // The answer omits the requested id and carries a well-formed item no
    // request named. Beside a requested id the SDK cannot decode, the item may
    // be its answer, so the id is not concluded missing; when the requested id
    // decodes, the item is another sandbox and the omitted id is missing.
    const api = fakeApi(() => undefined)
    ;(api.instance.get as jest.Mock).mockImplementation(async (_url: string, config?: { params?: Record<string, unknown> }) => {
      api.batches.push(config?.params ?? {})
      return { data: { sandboxes: [detail('11111111-2222-4333-8444-555555555555', 'deleting')] }, headers: {} }
    })
    const h = hub(api, [], {}, { enabled: false })
    try {
      const outcome = await h.wait(requested, targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['error'])), { timeout: 1_500, reader: api.instance }).catch((error: unknown) => error)
      expect(outcome).toBeInstanceOf(concludedMissing ? NotFoundError : RequestTimeoutError)
    } finally {
      await h.detach()
    }
  })

  it('applies an equal-version correction while a re-subscribe snapshot is pending', async () => {
    // failed@7 is held and its confirming read refutes it (booting); a
    // re-subscribe is then pending when running@7 arrives: the correction is
    // applied at once, with no further read.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 7 })
      await until(() => api.singleReads.length === 1)
      const sock = [...(h as unknown as { sockets: Map<string, unknown> }).sockets.values()][0]
      ;(h as unknown as { enqueueSubscribeIds: (s: unknown, ids: string[]) => void }).enqueueSubscribeIds(sock, ['abc-regiona'])
      await until(() => ws.subscribed().length === 2)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 7 })
      await expect(Promise.race([waiting, new Promise((r) => setTimeout(() => r('PENDING'), 500))])).resolves.toMatchObject({ state: 'started' })
      expect(api.singleReads).toHaveLength(1)
    } finally {
      await h.detach()
    }
  })

  it.each([0, 0.5])('renews a held read after its round\'s lengthening, the first renewal included (random %d)', async (draw) => {
    // A held batched read returns at its 30 s hold, past the next round's due
    // time: the next round waits the round's lengthening, (spread - 1) x the
    // interval, from when the answer arrived, the first renewal included (its
    // answer is the first status seen, a change), so clients refused together
    // do not renew their held reads in step. On fake timers, with the round's
    // draw fixed.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const random = jest.spyOn(Math, 'random').mockReturnValue(draw)
    const spread = 1 + draw * 0.2
    const api = fakeApi(() => 'booting')
    const answer = (api.instance.get as jest.Mock).getMockImplementation()!
    const sentAt: number[] = []
    const answeredAt: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      sentAt.push(Date.now())
      await new Promise((r) => setTimeout(r, 30_000))
      answeredAt.push(Date.now())
      return answer(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    try {
      h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(95_000)
      expect(sentAt.length).toBeGreaterThanOrEqual(3)
      // The first answer is a change (the first status seen): the interval is
      // the minimum 1 s, and the second round waits (spread - 1) x 1 s after
      // it. The second changed nothing: the interval has grown to 2 s, and the
      // third round waits (spread - 1) x 2 s after it.
      expect(sentAt[1]! - answeredAt[0]!).toBeCloseTo((spread - 1) * 1_000, 0)
      expect(sentAt[2]! - answeredAt[1]!).toBeCloseTo((spread - 1) * 2_000, 0)
    } finally {
      await h.detach()
      random.mockRestore()
      jest.useRealTimers()
    }
  })

  it.each([500, 502, 504])('counts a retry hint on a slow transient failure (%d) from its arrival', async (status) => {
    // A batched read fails after 1.2 s with a transient status and a 1 s retry
    // hint: the next round goes out at least 1 s after that answer arrived,
    // not 1 s after the failed request was sent. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'running')
    const answer = (api.instance.get as jest.Mock).getMockImplementation()!
    const sentAt: number[] = []
    const failedAt: number[] = []
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { daytona?: { onSend?: () => void } }) => {
      config.daytona?.onSend?.()
      sentAt.push(Date.now())
      if (sentAt.length === 1) {
        await new Promise((r) => setTimeout(r, 1_200))
        failedAt.push(Date.now())
        throw createDaytonaError('gateway', status, undefined, 'DAYTONA_API', { retryAfterMs: 1_000 })
      }
      return answer(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    let outcome: string | undefined
    try {
      void h.wait('abc-regiona', started(), { timeout: 30_000, reader: api.instance }).then((result) => { outcome = result.state }, (error: unknown) => { outcome = String(error) })
      await jest.advanceTimersByTimeAsync(5_000)
      expect(outcome).toBe('started')
      expect(sentAt).toHaveLength(2)
      expect(sentAt[1]! - failedAt[0]!).toBeGreaterThanOrEqual(1_000)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it("gathers a new batch's first read, but not past half its earliest budget", async () => {
    // Final checks whose one reads fall due a few ms apart share a new
    // batch's first read; one with only a few ms left is read before its
    // budget runs out. On fake timers, so a slow runner cannot spend the
    // short budget.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'running')
    const sent: Array<{ at: number; ids: string[] }> = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      if (url === '/sandboxes/batch-wait') sent.push({ at: Date.now(), ids: String(config?.params?.['ids']).split(',') })
      return original(url, config)
    })
    const h = hub(api, [], {}, { enabled: false })
    type Internals = {
      registerWaiter: (id: string, predicate: unknown, deadline: number | undefined, observe: undefined, options: { reader: AxiosInstance }) => { promise: Promise<unknown> }
      readWaiter: (waiter: unknown, once: boolean) => void
    }
    const inner = h as unknown as Internals
    const finalCheckRead = (id: string, budgetMs: number): Promise<unknown> => {
      const waiter = inner.registerWaiter(id, started(), Date.now() + budgetMs, undefined, { reader: api.instance })
      inner.readWaiter(waiter, true)
      return waiter.promise
    }
    const outcome = (promise: Promise<unknown>): { value?: string } => {
      const box: { value?: string } = {}
      void promise.then(() => { box.value = 'resolved' }, (error: unknown) => { box.value = String(error) })
      return box
    }
    try {
      const reads: Array<{ value?: string }> = []
      for (let index = 0; index < 5; index++) {
        reads.push(outcome(finalCheckRead(`s${index}-regiona`, 10_000)))
        await jest.advanceTimersByTimeAsync(2)
      }
      await jest.advanceTimersByTimeAsync(1_000)
      expect(reads.map((read) => read.value)).toEqual(Array(5).fill('resolved'))
      expect(sent).toHaveLength(1)
      expect(sent[0]!.ids).toHaveLength(5)
      sent.length = 0
      const began = Date.now()
      const short = outcome(finalCheckRead('short-regiona', 8))
      await jest.advanceTimersByTimeAsync(1_000)
      expect(short.value).toBe('resolved')
      expect(sent[0]!.at - began).toBeLessThan(8)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it.each(['before the handshake answer', 'after the socket opened'] as const)('keeps waiting when the server resets the connection %s', async (when) => {
    // A reset connection reaches the hub as a failed connect or a dropped
    // socket: no error escapes, and the hub tries again.
    const { createHash } = await import('node:crypto')
    let upgrades = 0
    const server = createServer((_req, res) => res.writeHead(404).end())
    server.on('upgrade', (req, socket) => {
      socket.on('error', () => undefined)
      upgrades += 1
      if (when === 'before the handshake answer') {
        ;(socket as unknown as { resetAndDestroy: () => void }).resetAndDestroy()
        return
      }
      // Accept the WebSocket handshake, then reset the open connection.
      const accept = createHash('sha1').update(`${String(req.headers['sec-websocket-key'])}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest('base64')
      const protocol = String(req.headers['sec-websocket-protocol'] ?? '').split(',')[0]!.trim()
      socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\nSec-WebSocket-Protocol: ${protocol}\r\n\r\n`)
      setTimeout(() => (socket as unknown as { resetAndDestroy: () => void }).resetAndDestroy(), 20)
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
    const api = fakeApi(() => 'booting')
    const h = new WaitHub(url, 'key', { enabled: true, reconcileIntervalMs: 0 }, defaultWsFactory, api.instance, { subscribeFlushMs: 5, staleSweepTickMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance }).catch((error: unknown) => error)
    try {
      await until(() => upgrades >= 2, 8_000)
    } finally {
      await h.detach()
      await waiting
      server.closeAllConnections()
      await new Promise((resolve) => server.close(resolve))
    }
  }, 15_000)

  it.each(['plain', 'batched'] as const)('gives a wait that joins after the shared %s read its metadata', async (readKind) => {
    // Wait A's confirming read of failed@1 refuted it (booting, with metadata
    // the handles do not have yet); wait B on another handle registers after
    // that read and the report repeats: B's handle takes the shared read.
    const api = fakeApi(() => 'booting')
    const withMetadata = (dto: SandboxDto): SandboxDto => ({ ...dto, name: 'from read', cpu: 4 } as SandboxDto)
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: unknown) => {
      const response = (await original(url, config)) as { data: { sandboxes?: SandboxDto[] } & SandboxDto; headers: unknown }
      if (response.data.sandboxes !== undefined) return { ...response, data: { sandboxes: response.data.sandboxes.map(withMetadata) } }
      return { ...response, data: withMetadata(response.data) }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const { createSandbox } = await import('./helpers/sandbox')
    const ids = readKind === 'plain' ? ['abc-regiona'] : ['abc-regiona', 'def-regiona']
    const reads = (): number => api.singleReads.length + api.batches.length
    try {
      const first = ids.map((id) => createSandbox(detail(id, 'booting'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h).wait({ timeoutSeconds: 0 }))
      await until(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= ids.length)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      await until(() => reads() === 1)
      await new Promise((r) => setTimeout(r, 50))
      const other = createSandbox(detail('abc-regiona', 'booting'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
      const late = other.wait({ timeoutSeconds: 0 })
      await new Promise((r) => setTimeout(r, 50))
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      await until(() => other.name === 'from read', 2_000)
      expect(other.cpu).toBe(4)
      expect(reads()).toBe(1)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'running', version: 2 })
      await Promise.all([...first, late])
    } finally {
      await h.detach()
    }
  })

  it.each([['minimum', 0, 1], ['maximum', 1, 1.2]] as const)('only ever lengthens a refuted report back-off (draw at its %s)', async (_name, draw, factor) => {
    // The re-reads of a refuted report wait 2, 4, 8, 16 s, then every 30 s,
    // each lengthened by a random 0-20% and never shortened. A gap between
    // two reads is that step plus the 20 ms collection window.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const random = jest.spyOn(Math, 'random').mockReturnValue(draw)
    const api = fakeApi(() => 'booting')
    const readAt: number[] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: unknown) => {
      if (url !== '/sandboxes/batch-wait') readAt.push(Date.now())
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, clientPingAfterMs: 0 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      waiting.catch(() => undefined)
      for (let step = 0; step < 50 && ws.subscribed().length === 0; step++) await jest.advanceTimersByTimeAsync(10)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      for (let step = 0; step < 200 && readAt.length < 7; step++) await jest.advanceTimersByTimeAsync(1_000)
      const gaps = readAt.slice(1, 7).map((at, index) => at - readAt[index]! - CONFIRM_RULES.windowMs)
      const steps = [2_000, 4_000, 8_000, 16_000, 30_000, 30_000]
      expect(gaps).toEqual(steps.map((ms) => Math.round(ms * factor)))
      for (const [index, gap] of gaps.entries()) expect(gap).toBeGreaterThanOrEqual(steps[index]!)
    } finally {
      await h.detach()
      random.mockRestore()
      jest.useRealTimers()
    }
  })

  it('treats a frame version_rule drops as no report', async () => {
    // failed@2 is refuted by its read (booting). Older frames with other
    // statuses (lost@1, booting@1) are dropped by version_rule: they trigger
    // no read and leave the back-off as it is (the next re-read is still due
    // on schedule).
    const random = jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    const readAt: number[] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: unknown) => {
      if (url !== '/sandboxes/batch-wait') readAt.push(Date.now())
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, confirmRereadMs: [200, 400, 800, 1_600], confirmRereadMaxMs: 3_000 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      waiting.catch(() => undefined)
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
      await until(() => readAt.length === 1)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'lost', version: 1 })
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'booting', version: 1 })
      await new Promise((r) => setTimeout(r, 50))
      expect(readAt).toHaveLength(1)
      const sock = [...(h as unknown as { sockets: Map<string, { confirms: Map<string, unknown> }> }).sockets.values()][0]!
      expect(sock.confirms.has('abc-regiona')).toBe(true)
      await until(() => readAt.length === 2, 3_000)
      expect(readAt[1]! - readAt[0]!).toBeGreaterThanOrEqual(200)
    } finally {
      random.mockRestore()
      await h.detach()
    }
  })

  it('falls back for the socket whose mint answered a permanent 404 only, and never mints it again', async () => {
    // The mint for regiona answers 404: only regiona's waits are read in
    // batches, and that socket is never minted again, even past the socket
    // retry; a wait on regionb still rides its socket.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'running')
    const mints = new Map<string, number>()
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string) => {
      const region = url.split('/').at(-2)!
      mints.set(region, (mints.get(region) ?? 0) + 1)
      if (region === 'regiona') throw new NotFoundError('no events', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    const wsB = new FakeWebSocket()
    const h = hub(api, [wsB])
    try {
      const onA = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      await jest.advanceTimersByTimeAsync(50)
      await expect(onA).resolves.toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
      const onB = h.wait('def-regionb', started(), { timeout: 10_000, reader: api.instance })
      await jest.advanceTimersByTimeAsync(50)
      expect(wsB.subscribed()).toEqual([['def-regionb']])
      wsB.inject({ type: 'snapshot', id: 'def-regionb', status: 'running', version: 1 })
      await expect(onB).resolves.toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
      // Past the socket retry (60-72 s), regiona is still not minted again.
      const again = h.wait('ghi-regiona', started(), { timeout: 100_000, reader: api.instance })
      await jest.advanceTimersByTimeAsync(80_000)
      await expect(again).resolves.toMatchObject({ state: 'started' })
      expect(Object.fromEntries(mints)).toEqual({ regiona: 1, regionb: 1 })
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it.each([['inside the collection window', 5], ['after the request went out', 80]] as const)('lets a long wait that joins a short wait\'s confirming read %s keep its own budget', async (_name, joinAfterMs) => {
    // Wait A (300 ms) starts the confirming read of failed@2; wait B (10 s)
    // joins it, inside the collection window (the request is bounded by B's
    // budget) or after the request went out with A's (a request cut short by
    // a bound B did not set is no read for B: B reads again). B never takes
    // the report from A's budget.
    const api = fakeApi(() => 'booting')
    const timeouts: (number | undefined)[] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config: { timeout?: number }) => {
      if (url === '/sandboxes/batch-wait') return original(url, config)
      timeouts.push(config.timeout)
      if (timeouts.length === 1) {
        // Slow: still booting after 1 s, unless the bound cuts it first.
        const cut = config.timeout !== undefined && config.timeout < 1_000
        await new Promise((r) => setTimeout(r, cut ? config.timeout : 1_000))
        if (cut) throw new ClientTimeoutError()
      }
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    // On fake timers: the reads, A's budget and the second read's timing are
    // exact whatever the runner's load.
    useVirtualTime()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const first = h.wait('abc-regiona', started(), { timeout: 300, reader: api.instance })
      let firstError: unknown
      void first.then(() => { firstError = 'resolved' }, (error: unknown) => { firstError = error })
      await advanceUntil(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(10)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 2 })
      await jest.advanceTimersByTimeAsync(joinAfterMs)
      let secondDone = false
      const second = h.wait('abc-regiona', started(), { timeout: 10_000, reader: api.instance })
      const secondOutcome = second.then((o) => o.state, (error: unknown) => error)
      void secondOutcome.then(() => { secondDone = true })
      // A ends on the report with its own budget (300 ms), whatever B's read.
      await advanceUntil(() => firstError !== undefined, 1_000)
      expect(Date.now()).toBe(300)
      expect(firstError).toBeInstanceOf(SandboxTerminalStateError)
      await advanceUntil(() => timeouts.length >= (joinAfterMs < 20 ? 1 : 2), 1_000)
      await jest.advanceTimersByTimeAsync(1_100)
      expect(secondDone).toBe(false)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 3 })
      await jest.advanceTimersByTimeAsync(0)
      expect(await secondOutcome).toBe('started')
    } finally {
      await h.detach()
    }
  })

  it('leaves no confirm window behind when the socket is rekeyed during the collection window', async () => {
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      waiting.catch(() => undefined)
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 1 })
      await new Promise((r) => setTimeout(r, 5))
      // The socket learns its destination while the confirming read waits in
      // its window.
      h.learn('abc-regiona', 'endpoint-x')
      await until(() => api.singleReads.length === 1)
      await new Promise((r) => setTimeout(r, 30))
      const windows = (h as unknown as { confirmWindows: Map<unknown, Map<string, unknown>> }).confirmWindows
      expect([...windows.values()].flatMap((byKey) => [...byKey.keys()])).toEqual([])
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
      await expect(waiting).resolves.toMatchObject({ state: 'started' })
    } finally {
      await h.detach()
    }
  })

  it.each(['window', 'request'] as const)('ends a confirming read when the hub closes during its %s', async (phase) => {
    // A close while the read waits in its collection window, or while its
    // request is on the wire: the request is aborted (or never sent), and the
    // wait ends with the closed-client error.
    const api = fakeApi(() => 'booting')
    const signals: AbortSignal[] = []
    ;(api.instance.get as jest.Mock).mockImplementation((_url: string, config: { signal?: AbortSignal }) => {
      if (config.signal !== undefined) signals.push(config.signal)
      return new Promise((_resolve, reject) => {
        config.signal?.addEventListener('abort', () => reject(new ClientClosedError()), { once: true })
      })
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
    waiting.catch(() => undefined)
    await until(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'failed', version: 1 })
    if (phase === 'request') await until(() => signals.length === 1)
    else await new Promise((r) => setTimeout(r, 5))
    await h.detach()
    await expect(waiting).rejects.toBeInstanceOf(ClientClosedError)
    await new Promise((r) => setTimeout(r, 40))
    expect(signals.every((signal) => signal.aborted)).toBe(true)
    expect(signals).toHaveLength(phase === 'request' ? 1 : 0)
  })

  it('retries a not-found from a learned endpoint by region for an untagged id routed by its hint', async () => {
    // An untagged id is routed by its region hint to the endpoint that region
    // learned; that endpoint answers NOT_FOUND (was_known=true): the client
    // forgets it and subscribes once more on the region's socket, instead of
    // concluding the sandbox is gone.
    const id = '0b8e4a8e5d0c4c8a9f3e2d1c0b9a8e70'
    const api = fakeApi(() => 'running')
    const learnedSocket = new FakeWebSocket()
    const regionSocket = new FakeWebSocket()
    const h = hub(api, [learnedSocket, regionSocket])
    try {
      h.learn(id, 'learned-endpoint', 'regiona')
      const waiting = h.wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance, regionHint: 'regiona' })
      let settled: unknown = 'pending'
      waiting.then((value) => { settled = value }, (error: unknown) => { settled = error })
      await until(() => learnedSocket.subscribed().length === 1)
      learnedSocket.inject({ type: 'error', id, code: 'NOT_FOUND', was_known: true })
      await until(() => regionSocket.subscribed().flat().includes(id))
      expect(settled).toBe('pending')
      // One socket per route: the learned one, then the region's.
      expect(api.mints).toBe(2)
      regionSocket.inject({ type: 'snapshot', id, status: 'deleted', version: 2 })
      await expect(waiting).resolves.toMatchObject({ state: 'destroyed' })
    } finally {
      await h.detach()
    }
  })

  it('keys a tagged id by its tag, whatever region the sandbox reports', async () => {
    // A sandbox's reported region can differ from its id's tag: the hint it
    // passes never moves the subscription off the tag's stream.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance, regionHint: 'regionm' })
      waiting.catch(() => undefined)
      await until(() => ws.subscribed().flat().includes('abc-regiona'))
      const tickets = (api.instance.post as jest.Mock).mock.calls.map(([url]: [string]) => url).filter((url) => url.endsWith('/ticket'))
      expect(tickets).toEqual(['/events/regiona/ticket'])
    } finally {
      await h.detach()
    }
  })

  it.each(['braced', 'urn'] as const)('reads %s UUID spellings in shared batches, as ids with no region tag', async (spelling) => {
    // A braced or URN UUID carries no region tag (its hyphens are the UUID's):
    // 500 such waits in one region share batches of up to 200, instead of
    // each reading alone under a bogus region taken from its hyphens.
    const spell = (index: number): string => {
      const uuid = `0b8e4a8e-${(index + 1).toString(16).padStart(4, '0')}-4c8a-9f3e-2d1c0b9a8e70`
      return spelling === 'braced' ? `{${uuid}}` : `urn:uuid:${uuid}`
    }
    expect(regionOf(spell(0))).toBe('_')
    const api = fakeApi(() => 'running')
    const h = hub(api, [], {}, { enabled: false })
    try {
      await Promise.all(Array.from({ length: 500 }, (_, index) => h.wait(spell(index), started(), { timeout: 30_000, reader: api.instance, regionHint: 'regiona' })))
      expect(api.batches).toHaveLength(3)
    } finally {
      await h.detach()
    }
  })

  it.each([[1, 256, 0], [2, 3, 0], [1, 8, 30]] as const)('counts sandboxes, not spellings, in a confirming read (%d sandboxes, %d spellings each, %d ms apart)', async (sandboxes, spellings, gapMs) => {
    // Waits on several case spellings of each sandbox see one terminal report
    // per spelling: the confirming read carries each sandbox once (a lone one
    // as a plain read), and its answer reaches every spelling. The reports
    // after the first arrive after its collection window (and its read)
    // ended: they share the stored read of the sandbox's report, whatever the
    // spelling, instead of starting reads of their own. The back-off re-read
    // (2 s after the read) is out of the test's reach, so a slow runner's
    // delivery cannot turn it into a second read.
    const spell = (sandbox: number, index: number): string =>
      [...`${'abcdef'.repeat(5)}a${sandbox}`].map((c, i) => (i < 8 && index & (1 << i) ? c.toUpperCase() : c)).join('')
    const ids = Array.from({ length: sandboxes }, (_, sandbox) => Array.from({ length: spellings }, (_, index) => spell(sandbox, index))).flat()
    expect(new Set(ids).size).toBe(ids.length)
    expect(new Set(ids.map(sandboxIdentity)).size).toBe(sandboxes)
    const api = fakeApi(() => 'booting')
    const asked: string[][] = []
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      asked.push(url === '/sandboxes/batch-wait' ? String(config?.params?.['ids']).split(',') : [url.split('/').pop()!])
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, confirmRereadMs: [3_600_000], confirmRereadMaxMs: 3_600_000 })
    type Sock = { refuted: Map<string, unknown>; confirms: Map<string, { judged: Set<unknown>; reads: number }> }
    const sock = (): Sock => [...(h as unknown as { sockets: Map<string, Sock> }).sockets.values()][0]!
    try {
      for (const id of ids) h.wait(id, started(), { timeout: 0, reader: api.instance }).catch(() => undefined)
      await until(() => ws.subscribed().flat().length >= ids.length)
      ws.inject({ type: 'event', id: ids[0]!, status: 'failed', version: 1 })
      await until(() => sock().refuted.size === 1)
      // With a gap, each report arrives longer than a collection window after
      // the one before (frames handled slowly): still one read in all.
      for (const id of ids.slice(1)) {
        if (gapMs > 0) await new Promise((r) => setTimeout(r, gapMs))
        ws.inject({ type: 'event', id, status: 'failed', version: 1 })
      }
      await until(() => sock().refuted.size === sandboxes)
      await until(() => [...sock().confirms.values()].reduce((sum, confirm) => sum + confirm.judged.size, 0) === ids.length)
      // One read for the first report; one more for the other sandboxes'
      // first reports (none for a sandbox whose report was already read).
      expect(asked.flat()).toHaveLength(sandboxes)
      for (const names of asked) expect(new Set(names.map(sandboxIdentity)).size).toBe(names.length)
      expect([...sock().confirms.values()].map((confirm) => confirm.reads)).toEqual(Array(sandboxes).fill(1))
    } finally {
      await h.detach()
    }
  })

  it.each(['hub', 'wait', 'delete'] as const)('does not decide a wait registering on a refuted held target (%s)', async (kind) => {
    // An unbounded wait for started sees deleted@9; its confirming read shows
    // booting, which refutes the report, and the socket keeps deleted@9
    // held. A later wait for destroyed (the hub's, a public wait() or
    // delete()) registers on that held state: a repeat of a refuted report
    // decides nothing, not even for a wait whose target it is. It judges the
    // stored read (booting) and keeps waiting, with no new read.
    const api = fakeApi(() => 'booting')
    const deletes: string[] = []
    ;(api.instance as unknown as { delete: jest.Mock }).delete = jest.fn(async (url: string) => {
      deletes.push(url)
      return { data: {}, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    const settled: string[] = []
    const track = (name: string, promise: Promise<unknown>): void => {
      void promise.then(() => settled.push(name), () => settled.push(name))
    }
    try {
      track('first', h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance }))
      await until(() => ws.subscribed().flat().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'deleted', version: 9 })
      const sock = [...(h as unknown as { sockets: Map<string, { refuted: Map<string, unknown> }> }).sockets.values()][0]!
      await until(() => sock.refuted.size === 1)
      expect(api.singleReads).toEqual(['abc-regiona'])
      const other = makeSandbox(detail('abc-regiona', 'booting'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
      if (kind === 'hub') track('second', h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance }))
      else if (kind === 'wait') track('second', other.wait({ until: 'destroyed', timeoutSeconds: 0 }))
      else {
        track('second', other.delete({ timeoutSeconds: 0 }))
        await until(() => deletes.length === 1)
      }
      for (let pass = 0; pass < 50; pass++) await new Promise((r) => setImmediate(r))
      expect(settled).toEqual([])
      expect(other.state).not.toBe('destroyed')
      expect(api.singleReads).toEqual(['abc-regiona'])
    } finally {
      await h.detach()
    }
  })

  it.each(['refutes', 'fails'] as const)('keeps the re-reads of a refuted report for a wait whose target it is after the refuting wait leaves (%s)', async (reread) => {
    // Wait A (for started) sees deleted@1, and its read shows booting, which
    // refutes the report. Wait B (for destroyed, no deadline) registers on the
    // held report and is not decided by it. A leaves. The next re-read still
    // shows booting (or fails); the platform then commits the report, which
    // sends no frame. B depends on the re-reads: the one after shows deleted
    // and ends it. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    let committed = false
    let failing = false
    const api = fakeApi(() => (committed ? 'deleted' : 'booting'))
    const answer = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: unknown) => {
      if (failing && url !== '/sandboxes/batch-wait') {
        api.singleReads.push(url.split('/').pop() ?? '')
        throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' })
      }
      return answer(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, clientPingAfterMs: 1_000_000 })
    const settled: string[] = []
    try {
      const first = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroyed', 'error'])), { timeout: 0, reader: api.instance })
      first.catch(() => undefined)
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'deleted', version: 1 })
      await jest.advanceTimersByTimeAsync(100)
      expect(api.singleReads).toEqual(['abc-regiona'])
      void h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance })
        .then((outcome) => { settled.push(outcome.state) }, (error: unknown) => { settled.push(String(error)) })
      await jest.advanceTimersByTimeAsync(100)
      expect(settled).toEqual([])
      // A leaves.
      const waiters = (h as unknown as { waiters: Map<string, Array<{ predicate: { states: Set<string> } }>> }).waiters
      const leaving = waiters.get('abc-regiona')!.find((w) => w.predicate.states.has('started'))!
      ;(h as unknown as { failWaiter: (w: unknown, e: Error) => void }).failWaiter(leaving, new Error('left'))
      failing = reread === 'fails'
      // The 2-2.4 s re-read: booting again, or a failure.
      await jest.advanceTimersByTimeAsync(3_000)
      expect(api.singleReads).toHaveLength(2)
      expect(settled).toEqual([])
      failing = false
      committed = true
      // The 4-4.8 s re-read shows the committed report.
      await jest.advanceTimersByTimeAsync(6_000)
      expect(settled).toEqual(['destroyed'])
      expect(api.singleReads).toHaveLength(3)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('stops the re-reads of a refuted report when only waits it does not concern remain', async () => {
    // Wait A (for started) sees deleted@1, and its read shows booting, which
    // refutes the report. Wait B (for destroyed) registers on the held report
    // and keeps the re-reads going; a third wait, for stopped, is one the
    // report neither ends nor fails. A leaves, the 2 s re-read refutes the
    // report again, and B leaves during the 4 s back-off: the stream decides
    // the remaining wait, so no re-read is made for it. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0, clientPingAfterMs: 1_000_000 })
    let unconcernedSettled = false
    try {
      const first = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroyed', 'error'])), { timeout: 0, reader: api.instance })
      first.catch(() => undefined)
      void h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance })
        .then(() => { unconcernedSettled = true }, () => { unconcernedSettled = true })
      await jest.advanceTimersByTimeAsync(100)
      expect(ws.subscribed()).toHaveLength(1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'deleted', version: 1 })
      await jest.advanceTimersByTimeAsync(100)
      expect(api.singleReads).toEqual(['abc-regiona'])
      const later = h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance })
      later.catch(() => undefined)
      await jest.advanceTimersByTimeAsync(100)
      const waiters = (h as unknown as { waiters: Map<string, Array<{ predicate: { states: Set<string> } }>> }).waiters
      const leave = (target: string): void => {
        const leaving = waiters.get('abc-regiona')!.find((w) => w.predicate.states.has(target))!
        ;(h as unknown as { failWaiter: (w: unknown, e: Error) => void }).failWaiter(leaving, new Error('left'))
      }
      leave('started')
      // The 2-2.4 s re-read refutes the report again.
      await jest.advanceTimersByTimeAsync(3_000)
      expect(api.singleReads).toHaveLength(2)
      leave('destroyed')
      await jest.advanceTimersByTimeAsync(120_000)
      expect(api.singleReads).toHaveLength(2)
      expect(unconcernedSettled).toBe(false)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('restarts the stopped re-reads of a refuted report for a late wait the report would fail', async () => {
    // Wait A (for started) sees deleting@1, and its read shows booting, which
    // refutes the report. A delete's wait (for destroyed) holds the id: the
    // report is neither its target nor a terminal state of it. A leaves, and
    // the re-reads stop. A later unbounded wait for started joins on the held
    // repeat: the stored read refutes the report for it, and the report would
    // fail it, so the re-reads go on; the platform then commits deleting with
    // no new frame, and the next re-read raises it. On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    let committed = false
    const api = fakeApi(() => (committed ? 'deleting' : 'booting'))
    const ws = new FakeWebSocket()
    // The server keeps reporting deleting@1 (every re-subscribe).
    answerOnSend(ws, () => 'deleting', 1)
    const h = hub(api, [ws], { finalCheckReserveMs: 0, clientPingAfterMs: 1_000_000 })
    const started = (): ReturnType<typeof targetPredicate> => targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['error', 'destroying', 'destroyed']))
    let deleteSettled = false
    try {
      const first = h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance })
      first.catch(() => undefined)
      void h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance })
        .then(() => { deleteSettled = true }, () => { deleteSettled = true })
      await jest.advanceTimersByTimeAsync(200)
      expect(api.singleReads).toEqual(['abc-regiona'])
      const waiters = (h as unknown as { waiters: Map<string, Array<{ predicate: { states: Set<string> } }>> }).waiters
      const leaving = waiters.get('abc-regiona')!.find((w) => w.predicate.states.has('started'))!
      ;(h as unknown as { failWaiter: (w: unknown, e: Error) => void }).failWaiter(leaving, new Error('left'))
      // The 2 s back-off ends with no wait the report concerns: no read.
      await jest.advanceTimersByTimeAsync(30_000)
      expect(api.singleReads).toEqual(['abc-regiona'])
      let outcome: unknown
      h.wait('abc-regiona', started(), { timeout: 0, reader: api.instance }).then((value) => { outcome = value }, (error: unknown) => { outcome = error })
      await jest.advanceTimersByTimeAsync(100)
      expect(outcome).toBeUndefined()
      committed = true
      // The re-reads go on for it: the next one shows the commit.
      await jest.advanceTimersByTimeAsync(5_000)
      expect(outcome).toBeInstanceOf(SandboxTerminalStateError)
      expect(outcome).toMatchObject({ state: 'destroying', rawState: 'deleting' })
      expect(api.singleReads).toHaveLength(2)
      expect(deleteSettled).toBe(false)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('starts the re-reads of a report the stored read refutes for a late wait', async () => {
    // Wait A (for started; stopped fails it) sees stopped@1, and its read
    // shows running, which ends A: no wait found the report refuted, so no
    // re-read follows. A wait that stopped does not concern holds the id. A
    // later unbounded wait for paused (started and stopped fail it) joins on
    // the held stopped@1: the stored read (running) refutes the report for
    // it, so the report is now refuted and its re-reads start; the platform
    // then commits stopped with no new frame, and the next re-read raises it.
    // On fake timers.
    jest.useFakeTimers({ now: 0, doNotFake: ['queueMicrotask', 'nextTick', 'setImmediate'] })
    let committed = false
    const api = fakeApi(() => (committed ? 'stopped' : 'running'))
    const ws = new FakeWebSocket()
    // The server keeps reporting stopped@1 (every re-subscribe).
    answerOnSend(ws, () => 'stopped', 1)
    const h = hub(api, [ws], { finalCheckReserveMs: 0, clientPingAfterMs: 1_000_000 })
    let holdingSettled = false
    try {
      let first: unknown
      h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['stopped', 'error'])), { timeout: 0, reader: api.instance })
        .then((value) => { first = value }, (error: unknown) => { first = error })
      void h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance })
        .then(() => { holdingSettled = true }, () => { holdingSettled = true })
      await jest.advanceTimersByTimeAsync(200)
      expect(api.singleReads).toEqual(['abc-regiona'])
      expect(first).toMatchObject({ state: 'started' })
      let outcome: unknown
      h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['paused']), new Set<SandboxState>(['started', 'stopped', 'error'])), { timeout: 0, reader: api.instance })
        .then((value) => { outcome = value }, (error: unknown) => { outcome = error })
      await jest.advanceTimersByTimeAsync(100)
      expect(outcome).toBeUndefined()
      committed = true
      await jest.advanceTimersByTimeAsync(5_000)
      expect(outcome).toBeInstanceOf(SandboxTerminalStateError)
      expect(outcome).toMatchObject({ state: 'stopped', rawState: 'stopped' })
      expect(api.singleReads).toHaveLength(2)
      expect(holdingSettled).toBe(false)
    } finally {
      await h.detach()
      jest.useRealTimers()
    }
  })

  it('does not decide a new wait on a refuted held target a rekey moved to another socket', async () => {
    // As above, but before the later wait registers its region learns an
    // endpoint whose socket already exists (another region's): the region's
    // socket merges into it, keeping its held states. The move drops the
    // refutation (confirmations are per socket), so it must not carry the
    // refuted deleted@9 either: the later wait for destroyed, registered in
    // the same step as the merge, is not decided by it, and no read is made.
    const api = fakeApi(() => 'booting')
    const wsA = new FakeWebSocket()
    const wsE = new FakeWebSocket()
    const h = hub(api, [wsA, wsE], { finalCheckReserveMs: 0 })
    const settled: string[] = []
    const track = (name: string, promise: Promise<unknown>): void => {
      void promise.then(() => settled.push(name), () => settled.push(name))
    }
    try {
      track('first', h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroyed', 'error'])), { timeout: 0, reader: api.instance }))
      await until(() => wsA.subscribed().flat().length === 1)
      wsA.inject({ type: 'snapshot', id: 'abc-regiona', status: 'deleted', version: 9 })
      const sockets = (h as unknown as { sockets: Map<string, { refuted: Map<string, unknown> }> }).sockets
      await until(() => [...sockets.values()].some((sock) => sock.refuted.size === 1))
      expect(api.singleReads).toEqual(['abc-regiona'])
      // Another region's sandbox learns endpoint E: its socket exists.
      h.learn('x-regionb', 'E')
      track('other', h.wait('x-regionb', started(), { timeout: 0, reader: api.instance }))
      // Region a learns the same endpoint (its socket merges into E), and the
      // later wait registers in the same step.
      h.learn('abc-regiona', 'E')
      track('later', h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error'])), { timeout: 0, reader: api.instance }))
      for (let pass = 0; pass < 50; pass++) await new Promise((r) => setImmediate(r))
      expect(settled).toEqual([])
      expect(api.singleReads).toEqual(['abc-regiona'])
    } finally {
      await h.detach()
    }
  })

  it('keeps a confirmation when an older frame arrives under another spelling of the sandbox', async () => {
    // Waits on two spellings of one sandbox. failed@2 under the first starts
    // a confirming read; while it is on the wire, booting@1 arrives under the
    // second spelling, whose own version is older. Versions are kept per
    // spelling, but the report belongs to the sandbox: that older frame
    // neither stops the read nor starts another, and the read decides.
    const lower = `${'abcdef'.repeat(5)}a0`
    const upper = `A${lower.slice(1)}`
    const api = fakeApi(() => 'failed')
    let release!: () => void
    const released = new Promise<void>((resolve) => { release = resolve })
    let reads = 0
    const original = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      reads += 1
      await released
      return original(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const first = h.wait(lower, started(), { timeout: 0, reader: api.instance })
      const second = h.wait(upper, started(), { timeout: 0, reader: api.instance })
      second.catch(() => undefined)
      await until(() => ws.subscribed().flat().length >= 2)
      ws.inject({ type: 'event', id: lower, status: 'failed', version: 2 })
      await until(() => reads === 1)
      ws.inject({ type: 'event', id: upper, status: 'booting', version: 1 })
      release()
      let timer: ReturnType<typeof setTimeout> | undefined
      const outcome = await Promise.race([
        first.then(() => 'resolved', (error: unknown) => error),
        new Promise((r) => { timer = setTimeout(() => r('pending'), 2_000) }),
      ])
      clearTimeout(timer)
      expect(outcome).toBeInstanceOf(SandboxTerminalStateError)
      expect(reads).toBe(1)
    } finally {
      await h.detach()
    }
  })

  it('skips ids whose waits left while a subscribe waited for budget', async () => {
    // A re-subscribe of 400 ids waits for subscribe budget; meanwhile every
    // wait ends. When the budget allows, nothing is sent for them and no send
    // time is kept: the per-id maps stay empty.
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    const ids = Array.from({ length: 400 }, (_, index) => `queued${index}-regiona`)
    try {
      const waits = ids.map((id) => h.wait(id, started(), { timeout: 0, reader: api.instance }))
      await until(() => ws.subscribed().flat().length === ids.length)
      const sock = [...(h as unknown as { sockets: Map<string, { subscribeTokens: number; subscribeTokensAt: number; sentAt: Map<string, unknown>; lastSent: Map<string, unknown> }> }).sockets.values()][0]!
      sock.subscribeTokens = 0
      sock.subscribeTokensAt = Date.now()
      const resend = (h as unknown as { sendSubscribeIds: (sock: unknown, ids: readonly string[]) => Promise<void> }).sendSubscribeIds(sock, ids)
      for (const id of ids) ws.inject({ type: 'event', id, status: 'running', version: 2 })
      await Promise.all(waits)
      const framesBefore = ws.subscribed().length
      await resend
      expect(ws.subscribed()).toHaveLength(framesBefore)
      expect(sock.sentAt.size).toBe(0)
      expect(sock.lastSent.size).toBe(0)
    } finally {
      await h.detach()
    }
  })
})

describe('a confirming read on the wire', () => {
  it.each([200, 401, 404, 503] as const)('lets a newer target delivered meanwhile win over its answer (%d)', async (answer) => {
    // The wait's confirming read of failed@1 is on the wire; two repeats of
    // the report, then running@2, arrive meanwhile. The read then answers
    // (the report's state, a refusal, a not-found or a failure): the newer
    // target already delivered wins.
    useVirtualTime()
    const api = fakeApi(() => 'failed')
    let release: () => void = () => undefined
    const held = new Promise<void>((resolve) => { release = resolve })
    const plainGet = (api.instance.get as jest.Mock).getMockImplementation()!
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: unknown) => {
      if (url !== '/sandboxes/batch-wait') {
        await held
        if (answer !== 200) {
          api.singleReads.push(url)
          throw createDaytonaError('refused', answer, 'REFUSED', 'DAYTONA_API')
        }
      }
      return plainGet(url, config)
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      const waiting = h.wait('abc-regiona', started(), { timeout: 60_000, reader: api.instance })
      waiting.catch(() => undefined)
      await advanceUntil(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      // The confirming read (a plain read: the window holds only it) goes out.
      await advanceUntil(() => (api.instance.get as jest.Mock).mock.calls.length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'failed', version: 1 })
      ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(1)
      release()
      await jest.advanceTimersByTimeAsync(1)
      await expect(waiting).resolves.toMatchObject({ state: 'started' })
      expect(api.singleReads).toHaveLength(1)
      expect(api.batches).toEqual([])
    } finally {
      await h.detach()
    }
  })
})

describe('a stale learned destination', () => {
  it.each(['together', 'second after the move'] as const)('sends every NOT_FOUND of its region to the region socket (%s)', async (order) => {
    // Two waits of region a (for destroyed) and one of region b ride one
    // learned socket; the a sandboxes were seen (deleting). The learned
    // socket answers NOT_FOUND (was_known=false) for both a ids, the second
    // with the first or after the move, followed there by a deleted
    // snapshot. Both a ids re-subscribe on the region socket in one frame;
    // neither wait ends, nothing is read, and the region's own snapshots
    // decide them. The b wait stays on the learned socket.
    useVirtualTime()
    const api = fakeApi(() => 'deleting')
    const learnedWs = new FakeWebSocket()
    const regionalWs = new FakeWebSocket()
    const h = hub(api, [learnedWs, regionalWs])
    const ids = ['abc-regiona', 'def-regiona']
    try {
      h.learn(ids[0]!, 'shared')
      h.learn('ghi-regionb', 'shared')
      const destroyed = targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>(['error']))
      const settled: Array<string | undefined> = [undefined, undefined, undefined]
      const waits = [
        ...ids.map((id) => h.wait(id, destroyed, { timeout: 0, reader: api.instance })),
        h.wait('ghi-regionb', started(), { timeout: 0, reader: api.instance }),
      ]
      waits.forEach((w, index) => {
        w.then((outcome) => { settled[index] = outcome.state }, (error: unknown) => { settled[index] = String(error) })
      })
      await advanceUntil(() => learnedWs.subscribed().flat().length === 3)
      for (const id of ids) learnedWs.inject({ type: 'snapshot', id, status: 'deleting', version: 1 })
      learnedWs.inject({ type: 'snapshot', id: 'ghi-regionb', status: 'booting', version: 1 })
      await jest.advanceTimersByTimeAsync(0)
      learnedWs.inject({ type: 'error', id: ids[0], code: 'NOT_FOUND', was_known: false })
      if (order === 'together') learnedWs.inject({ type: 'error', id: ids[1], code: 'NOT_FOUND', was_known: false })
      await advanceUntil(() => regionalWs.subscribed().length > 0)
      if (order !== 'together') {
        learnedWs.inject({ type: 'error', id: ids[1], code: 'NOT_FOUND', was_known: false })
        learnedWs.inject({ type: 'snapshot', id: ids[1], status: 'deleted', version: 9 })
      }
      await jest.advanceTimersByTimeAsync(1_000)
      expect(regionalWs.subscribed().map((frame) => [...frame].sort())).toEqual([[...ids].sort()])
      expect(settled).toEqual([undefined, undefined, undefined])
      expect(api.singleReads).toEqual([])
      expect(api.batches).toEqual([])
      // The region's own snapshots decide them.
      for (const id of ids) regionalWs.inject({ type: 'snapshot', id, status: 'deleted', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      expect(settled.slice(0, 2)).toEqual(['destroyed', 'destroyed'])
      // And the learned socket still decides the b wait.
      learnedWs.inject({ type: 'event', id: 'ghi-regionb', status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      expect(settled[2]).toBe('started')
    } finally {
      await h.detach()
    }
  })
})

describe('the final check window', () => {
  it('counts an answer in its last fractional millisecond', async () => {
    // A 20.001 s wait (the jitter pinned); the final check re-subscribes and its window ends at a
    // fractional millisecond. The id's own answer arrives half a
    // millisecond before that end: it counts, so nothing is read.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0.123)
    const api = fakeApi(() => 'failed')
    const ws = new FakeWebSocket()
    const plainSend = ws.send.bind(ws)
    let subscribes = 0
    let windowEnd = 0
    let answerAt = 0
    ws.send = (data: string): void => {
      plainSend(data)
      const frame = JSON.parse(data) as { type?: string }
      if (frame.type !== 'subscribe') return
      subscribes += 1
      if (subscribes === 1) {
        setTimeout(() => ws.inject({ type: 'snapshot', id: 'fraction-regiona', status: 'booting', version: 1 }), 1)
        return
      }
      const sentAt = Date.now()
      windowEnd = sentAt + Math.min(10_000, (20_001 - sentAt) / 2)
      // Registered after the SDK arms its window timer: in that last
      // millisecond the SDK's timer fires first.
      void Promise.resolve().then(() => setTimeout(() => {
        answerAt = Date.now()
        ws.inject({ type: 'snapshot', id: 'fraction-regiona', status: 'booting', version: 2 })
      }, Math.floor(windowEnd - sentAt)))
    }
    const h = hub(api, [ws], { clientPingAfterMs: 1_000_000 })
    try {
      const result = h.wait('fraction-regiona', started(), { timeout: 20_001, reader: api.instance }).catch((error: unknown) => error)
      await jest.advanceTimersByTimeAsync(20_002)
      expect(windowEnd % 1).toBe(0.5)
      expect(windowEnd - answerAt).toBe(0.5)
      expect(await result).toBeInstanceOf(RequestTimeoutError)
      expect(api.singleReads).toEqual([])
      expect(api.batches).toEqual([])
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })
})

describe('a retry hint longer than the longest timer', () => {
  it.each([
    ['refused mint (429)', (): Error => new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 3_000_000_000 })],
    ['failed connect (503)', (): Error => new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API', retryAfterMs: 3_000_000_000 })],
  ] as const)('is waited out whole: %s', async (_name, refusal) => {
    // A 3,000,000,000 ms hint (about 34.7 days, over the 2,147,483,647 ms
    // timer maximum); every jitter drawn at 0. The next mint goes out when
    // the hint has passed, never after only one timer's worth.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const mints: number[] = []
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      mints.push(Date.now())
      if (mints.length === 1) throw refusal()
      return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
    })
    // The batched reads meanwhile stay on the wire.
    ;(api.instance.get as jest.Mock).mockImplementation(() => new Promise(() => undefined))
    const h = hub(api, [new FakeWebSocket()])
    try {
      void h.wait('huge-regiona', started(), { reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(2_147_483_648)
      expect(mints).toEqual([0])
      await jest.advanceTimersByTimeAsync(3_000_000_000 - 2_147_483_648 - 1)
      expect(mints).toEqual([0])
      await jest.advanceTimersByTimeAsync(1)
      expect(mints).toEqual([0, 3_000_000_000])
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('ends with the client: no loop and no timer is left', async () => {
    // A client closed while its socket sleeps through a 3,000,000,000 ms
    // mint hint: the sleep ends at once, its timer cleared, and the loop
    // stops; nothing waits out the hint.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    let mints = 0
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      mints += 1
      throw new RateLimitError('slow', { statusCode: 429, code: 'RATE_LIMITED', source: 'DAYTONA_API', retryAfterMs: 3_000_000_000 })
    })
    ;(api.instance.get as jest.Mock).mockImplementation(() => new Promise(() => undefined))
    const h = hub(api, [new FakeWebSocket()])
    const sockets = (h as unknown as { sockets: Map<string, { loopRunning: boolean }> }).sockets
    try {
      void h.wait('huge-regiona', started(), { reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(1_000)
      const sock = [...sockets.values()][0]!
      expect(sock.loopRunning).toBe(true)
      await h.detach()
      await jest.advanceTimersByTimeAsync(0)
      expect(sock.loopRunning).toBe(false)
      expect(jest.getTimerCount()).toBe(0)
      expect(mints).toBe(1)
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })
})

describe('an older snapshot answering a restart step', () => {
  it("replays the held target as of the step's subscribe", async () => {
    // The socket holds running@8. A restart-style step (confirmHeld) waits
    // for started: the held target confirms nothing, so it re-subscribes.
    // The snapshot answering that subscribe is older (booting@7): the socket
    // replays the newer state it holds as of that subscribe, which decides
    // the step with no read.
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { finalCheckReserveMs: 0 })
    try {
      void h.wait('abc-regiona', targetPredicate(new Set<SandboxState>(['stopped']), new Set<SandboxState>()), { timeout: 60_000, reader: api.instance }).catch(() => undefined)
      await advanceUntil(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'running', version: 8 })
      await jest.advanceTimersByTimeAsync(1_000)
      let state: string | undefined
      void h.wait('abc-regiona', started(), { timeout: 60_000, reader: api.instance, confirmHeld: true })
        .then((outcome) => { state = outcome.state }, () => undefined)
      await advanceUntil(() => ws.subscribed().length === 2)
      expect(state).toBeUndefined()
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 7 })
      await jest.advanceTimersByTimeAsync(0)
      expect(state).toBe('started')
      expect(api.singleReads).toEqual([])
      expect(api.batches).toEqual([])
    } finally {
      await h.detach()
    }
  })
})

describe('a flush at the subscription cap', () => {
  it('frees the subscriptions it drops before it subscribes', async () => {
    // A socket at its subscription cap (scaled down to 200): every waited-on
    // sandbox starts, and 200 new waits register before the next flush, so
    // one flush carries 200 unsubscribes and 200 subscribes. The unsubscribes
    // go first: no subscribe meets the cap, and every new id is subscribed.
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const ws = new FakeWebSocket()
    const live = new Set<string>()
    const refused: string[] = []
    const plainSend = ws.send.bind(ws)
    ws.send = (data: string): void => {
      plainSend(data)
      const frame = JSON.parse(data) as { type?: string; ids?: Array<string | { id: string }> }
      if (frame.type === 'unsubscribe') for (const id of frame.ids ?? []) live.delete(String(id))
      if (frame.type !== 'subscribe') return
      for (const entry of frame.ids ?? []) {
        const id = typeof entry === 'string' ? entry : entry.id
        if (!live.has(id) && live.size >= 200) {
          refused.push(id)
          ws.inject({ type: 'error', id, code: 'LIMIT', message: 'subscriptions' })
          continue
        }
        live.add(id)
        ws.inject({ type: 'snapshot', id, status: 'booting', version: 1 })
      }
    }
    const h = hub(api, [ws], { finalCheckReserveMs: 0, subscribeFlushMs: 50 })
    const oldIds = Array.from({ length: 200 }, (_, index) => `old${index}-regiona`)
    const newIds = Array.from({ length: 200 }, (_, index) => `new${index}-regiona`)
    try {
      const done: boolean[] = oldIds.map(() => false)
      oldIds.forEach((id, index) => {
        void h.wait(id, started(), { reader: api.instance }).then(() => { done[index] = true }, () => undefined)
      })
      await advanceUntil(() => live.size === 200)
      await jest.advanceTimersByTimeAsync(1_000)
      for (const id of oldIds) ws.inject({ type: 'event', id, status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      expect(done.every(Boolean)).toBe(true)
      for (const id of newIds) void h.wait(id, started(), { reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(1_000)
      expect(refused).toEqual([])
      expect([...live].sort()).toEqual([...newIds].sort())
      expect(api.singleReads).toEqual([])
      expect(api.batches).toEqual([])
    } finally {
      await h.detach()
    }
  })
})

describe('learned values and region tags key sockets apart', () => {
  /** Answers every subscribe of `notFoundId` with a NOT_FOUND it did not know, the others with a booting snapshot. */
  function notFoundSocket(notFoundId: string): FakeWebSocket {
    const ws = new FakeWebSocket()
    const plainSend = ws.send.bind(ws)
    ws.send = (data: string): void => {
      plainSend(data)
      const frame = JSON.parse(data) as { type?: string; ids?: Array<{ id: string }> }
      if (frame.type !== 'subscribe') return
      for (const { id } of frame.ids ?? []) {
        if (id === notFoundId) ws.inject({ type: 'error', id, code: 'NOT_FOUND', was_known: false })
        else ws.inject({ type: 'snapshot', id, status: 'booting', version: 1 })
      }
    }
    return ws
  }

  interface Sock { readonly region: string; readonly subscriptions: Set<string>; readonly ws?: unknown }

  /** A hub whose connections record the region each dials (the last segment of its URL); no liveness pings and no stale-sweep re-subscribes, so every connection and subscribe frame is one the test names. */
  function dialHub(api: Api, sockets: FakeWebSocket[]) {
    const queue = [...sockets]
    const dialled: Array<[string, FakeWebSocket]> = []
    const h = new WaitHub(
      API_URL,
      'key',
      { enabled: true, reconcileIntervalMs: 0 },
      (url: string) => {
        const ws = queue.shift() ?? new FakeWebSocket()
        dialled.push([url.split('/').pop() ?? '', ws])
        return ws as unknown as WebSocket
      },
      api.instance,
      { subscribeFlushMs: 5, staleSweepTickMs: 0, finalCheckReserveMs: 0, clientPingAfterMs: 1_000_000, staleAfterMinMs: 1_000_000, staleAfterMs: 1_000_000, staleAfterSlowMs: 1_000_000 },
    )
    return { h, dialled, sockets: () => (h as unknown as { sockets: Map<string, Sock> }).sockets }
  }

  const layout = (sockets: Map<string, Sock>): Record<string, [string, string[]]> =>
    Object.fromEntries([...sockets].map(([key, sock]) => [key, [sock.region, [...sock.subscriptions].sort()]]))
  const keyOf = (sockets: Map<string, Sock>, ws: FakeWebSocket): string | undefined => [...sockets].find(([, sock]) => sock.ws === ws)?.[0]
  const unsubscribes = (ws: FakeWebSocket): unknown[] => ws.frames().filter((frame) => frame['type'] === 'unsubscribe').map((frame) => frame['ids'])
  const learnedOf = (h: WaitHub): Map<string, string> => (h as unknown as { learned: Map<string, string> }).learned

  it.each(['before the socket', 'after the socket'] as const)('a value equal to its own region tag retries by region once (learned %s)', async (learned) => {
    // The learned value for regiona is "regiona" itself. The id rides the
    // learned socket, not the region's. Both answer every subscribe of the id
    // with NOT_FOUND (was_known=false): the learned socket's is no answer and
    // the id is subscribed again on the region's socket, once; the region's
    // is decided by was_known (the batched reads take the wait). Over a
    // minute, one subscribe of the id on each, never a loop. Learned after
    // the region's socket exists, that socket becomes the learned one, and
    // the retry moves the region's other sandbox with the id, in one frame.
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const first = notFoundSocket('abc-regiona')
    const second = notFoundSocket('abc-regiona')
    const { h, dialled, sockets } = dialHub(api, [first, second])
    let keeperSettled = false
    try {
      if (learned === 'before the socket') h.learn('abc-regiona', 'regiona')
      else {
        void h.wait('def-regiona', started(), { reader: api.instance }).then(() => { keeperSettled = true }, () => { keeperSettled = true })
        await advanceUntil(() => first.subscribed().length > 0)
        h.learn('abc-regiona', 'regiona')
      }
      let settled = false
      void h.wait('abc-regiona', started(), { reader: api.instance }).then(() => { settled = true }, () => { settled = true })
      await jest.advanceTimersByTimeAsync(60_000)
      expect(dialled).toEqual([['regiona', first], ['regiona', second]])
      expect(first.subscribed().filter((frame) => frame.includes('abc-regiona'))).toEqual([['abc-regiona']])
      if (learned === 'before the socket') expect(second.subscribed()).toEqual([['abc-regiona']])
      else {
        expect(second.subscribed().map((frame) => [...frame].sort())).toEqual([['abc-regiona', 'def-regiona']])
        expect(keeperSettled).toBe(false)
      }
      expect(settled).toBe(false)
      expect(api.batches.length).toBeGreaterThan(0)
      expect(learnedOf(h).size).toBe(0)
      // The id the region's socket did not know is read in batches now.
      expect(layout(sockets())).toEqual({
        'l:regiona': ['regiona', []],
        'r:regiona': ['regiona', learned === 'after the socket' ? ['def-regiona'] : []],
      })
    } finally {
      await h.detach()
    }
  })

  it("a value equal to another region's tag keeps the id off that region's socket and retries it by region", async () => {
    // Region b's learned value is "regiona", region a's own tag. The b id
    // rides a learned socket of its own (dialling region b), never region
    // a's. A NOT_FOUND for it there (was_known=false) is no answer: it is
    // subscribed again on region b's socket, once, and nothing is read.
    // Region a's socket never sees the b id, and its own id stays on it.
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const own = new FakeWebSocket()
    const learned = notFoundSocket('ghi-regionb')
    const regional = new FakeWebSocket()
    const { h, dialled, sockets } = dialHub(api, [own, learned, regional])
    try {
      const states: Array<string | undefined> = [undefined, undefined]
      void h.wait('abc-regiona', started(), { reader: api.instance }).then((o) => { states[0] = o.state }, () => undefined)
      await advanceUntil(() => own.subscribed().length > 0)
      h.learn('ghi-regionb', 'regiona')
      void h.wait('ghi-regionb', started(), { reader: api.instance }).then((o) => { states[1] = o.state }, () => undefined)
      await advanceUntil(() => regional.subscribed().length > 0)
      await jest.advanceTimersByTimeAsync(1_000)
      expect(dialled).toEqual([['regiona', own], ['regionb', learned], ['regionb', regional]])
      expect(own.subscribed()).toEqual([['abc-regiona']])
      expect(learned.subscribed()).toEqual([['ghi-regionb']])
      expect(regional.subscribed()).toEqual([['ghi-regionb']])
      expect(unsubscribes(own)).toEqual([])
      expect(keyOf(sockets(), own)).toBe('r:regiona')
      expect(keyOf(sockets(), regional)).toBe('r:regionb')
      expect(api.batches).toEqual([])
      expect(api.singleReads).toEqual([])
      // Each region's socket decides its own wait.
      regional.inject({ type: 'event', id: 'ghi-regionb', status: 'running', version: 2 })
      own.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      expect(states).toEqual(['started', 'started'])
    } finally {
      await h.detach()
    }
  })

  it("re-learning from a value equal to another region's tag moves only that region's ids", async () => {
    // Region b learned "regiona" (region a's own tag), then learns "endpoint-x".
    // Only b's id moves, to the "endpoint-x" socket (dialling region b); region
    // a's socket keeps its tag key and its own id, and is never unsubscribed.
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const own = new FakeWebSocket()
    const firstLearned = new FakeWebSocket()
    const secondLearned = new FakeWebSocket()
    const { h, dialled, sockets } = dialHub(api, [own, firstLearned, secondLearned])
    try {
      const states: Array<string | undefined> = [undefined, undefined]
      void h.wait('abc-regiona', started(), { reader: api.instance }).then((o) => { states[0] = o.state }, () => undefined)
      await advanceUntil(() => own.subscribed().length > 0)
      h.learn('ghi-regionb', 'regiona')
      void h.wait('ghi-regionb', started(), { reader: api.instance }).then((o) => { states[1] = o.state }, () => undefined)
      await jest.advanceTimersByTimeAsync(1_000)
      h.learn('ghi-regionb', 'endpoint-x')
      await jest.advanceTimersByTimeAsync(1_000)
      expect(dialled).toEqual([['regiona', own], ['regionb', firstLearned], ['regionb', secondLearned]])
      expect(own.subscribed()).toEqual([['abc-regiona']])
      expect(firstLearned.subscribed()).toEqual([['ghi-regionb']])
      expect(secondLearned.subscribed()).toEqual([['ghi-regionb']])
      expect(unsubscribes(own)).toEqual([])
      expect(layout(sockets())).toEqual({ 'r:regiona': ['regiona', ['abc-regiona']], 'l:endpoint-x': ['regionb', ['ghi-regionb']] })
      expect(keyOf(sockets(), own)).toBe('r:regiona')
      expect(keyOf(sockets(), secondLearned)).toBe('l:endpoint-x')
      expect(api.batches).toEqual([])
      expect(api.singleReads).toEqual([])
      own.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
      secondLearned.inject({ type: 'event', id: 'ghi-regionb', status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      expect(states).toEqual(['started', 'started'])
    } finally {
      await h.detach()
    }
  })

  it('a region retry lands on a socket that dials the region', async () => {
    // Region c learned "regionb" (region b's own tag); region b then learns
    // "endpoint-x" (its socket becomes that learned socket). A NOT_FOUND for c's
    // id on its learned socket re-places it on region c's socket and forgets
    // c's value; a new c wait joins it there. A NOT_FOUND for b's id on
    // "endpoint-x" re-places it on region b's own socket. Every id ends on a
    // socket that dials its own region.
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const bSocket = new FakeWebSocket()
    const cLearned = new FakeWebSocket()
    const cRegional = new FakeWebSocket()
    const bRegional = new FakeWebSocket()
    const { h, dialled, sockets } = dialHub(api, [bSocket, cLearned, cRegional, bRegional])
    try {
      const settled: boolean[] = []
      const track = (id: string): void => {
        const index = settled.push(false) - 1
        void h.wait(id, started(), { reader: api.instance }).then(() => { settled[index] = true }, () => { settled[index] = true })
      }
      track('abc-regionb')
      await advanceUntil(() => bSocket.subscribed().length > 0)
      h.learn('def-regionc', 'regionb')
      track('def-regionc')
      await advanceUntil(() => cLearned.subscribed().length > 0)
      h.learn('abc-regionb', 'endpoint-x')
      await jest.advanceTimersByTimeAsync(1_000)
      cLearned.inject({ type: 'error', id: 'def-regionc', code: 'NOT_FOUND', was_known: false })
      await jest.advanceTimersByTimeAsync(1_000)
      track('ghi-regionc')
      await jest.advanceTimersByTimeAsync(1_000)
      bSocket.inject({ type: 'error', id: 'abc-regionb', code: 'NOT_FOUND', was_known: false })
      await jest.advanceTimersByTimeAsync(1_000)
      expect(learnedOf(h).size).toBe(0)
      expect(dialled).toEqual([['regionb', bSocket], ['regionc', cLearned], ['regionc', cRegional], ['regionb', bRegional]])
      for (const sock of sockets().values()) {
        for (const id of sock.subscriptions) expect([id, id.split('-').pop()]).toEqual([id, sock.region])
      }
      expect(Object.fromEntries([...sockets()].filter(([, sock]) => sock.subscriptions.size > 0).map(([key, sock]) => [key, [...sock.subscriptions].sort()]))).toEqual({
        'r:regionc': ['def-regionc', 'ghi-regionc'],
        'r:regionb': ['abc-regionb'],
      })
      expect(keyOf(sockets(), bSocket)).toBe('l:endpoint-x')
      expect(bSocket.subscribed()).toEqual([['abc-regionb']])
      expect(cLearned.subscribed()).toEqual([['def-regionc']])
      expect(cRegional.subscribed()).toEqual([['def-regionc'], ['ghi-regionc']])
      expect(bRegional.subscribed()).toEqual([['abc-regionb']])
      expect(api.batches).toEqual([])
      expect(api.singleReads).toEqual([])
      expect(settled).toEqual([false, false, false])
    } finally {
      await h.detach()
    }
  })

  it("re-learning from a shared learned value moves only that region's ids", async () => {
    // Regions a and b both learned "shared": their ids ride one learned
    // socket. Region a then learns "endpoint-y": only a's id moves, to a socket
    // dialling region a; b's stays on "shared".
    useVirtualTime()
    const api = fakeApi(() => 'booting')
    const shared = new FakeWebSocket()
    const moved = new FakeWebSocket()
    const { h, dialled, sockets } = dialHub(api, [shared, moved])
    try {
      const states: Array<string | undefined> = [undefined, undefined]
      h.learn('abc-regiona', 'shared')
      h.learn('ghi-regionb', 'shared')
      void h.wait('abc-regiona', started(), { reader: api.instance }).then((o) => { states[0] = o.state }, () => undefined)
      void h.wait('ghi-regionb', started(), { reader: api.instance }).then((o) => { states[1] = o.state }, () => undefined)
      await advanceUntil(() => shared.subscribed().flat().length === 2)
      h.learn('abc-regiona', 'endpoint-y')
      await jest.advanceTimersByTimeAsync(1_000)
      expect(moved.subscribed()).toEqual([['abc-regiona']])
      expect(unsubscribes(shared)).toEqual([['abc-regiona']])
      expect(dialled.map(([region]) => region)).toEqual(['regiona', 'regiona'])
      expect(layout(sockets())).toEqual({ 'l:shared': ['regiona', ['ghi-regionb']], 'l:endpoint-y': ['regiona', ['abc-regiona']] })
      expect(Object.fromEntries(learnedOf(h))).toEqual({ regiona: 'endpoint-y', regionb: 'shared' })
      shared.inject({ type: 'event', id: 'ghi-regionb', status: 'running', version: 2 })
      moved.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 2 })
      await jest.advanceTimersByTimeAsync(0)
      expect(states).toEqual(['started', 'started'])
    } finally {
      await h.detach()
    }
  })
})

describe('batched reads after a routing move', () => {
  it.each(['whole socket', 'partial', 'rename'] as const)('regroup by endpoint (%s)', async (move) => {
    // Every socket reads in batches (the mints answer 404). A routing move
    // changes the endpoint some waits ride: their next round reads them with
    // the waits of their new endpoint, in one held request, and no request
    // holds sandboxes of two endpoints.
    //   whole socket: a's endpoint "old" (a alone) moves to "new", where c is.
    //   partial: a and b share "old"; a moves to "new", b stays.
    //   rename: a reads on its region's socket; its region learns "new" (the
    //   socket is renamed), and a new wait of the region joins a there.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      throw new NotFoundError('no socket', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    })
    const h = hub(api, [])
    const [a, b, c, d] = ['moving-regiona', 'staying-regionb', 'destination-regionc', 'joining-regiona']
    if (move !== 'rename') {
      h.learn(a, 'old')
      h.learn(c, 'new')
    }
    if (move === 'partial') h.learn(b, 'old')
    const ids = { 'whole socket': [a, c], partial: [a, b, c], rename: [a] }[move]
    const keyFor = (id: string): string => (h as unknown as { socketKeyFor(id: string): [string, string] }).socketKeyFor(id)[0]
    try {
      for (const id of ids) void h.wait(id, started(), { reader: api.instance }).catch(() => undefined)
      await jest.advanceTimersByTimeAsync(100)
      expect(api.batches).toHaveLength(move === 'rename' ? 1 : 2)
      h.learn(a, 'new')
      if (move === 'rename') void h.wait(d, started(), { reader: api.instance }).catch(() => undefined)
      const before = api.batches.length
      await jest.advanceTimersByTimeAsync(2_300)
      const later = api.batches.slice(before).map((params) => String(params['ids']).split(',').sort())
      expect(later.length).toBeGreaterThan(0)
      // One endpoint per request.
      for (const named of later) expect(new Set(named.map(keyFor)).size).toBe(1)
      const expected = { 'whole socket': [a, c], partial: [a, c], rename: [a, d] }[move].sort()
      const onNew = later.filter((named) => keyFor(named[0]!) === 'l:new')
      expect(onNew.length).toBeGreaterThan(0)
      for (const named of onNew) expect(named).toEqual(expected)
      if (move === 'partial') for (const named of later.filter((each) => keyFor(each[0]!) === 'l:old')) expect(named).toEqual([b])
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('closing the client ends a batch pause with no timer left', async () => {
    // A batch paused by a very long shared retry hint (3,000,000,000 ms): the
    // client closes; the pause ends at once and leaves no timer behind.
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0)
    const api = fakeApi(() => 'booting')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      throw new NotFoundError('no socket', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    })
    ;(api.instance.get as jest.Mock).mockImplementation(async () => {
      throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API', retryAfterMs: 3_000_000_000 })
    })
    const h = hub(api, [])
    let error: unknown
    void h.wait('abc-regiona', started(), { reader: api.instance }).catch((caught: unknown) => { error = caught })
    await jest.advanceTimersByTimeAsync(1_000)
    expect(jest.getTimerCount()).toBeGreaterThan(0)
    await h.detach()
    await jest.advanceTimersByTimeAsync(0)
    expect(error).toBeInstanceOf(ClientClosedError)
    expect(jest.getTimerCount()).toBe(0)
    jest.restoreAllMocks()
  })
})

it('sends no unsubscribe for an id whose first subscribe never went out', async () => {
  // A second wait's first subscribe waits for subscribe budget; the wait
  // leaves before it goes out. Nothing was sent for its id, so nothing is
  // undone: no subscribe and no unsubscribe of it.
  useVirtualTime()
  const api = fakeApi(() => 'booting')
  const ws = new FakeWebSocket()
  const h = hub(api, [ws], { finalCheckReserveMs: 0, staleAfterMinMs: 1_000_000, staleAfterMs: 1_000_000, staleAfterSlowMs: 1_000_000 })
  try {
    void h.wait('anchor-regiona', started(), { reader: api.instance }).catch(() => undefined)
    await advanceUntil(() => ws.subscribed().length === 1)
    const sock = [...(h as unknown as { sockets: Map<string, { subscribeTokens: number; subscribeTokensAt: number }> }).sockets.values()][0]!
    sock.subscribeTokens = -8_000
    sock.subscribeTokensAt = Date.now()
    // A 100 ms wait: its subscribe is flushed and waits for budget (one
    // second of it), and the wait's budget runs out first.
    let left = false
    void h.wait('abc-regiona', started(), { timeout: 100, reader: api.instance }).catch(() => { left = true })
    await jest.advanceTimersByTimeAsync(60)
    expect(ws.subscribed()).toEqual([['anchor-regiona']])
    await jest.advanceTimersByTimeAsync(2_000)
    expect(left).toBe(true)
    expect(ws.frames().filter((frame) => frame['type'] === 'unsubscribe')).toEqual([])
    expect(ws.subscribed()).toEqual([['anchor-regiona']])
  } finally {
    await h.detach()
  }
})

it.each([200, 401, 503] as const)('lets a target delivered while the final check read is on the wire win over its answer (%d)', async (answer) => {
  // The final check's re-subscribe goes unanswered, so its one read goes
  // out and is held. The socket then delivers booting and running; the read
  // answers afterwards (an older failed view, a refusal or a failure): the
  // target delivered first decides, and the answer nothing.
  useVirtualTime()
  jest.spyOn(Math, 'random').mockReturnValue(0.5)
  const api = fakeApi(() => 'failed')
  let release: () => void = () => undefined
  const held = new Promise<void>((resolve) => { release = resolve })
  const batchGet = (api.instance.get as jest.Mock).getMockImplementation()!
  ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
    if (url === '/sandboxes/batch-wait') {
      api.batches.push(config?.params ?? {})
      await held
      if (answer !== 200) throw createDaytonaError('refused', answer, 'REFUSED', 'DAYTONA_API')
      api.batches.pop()
    }
    return batchGet(url, config)
  })
  const ws = new FakeWebSocket()
  const h = hub(api, [ws], { clientPingAfterMs: 60_000, pongDeadlineMs: 300, staleAfterMinMs: 1_000_000, staleAfterMs: 1_000_000, staleAfterSlowMs: 1_000_000 })
  try {
    let outcome: unknown
    void h.wait('abc-regiona', started(), { timeout: 4_000, reader: api.instance }).then((o) => { outcome = o.state }, (error: unknown) => { outcome = error })
    await advanceUntil(() => ws.subscribed().length === 1)
    ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'booting', version: 1 })
    await advanceUntil(() => api.batches.length === 1, 4_000)
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'booting', version: 2 })
    ws.inject({ type: 'event', id: 'abc-regiona', status: 'running', version: 3 })
    release()
    await jest.advanceTimersByTimeAsync(10)
    expect(outcome).toBe('started')
    expect(api.batches).toHaveLength(1)
  } finally {
    release()
    await h.detach()
    jest.restoreAllMocks()
  }
})

it('sends no held request for a batched wait a routing move regroups', async () => {
  // Every socket reads in batches (the mints answer 404). Both waits' last
  // read showed stopped, which a loose held read for running would answer at
  // once, so they read unheld. A routing move regroups a with c: it keeps the
  // unheld query, and the move itself sends nothing.
  useVirtualTime()
  jest.spyOn(Math, 'random').mockReturnValue(0)
  const api = fakeApi(() => 'stopped')
  ;(api.instance.post as jest.Mock).mockImplementation(async () => {
    throw new NotFoundError('no socket', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
  })
  const h = hub(api, [])
  const [a, c] = ['moving-regiona', 'destination-regionc']
  h.learn(a, 'old')
  h.learn(c, 'new')
  const keyFor = (id: string): string => (h as unknown as { socketKeyFor(id: string): [string, string] }).socketKeyFor(id)[0]
  try {
    for (const id of [a, c]) void h.wait(id, started(), { reader: api.instance, readQuery: () => ['wait', 'running'] }).catch(() => undefined)
    await jest.advanceTimersByTimeAsync(1_500)
    const before = api.batches.length
    expect(api.batches.slice(-2).every((params) => params['wait'] === undefined)).toBe(true)
    h.learn(a, 'new')
    await jest.advanceTimersByTimeAsync(1)
    expect(api.batches.length).toBe(before)
    await jest.advanceTimersByTimeAsync(2_000)
    const later = api.batches.slice(before)
    expect(later.length).toBeGreaterThan(0)
    for (const params of later) {
      expect(params['wait']).toBeUndefined()
      expect(String(params['ids']).split(',').map(keyFor)).toEqual(['l:new', 'l:new'])
    }
  } finally {
    await h.detach()
    jest.restoreAllMocks()
  }
})

it.each(['reconnect', 'final check'] as const)('a wait that re-enters the batched reads after a %s keeps its unheld query', async (entry) => {
  // A wait for started read its sandbox stopped, which a read held for
  // started answers at once: it moved to the unheld reads. When its socket
  // stops and starts reading again (a reconnect that fails once more), or its
  // final check's one read hands it back to the batched reads, it starts
  // there again: no held request is sent for it.
  useVirtualTime()
  jest.spyOn(Math, 'random').mockReturnValue(0)
  const api = fakeApi(() => 'stopped')
  const ws = new FakeWebSocket()
  const h = hub(api, [ws], { finalCheckReserveMs: 0 })
  type Sock = { reading: boolean }
  const inner = h as unknown as {
    sockets: Map<string, Sock>
    waiters: Map<string, unknown[]>
    readWaiter: (waiter: unknown, once?: boolean) => void
    startSocketReads: (sock: Sock) => void
    stopSocketReads: (sock: Sock) => void
  }
  try {
    void h.wait('abc-regiona', started(), { reader: api.instance, readQuery: () => ['wait', 'running'] }).catch(() => undefined)
    await advanceUntil(() => inner.sockets.size === 1)
    const sock = [...inner.sockets.values()][0]!
    inner.startSocketReads(sock)
    await jest.advanceTimersByTimeAsync(1_500)
    expect(api.batches.map((params) => params['wait'])).toEqual(['running', undefined])
    const before = api.batches.length
    if (entry === 'reconnect') {
      inner.stopSocketReads(sock)
      inner.startSocketReads(sock)
    } else {
      inner.stopSocketReads(sock)
      inner.readWaiter(inner.waiters.get('abc-regiona')![0], true)
      sock.reading = true
    }
    await jest.advanceTimersByTimeAsync(3_000)
    const after = api.batches.slice(before)
    expect(after.length).toBeGreaterThan(0)
    expect(after.filter((params) => params['wait'] !== undefined || params['wait_exact'] !== undefined)).toEqual([])
  } finally {
    await h.detach()
    jest.restoreAllMocks()
  }
})

it.each([
  ['delete', 'joined'],
  ['delete', 'stored'],
  ['wait', 'joined'],
  ['wait', 'stored'],
] as const)('a %s whose target is a refuted report takes a lag-free terminal read it %s', async (call, path) => {
  // A wait for started sees deleted@1; its confirming read shows booting,
  // which refutes the report. A delete (or a wait for destroyed) whose target
  // is that report then registers on it. The next read shows failed: error is
  // one of the later wait's terminal states, and no lag can show it, so that
  // read decides it (with the read's reason), whether the wait joined the read
  // or took it stored. Python's twin is in tests/test_events_socket_only.py;
  // Go decides from the read too.
  useVirtualTime()
  jest.spyOn(Math, 'random').mockReturnValue(0)
  let failed = false
  const api = fakeApi(() => (failed ? 'failed' : 'booting'))
  const plainGet = api.instance.get as jest.Mock
  const answer = plainGet.getMockImplementation()!
  plainGet.mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
    const response = await answer(url, config) as { data: SandboxDto; headers: Record<string, string> }
    return url === '/sandboxes/batch-wait' ? response : { ...response, data: { ...response.data, error: failed ? 'deletion failed' : null } }
  })
  ;(api.instance as unknown as { delete: jest.Mock }).delete = jest.fn(async () => ({ data: {}, headers: {} }))
  const ws = new FakeWebSocket()
  const h = hub(api, [ws], { finalCheckReserveMs: 0 })
  const sid = 'abc-regiona'
  // Holds the subscription once the first wait has ended (stored path).
  const queued = targetPredicate(new Set<SandboxState>(['queued']), new Set<SandboxState>())
  try {
    let firstError: unknown
    void h.wait(sid, started(), { timeout: 0, reader: api.instance }).catch((error: unknown) => { firstError = error })
    await advanceUntil(() => ws.subscribed().length === 1)
    ws.inject({ type: 'event', id: sid, status: 'deleted', version: 1 })
    await advanceUntil(() => api.singleReads.length === 1)
    failed = true
    if (path === 'stored') {
      void h.wait(sid, queued, { timeout: 0, reader: api.instance }).catch(() => undefined)
      // The 2 s re-read shows failed: the first wait ends with it.
      await jest.advanceTimersByTimeAsync(2_500)
      expect(firstError).toBeInstanceOf(SandboxTerminalStateError)
      expect(api.singleReads).toHaveLength(2)
    }
    const sandbox = makeSandbox(detail(sid, 'booting'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
    let outcome: unknown = 'pending'
    void (call === 'delete' ? sandbox.delete({ timeoutSeconds: 0 }) : sandbox.wait({ until: 'destroyed', timeoutSeconds: 0 }))
      .then(() => { outcome = 'ok' }, (error: unknown) => { outcome = error })
    await jest.advanceTimersByTimeAsync(2_500)
    expect(outcome).toBeInstanceOf(SandboxTerminalStateError)
    expect(outcome).toMatchObject({ state: 'error', rawState: 'failed', reason: 'deletion failed', operation: call })
    expect([sandbox.state, sandbox.error]).toEqual(['error', 'deletion failed'])
    // No more reads after the one that decided.
    await jest.advanceTimersByTimeAsync(65_000)
    expect(api.singleReads).toHaveLength(2)
  } finally {
    await h.detach()
    jest.restoreAllMocks()
  }
})

describe('a fenced wake the socket cannot decide', () => {
  const fencedStarted = () => targetPredicate(new Set<SandboxState>(['started']), new Set<SandboxState>(['destroying', 'destroyed', 'error']), { fence: 10 })
  /** Reads answer the sandbox back at rest with its queue timeout: plain reads always, batch-wait items only with `itemWake` (an older server's omit the wake fields). */
  function timedOutApi(status: string, itemWake = false): Api {
    const api = fakeApi(() => status)
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      if (url === '/sandboxes/batch-wait') {
        api.batches.push(config?.params ?? {})
        const ids = String(config?.params?.['ids']).split(',')
        const wake = itemWake ? { start_pending: false, last_error: 'QUEUE_TIMEOUT', error: 'not placed in time' } : {}
        return { data: { sandboxes: ids.map((id) => ({ ...detail(id, status), version: 11, ...wake })) }, headers: {} }
      }
      const id = url.split('/').pop() ?? ''
      api.singleReads.push(id)
      return { data: { ...detail(id, status), version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: 'not placed in time' }, headers: {} }
    })
    return api
  }

  it.each([
    ['stopped', false],
    ['paused', false],
    ['stopped', true],
    ['paused', true],
  ] as const)('reads a %s sandbox unheld when the mint answers 404 (items carry the wake fields: %s), and ends with QueueTimeoutError', async (status, itemWake) => {
    const api = timedOutApi(status, itemWake)
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      throw new NotFoundError('no events here', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    })
    const h = hub(api, [])
    try {
      const error = await h.wait('abc-regiona', fencedStarted(), { timeout: 5_000, reader: api.instance }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ state: status, rawState: status })
      expect(api.mints).toBe(1)
      expect(api.batches).toEqual([{ ids: 'abc-regiona' }])
      // An item without the wake fields sends the wait to its plain read.
      expect(api.singleReads).toEqual(itemWake ? [] : ['abc-regiona'])
    } finally {
      await h.detach()
    }
  })

  it('reads a resumed sandbox unheld, then plainly after an item without the wake fields, when the mint answers 404', async () => {
    const api = timedOutApi('paused')
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string) => {
      if (/\/ticket$/.test(url)) {
        api.mints += 1
        throw new NotFoundError('no events here', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
      }
      return { data: { id: 'abc-regiona', status: 'resuming', version: 10, start_pending: true }, headers: {} }
    })
    const h = hub(api, [])
    try {
      const sandbox = makeSandbox(detail('abc-regiona', 'paused'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
      await expect(sandbox.resume({ timeoutSeconds: 5 })).rejects.toBeInstanceOf(QueueTimeoutError)
      expect(api.batches).toEqual([{ ids: 'abc-regiona' }])
      const reads = (api.instance.get as jest.Mock).mock.calls
      expect(reads.map(([url]) => url)).toEqual(['/sandboxes/batch-wait', '/sandboxes/abc-regiona'])
      expect((reads[1]?.[1] as { params?: unknown }).params).toBeUndefined()
    } finally {
      await h.detach()
    }
  })

  it("reads plainly at a silent socket's final check after an item without the wake fields", async () => {
    useVirtualTime()
    jest.spyOn(Math, 'random').mockReturnValue(0.5)
    const api = timedOutApi('stopped')
    const ws = new FakeWebSocket()
    const h = hub(api, [ws], { pongDeadlineMs: 50 })
    try {
      const outcome = h.wait('abc-regiona', fencedStarted(), { timeout: 1_000, reader: api.instance }).then(() => undefined, (error: unknown) => error)
      await advanceUntil(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id: 'abc-regiona', status: 'stopped', version: 10, start_pending: true })
      await advanceUntil(() => ws.subscribed().length === 2, 2_000)
      // The re-subscribe goes unanswered: the final check reads once.
      await jest.advanceTimersByTimeAsync(2_000)
      expect(await outcome).toBeInstanceOf(QueueTimeoutError)
      expect(api.batches).toEqual([{ ids: 'abc-regiona' }])
      expect(api.singleReads).toEqual(['abc-regiona'])
    } finally {
      await h.detach()
      jest.restoreAllMocks()
    }
  })

  it('still reads unfenced waits in batches', async () => {
    const api = timedOutApi('running')
    ;(api.instance.post as jest.Mock).mockImplementation(async () => {
      api.mints += 1
      throw new NotFoundError('no events here', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' })
    })
    const h = hub(api, [])
    try {
      await expect(h.wait('abc-regiona', started(), { timeout: 5_000, reader: api.instance })).resolves.toMatchObject({ state: 'started' })
      expect(api.batches).toHaveLength(1)
      expect(api.singleReads).toEqual([])
    } finally {
      await h.detach()
    }
  })
})

describe('a confirming read that omits the wake fields', () => {
  it('gives every wait on the handle the same merged read', async () => {
    const id = 'abc-regiona'
    const api = fakeApi(() => 'stopped')
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string) => {
      if (/\/ticket$/.test(url)) {
        api.mints += 1
        return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
      }
      return { data: { id, status: 'starting', version: 10, start_pending: true, start_timeout_at: '2026-12-22T10:00:00Z' }, headers: {} }
    })
    // The confirming read: the reported status and version, no wake fields.
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string) => {
      api.singleReads.push(url)
      return { data: { ...detail(id, 'stopped'), version: 11, error: 'the start failed' }, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const sandbox = makeSandbox(detail(id, 'stopped'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
      // The fenced start's wait first, then an ordinary wait on the same handle.
      const starting = sandbox.start({ timeoutSeconds: 5 }).catch((e: unknown) => e)
      await until(() => ws.subscribed().length === 1)
      const waiting = sandbox.wait({ until: 'started', timeoutSeconds: 5 }).catch((e: unknown) => e)
      await new Promise((r) => setTimeout(r, 10))
      ws.inject({ type: 'event', id, status: 'stopped', version: 11, start_pending: false, last_error: 'NEW_CODE', error: 'the start failed' })
      expect(await starting).toBeInstanceOf(SandboxTerminalStateError)
      expect(api.singleReads).toEqual([`/sandboxes/${id}`])
      expect([sandbox.startPending, sandbox.rawLastError]).toEqual([false, 'NEW_CODE'])
      await h.detach()
      await waiting
      expect([sandbox.startPending, sandbox.rawLastError]).toEqual([false, 'NEW_CODE'])
    } finally {
      await h.detach()
    }
  })

  it('a held report whose confirming read fails ends the wake with its fields on the handle', async () => {
    const id = 'abc-regiona'
    const api = fakeApi(() => 'stopped')
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string) => {
      if (/\/ticket$/.test(url)) {
        api.mints += 1
        return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
      }
      return { data: { id, status: 'starting', version: 10, start_pending: true, start_timeout_at: '2026-12-22T10:00:00Z' }, headers: {} }
    })
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string) => {
      api.singleReads.push(url)
      throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' })
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    // Another wait keeps the subscription: the report is held when start() waits.
    const keeper = h.wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set()), { timeout: 60_000 }).catch(() => undefined)
    try {
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id, status: 'stopped', version: 11, start_pending: false, last_error: 'NEW_CODE', error: 'the start failed' })
      await new Promise((r) => setTimeout(r, 10))
      const sandbox = makeSandbox(detail(id, 'stopped'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
      const error = await sandbox.start({ timeoutSeconds: 5 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(SandboxTerminalStateError)
      expect(error).not.toBeInstanceOf(QueueTimeoutError)
      expect(api.singleReads).toEqual([`/sandboxes/${id}`])
      // As when the same report arrives live.
      expect([sandbox.startPending, sandbox.rawLastError]).toEqual([false, 'NEW_CODE'])
    } finally {
      await h.detach()
      await keeper
    }
  })

  it("keeps the report's last_error on the handle", async () => {
    const id = 'abc-regiona'
    const api = fakeApi(() => 'stopped')
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string) => {
      if (/\/ticket$/.test(url)) {
        api.mints += 1
        return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
      }
      return { data: { id, status: 'starting', version: 5, start_pending: true, start_timeout_at: '2026-12-22T10:00:00Z' }, headers: {} }
    })
    // Every read, batched or plain, shows the reported state and version with no wake fields.
    const rested = { ...detail(id, 'stopped'), version: 6, error: 'the start failed' }
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string) => {
      if (url === '/sandboxes/batch-wait') return { data: { sandboxes: [rested] }, headers: {} }
      api.singleReads.push(id)
      return { data: rested, headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const sandbox = makeSandbox(detail(id, 'stopped'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h)
      const starting = sandbox.start({ timeoutSeconds: 5 }).catch((e: unknown) => e)
      await until(() => ws.subscribed().length === 1)
      ws.inject({ type: 'snapshot', id, status: 'starting', version: 5, start_pending: true })
      ws.inject({ type: 'event', id, status: 'stopped', version: 6, start_pending: false, last_error: 'NEW_CODE', error: 'the start failed' })
      const error = await starting
      expect(error).toBeInstanceOf(SandboxTerminalStateError)
      expect(error).not.toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ state: 'stopped', reason: 'the start failed' })
      expect(api.singleReads.length + api.batches.length).toBeGreaterThan(0)
      expect([sandbox.startPending, sandbox.rawLastError]).toEqual([false, 'NEW_CODE'])
    } finally {
      await h.detach()
    }
  })

  it.each([
    ['a plain read', 1],
    ['a batched read', 2],
  ] as const)("keeps the report's explicit null last_error when %s confirms it", async (_kind, count) => {
    const ids = ['a1-regiona', 'a2-regiona'].slice(0, count)
    const api = fakeApi(() => 'stopped')
    ;(api.instance.post as jest.Mock).mockImplementation(async (url: string) => {
      if (/\/ticket$/.test(url)) {
        api.mints += 1
        return { data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} }
      }
      const id = url.split('/')[2] ?? ''
      return { data: { id, status: 'starting', version: 5, start_pending: true, start_timeout_at: '2026-12-22T10:00:00Z' }, headers: {} }
    })
    // Confirming reads that say whether a start is pending but leave last_error out.
    const rested = (id: string) => ({ ...detail(id, 'stopped'), version: 6, start_pending: false, error: 'not placed in time' })
    ;(api.instance.get as jest.Mock).mockImplementation(async (url: string, config?: { params?: Record<string, unknown> }) => {
      if (url === '/sandboxes/batch-wait') {
        api.batches.push(config?.params ?? {})
        return { data: { sandboxes: String(config?.params?.['ids']).split(',').map(rested) }, headers: {} }
      }
      const id = url.split('/').pop() ?? ''
      api.singleReads.push(id)
      return { data: rested(id), headers: {} }
    })
    const ws = new FakeWebSocket()
    const h = hub(api, [ws])
    try {
      const sandboxes = ids.map((id) => makeSandbox(detail(id, 'stopped'), api.instance, undefined, 'key', undefined, {}, undefined, undefined, h))
      const starts = sandboxes.map((sandbox) => sandbox.start({ timeoutSeconds: 5 }).catch((e: unknown) => e))
      await until(() => ws.subscribed().reduce((total, frame) => total + frame.length, 0) >= ids.length)
      // The queue timed the start out and the report says no error is recorded.
      for (const id of ids) ws.inject({ type: 'event', id, status: 'stopped', version: 6, start_pending: false, last_error: null, cause: 'start_timed_out', error: 'not placed in time' })
      for (const error of await Promise.all(starts)) expect(error).toBeInstanceOf(QueueTimeoutError)
      // A lone report keeps its plain read; two go out as one batch.
      expect([api.batches.length, api.singleReads.length]).toEqual(count === 1 ? [0, 1] : [1, 0])
      // The report's explicit none stands: no queue-timeout code is filled in.
      for (const sandbox of sandboxes) expect([sandbox.startPending, sandbox.rawLastError]).toEqual([false, undefined])
    } finally {
      await h.detach()
    }
  })
})
