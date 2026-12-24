/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// `sandbox.restart()`: the request, its typed refusals and its wait. A restart
// ends in `started`, the state it begins in, so the wait counts `started` only
// after it has seen the sandbox leave it. The Python twin is
// tests/test_sandbox_restart.py, the Go one sandbox_restart_test.go.

import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { WaitHub, targetPredicate } from '../src/v2/events'
import { createHttpClient } from '../src/v2/http'
import { BadRequestError, ClientClosedError, ConflictError, QueueTimeoutError, ForbiddenError, NotFoundError, NotSupportedForClassError, OrgSuspendedError, ProjectBudgetExceededError, RequestTimeoutError, SandboxNotRunningError, SandboxStartFailedError, SandboxTerminalStateError, ServiceUnavailableError } from '../src/v2/errors/DaytonaError'
import type { SandboxState } from '../src/v2/types'
import { DEFAULT_SANDBOX_TERMINAL_STATES, RESTART_START_STATES, RESTART_START_TERMINAL_STATES } from '../src/v2/sandboxWait'
import { createSandbox } from './helpers/sandbox'
import { startFakeApi } from './networkPolicyTestServer'

const eventsSetting = process.env.DAYTONA_SANDBOX_EVENTS
beforeEach(() => { delete process.env.DAYTONA_SANDBOX_EVENTS })
afterEach(() => {
  if (eventsSetting === undefined) delete process.env.DAYTONA_SANDBOX_EVENTS
  else process.env.DAYTONA_SANDBOX_EVENTS = eventsSetting
  jest.restoreAllMocks()
})

function detail(status: string): Record<string, unknown> {
  return { id: 'sbx', class: 'linux', status, name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] }
}

/** A sandbox whose reads answer the scripted statuses (the last one repeats). */
function polling(statuses: readonly string[]) {
  const api = createHttpClient('http://api.invalid')
  const queue = [...statuses]
  const get = jest.spyOn(api, 'get').mockImplementation(async () => ({ data: detail(queue.length > 1 ? queue.shift()! : queue[0]!) }))
  const post = jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping' }, headers: {} })
  const sandbox = createSandbox('sbx', api)
  return { sandbox, get, post }
}

function readParams(get: jest.SpyInstance): unknown[] {
  return get.mock.calls.map((call: unknown[]) => (call[1] as { params?: unknown } | undefined)?.params)
}

it('ignores the started state it begins in', async () => {
  const { sandbox, get, post } = polling(['running', 'stopping', 'stopped', 'booting', 'running'])

  await sandbox.restart({ timeoutSeconds: 30 })

  expect(sandbox.state).toBe('started')
  expect(post.mock.calls.map((call: unknown[]) => call[0])).toEqual(['/sandboxes/sbx/restart'])
  const params = readParams(get)
  expect(params).toHaveLength(5)
  // Until the start has begun the reads hold nothing: a long poll for
  // running could be answered by the state before the restart.
  expect(params.slice(0, 4)).toEqual([undefined, undefined, undefined, undefined])
  expect(params[4]).toEqual(expect.objectContaining({ wait: 'running' }))
})

it('returns when the start is seen without the stop', async () => {
  const { sandbox, get } = polling(['assigned', 'running'])

  await sandbox.restart()

  expect(sandbox.state).toBe('started')
  expect(get).toHaveBeenCalledTimes(2)
})

it('throws when the start ends stopped', async () => {
  const { sandbox } = polling(['stopping', 'booting', 'stopped'])

  const error = await sandbox.restart().catch((failure: unknown) => failure)

  expect(error).toBeInstanceOf(SandboxTerminalStateError)
  expect((error as SandboxTerminalStateError).state).toBe('stopped')
})

it('throws a terminal state reached during the stop', async () => {
  const { sandbox } = polling(['failed'])

  await expect(sandbox.restart()).rejects.toMatchObject({ state: 'error' })
})

it('runs its budget out when the sandbox never leaves started', async () => {
  const { sandbox, get } = polling(['running'])

  await expect(sandbox.restart({ timeoutSeconds: 0.5 })).rejects.toBeInstanceOf(RequestTimeoutError)
  expect(get.mock.calls.length).toBeGreaterThan(1)
})

it('rejects invalid options before any request', async () => {
  const { sandbox, post, get } = polling(['running'])

  await expect(sandbox.restart({ timeoutSeconds: -1 })).rejects.toBeInstanceOf(BadRequestError)
  await expect(sandbox.restart({ timeout: 5 } as never)).rejects.toThrow('`timeout` was renamed to `timeoutSeconds` (seconds)')
  expect(post).not.toHaveBeenCalled()
  expect(get).not.toHaveBeenCalled()
})

it.each([
  { status: 409, code: 'NOT_SUPPORTED_FOR_CLASS', errorClass: NotSupportedForClassError },
  { status: 409, code: 'CONFLICT', errorClass: ConflictError },
  { status: 402, code: 'ORG_SUSPENDED', errorClass: OrgSuspendedError },
  { status: 402, code: 'PROJECT_BUDGET_EXCEEDED', errorClass: ProjectBudgetExceededError },
])('maps a $code refusal to its typed error', async ({ status, code, errorClass }) => {
  const api = await startFakeApi([{ status, body: { code, message: 'refused', source: 'DAYTONA_API' } }])
  const sandbox = createSandbox('sbx', createHttpClient(api.url))
  try {
    const error = await sandbox.restart().catch((failure: unknown) => failure)
    expect(error).toBeInstanceOf(errorClass)
    expect(error).toMatchObject({ code, statusCode: status })
    expect(api.requests.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /sandboxes/sbx/restart'])
  } finally {
    await api.close()
  }
})

/** A socket the real events hub drives: open at once, frames injected by the test. */
class FakeSocket {
  readyState = 1
  onopen: ((event: Event) => void) | null = null
  onmessage: ((event: MessageEvent) => void) | null = null
  onerror: ((event: Event) => void) | null = null
  onclose: ((event: CloseEvent) => void) | null = null
  readonly sent: string[] = []
  send(data: string): void {
    this.sent.push(data)
  }
  subscribes(): number {
    return this.sent.filter((data) => (JSON.parse(data) as { type?: string }).type === 'subscribe').length
  }
  close(code = 1000): void {
    if (this.readyState === 3) return
    this.readyState = 3
    this.onclose?.({ code, reason: '', wasClean: code === 1000 } as CloseEvent)
  }
  inject(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent)
  }
}

async function drain(): Promise<void> {
  for (let i = 0; i < 15; i++) await new Promise<void>((resolve) => setImmediate(resolve))
}

/**
 * A restart step's wait while the events hub holds `held` from before it
 * (another wait keeps the subscription). The held state is confirmed by
 * re-subscribing the id: `then` answers that subscribe and follows it. No
 * sandbox may be read.
 */
async function confirmAHeldState(
  held: string,
  states: readonly string[],
  terminalStates: readonly SandboxState[],
  then: readonly Record<string, unknown>[],
  read?: string,
): Promise<string | undefined> {
  // A held target is confirmed by a fresh snapshot (`then` answers the
  // re-subscribe); a held terminal state by one plain read answering `read`
  // (a wire status, `gone` for a 404, or `forbidden` for a 403).
  const id = 'abc-regiona'
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockResolvedValue({ data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} })
  const get = jest.spyOn(api, 'get')
  if (read === undefined) get.mockRejectedValue(new ServiceUnavailableError('no read', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' }))
  else if (read === 'gone') get.mockRejectedValue(new NotFoundError('gone', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' }))
  else if (read === 'forbidden') get.mockRejectedValue(new ForbiddenError('refused', { statusCode: 403, code: 'FORBIDDEN', source: 'DAYTONA_API' }))
  else get.mockResolvedValue({ data: { ...detail(read), id }, headers: {} })
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { clientPingAfterMs: 60_000, subscribeFlushMs: 1, staleSweepTickMs: 0 })
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    while (socket.subscribes() < 1) await drain()
    socket.inject({ type: 'snapshot', id, status: held, version: 1, error: null })
    await drain()
    const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    // SAFETY: a test reaches the handle's private engine entry point.
    const engine = sandbox as unknown as { waitForState: (states: readonly string[], options: Record<string, unknown>) => Promise<void> }
    let done = false
    const step = engine.waitForState(states, { timeoutSeconds: 20, terminalStates, confirmHeld: true, creatingTarget: true }).then(
      () => ({ failure: undefined as unknown }),
      (failure: unknown) => ({ failure }),
    ).finally(() => { done = true })
    if (read === undefined) {
      while (socket.subscribes() < 2) await drain()
    } else {
      while (get.mock.calls.length < 1 && !done) await drain()
    }
    await drain()
    for (const [index, frame] of then.entries()) {
      expect(done).toBe(false)
      socket.inject({ id, version: index + 2, error: null, ...frame })
      await drain()
    }
    const { failure } = await step
    expect(get.mock.calls.map((call) => call[0])).toEqual(read === undefined ? [] : [`/sandboxes/${id}`])
    if (failure !== undefined) throw failure
    return sandbox.state
  } finally {
    await hub.detach()
    await background
  }
}

it('does not end on a held started a snapshot contradicts', async () => {
  const state = await confirmAHeldState('running', RESTART_START_STATES, DEFAULT_SANDBOX_TERMINAL_STATES, [
    { type: 'snapshot', status: 'stopped' },
    { type: 'event', status: 'booting' },
  ])
  expect(state).toBe('starting')
})

it('ends on a held started a snapshot confirms', async () => {
  const state = await confirmAHeldState('running', ['started'], RESTART_START_TERMINAL_STATES, [{ type: 'snapshot', status: 'running' }])
  expect(state).toBe('started')
})

it('waits past a held stopped a read contradicts', async () => {
  const state = await confirmAHeldState('stopped', ['started'], RESTART_START_TERMINAL_STATES, [{ type: 'event', status: 'running' }], 'booting')
  expect(state).toBe('started')
})

it('throws a held stopped a read confirms', async () => {
  const error = await confirmAHeldState('stopped', ['started'], RESTART_START_TERMINAL_STATES, [], 'stopped').catch((failure: unknown) => failure)
  expect(error).toBeInstanceOf(SandboxTerminalStateError)
  expect((error as SandboxTerminalStateError).state).toBe('stopped')
})

it('throws NotFoundError for a held stopped the server no longer finds', async () => {
  const error = await confirmAHeldState('stopped', ['started'], RESTART_START_TERMINAL_STATES, [], 'gone').catch((failure: unknown) => failure)
  expect(error).toBeInstanceOf(NotFoundError)
})

it('throws ForbiddenError, not the held stopped, when its confirming read is refused', async () => {
  const error = await confirmAHeldState('stopped', ['started'], RESTART_START_TERMINAL_STATES, [], 'forbidden').catch((failure: unknown) => failure)
  expect(error).toBeInstanceOf(ForbiddenError)
  expect(error).not.toBeInstanceOf(SandboxTerminalStateError)
})

it('throws the live terminal report itself when its confirming read fails', async () => {
  // A failed confirming read decides nothing: the restart throws the
  // reported `stopped`, and neither resolves nor polls.
  const id = 'abc-regiona'
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    return { data: { id, status: 'stopping' }, headers: {} }
  })
  const get = jest.spyOn(api, 'get').mockRejectedValue(new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' }))
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { clientPingAfterMs: 60_000, subscribeFlushMs: 1, staleSweepTickMs: 0 })
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    while (socket.subscribes() < 1) await drain()
    socket.inject({ type: 'snapshot', id, status: 'running', version: 1, error: null })
    await drain()
    const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    const restart = sandbox.restart({ timeoutSeconds: 20 }).then(() => undefined, (failure: unknown) => failure)
    for (const [index, status] of ['stopping', 'booting', 'stopped'].entries()) {
      await drain()
      socket.inject({ type: 'event', id, status, version: index + 2, error: null })
    }
    const error = await restart
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect((error as SandboxTerminalStateError).state).toBe('stopped')
    expect(get.mock.calls.map((call) => call[0])).toEqual([`/sandboxes/${id}`])
  } finally {
    await hub.detach()
    await background
  }
})

it('counts its budget from acceptance', async () => {
  // As for the other lifecycle verbs: a POST slower than the budget still
  // leaves the whole budget to the wait.
  const { sandbox, get, post } = polling(['stopping', 'booting', 'running'])
  post.mockImplementation(async () => {
    await new Promise((resolve) => setTimeout(resolve, 600))
    return { data: { id: 'sbx', status: 'stopping' }, headers: {} }
  })

  await sandbox.restart({ timeoutSeconds: 0.5 })

  expect(sandbox.state).toBe('started')
  expect(get).toHaveBeenCalledTimes(3)
})

it('ends each step at an event received during it, with no read', async () => {
  const id = 'abc-regiona'
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    return { data: { id, status: 'stopping' }, headers: {} }
  })
  const get = jest.spyOn(api, 'get').mockImplementation(async () => ({ data: { ...detail('running'), id } }))
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { clientPingAfterMs: 60_000 })
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    await drain()
    socket.inject({ type: 'snapshot', id, status: 'running', version: 1, error: null })
    await drain()
    const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    let done = false
    const restart = sandbox.restart({ timeoutSeconds: 20 }).finally(() => { done = true })
    await drain()
    // The `running` the hub holds from before the restart does not end it.
    expect(done).toBe(false)
    socket.inject({ type: 'event', id, status: 'stopping', version: 2, error: null })
    await drain()
    socket.inject({ type: 'event', id, status: 'booting', version: 3, error: null })
    await drain()
    expect(done).toBe(false)
    socket.inject({ type: 'event', id, status: 'running', version: 4, error: null })
    await restart

    expect(sandbox.state).toBe('started')
    expect(get).not.toHaveBeenCalled()
  } finally {
    await hub.detach()
    await background
  }
})

it('confirms a live terminal event with one read', async () => {
  // Events received during each step: stopping, booting, then stopped once
  // the start began. `stopped` is confirmed by one read of the sandbox, which
  // shows it too.
  const id = 'abc-regiona'
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    return { data: { id, status: 'stopping' }, headers: {} }
  })
  const get = jest.spyOn(api, 'get').mockResolvedValue({
    data: { id, class: 'linux', name: id, status: 'stopped', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, port_map: [], region_id: 'regiona' },
    headers: {},
  })
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { clientPingAfterMs: 60_000, subscribeFlushMs: 1, staleSweepTickMs: 0 })
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    while (socket.subscribes() < 1) await drain()
    socket.inject({ type: 'snapshot', id, status: 'running', version: 1, error: null })
    await drain()
    const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    const restart = sandbox.restart({ timeoutSeconds: 20 }).then(() => undefined, (failure: unknown) => failure)
    for (const [index, status] of ['stopping', 'booting', 'stopped'].entries()) {
      await drain()
      socket.inject({ type: 'event', id, status, version: index + 2, error: null })
    }
    const error = await restart

    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect((error as SandboxTerminalStateError).state).toBe('stopped')
    expect(get.mock.calls.map((call) => call[0])).toEqual([`/sandboxes/${id}`])
  } finally {
    await hub.detach()
    await background
  }
})

describe('a restart the API answered with a version', () => {
  const QUEUE_TIMED_OUT = 'start was not placed on any runner within 300 s; the sandbox is stopped again, retry the start'

  it('throws QueueTimeoutError when the events stream reports the start timed out in the queue', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
      if (url.endsWith('/ticket')) return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
      return { data: { id, status: 'stopping', version: 2, start_pending: true }, headers: {} }
    })
    const get = jest.spyOn(api, 'get').mockResolvedValue({
      data: { ...detail('stopped'), id, region_id: 'regiona', version: 4, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT },
      headers: {},
    })
    const socket = new FakeSocket()
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { clientPingAfterMs: 60_000, subscribeFlushMs: 1, staleSweepTickMs: 0 })
    const background = hub
      .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
      .catch(() => undefined)
    try {
      while (socket.subscribes() < 1) await drain()
      socket.inject({ type: 'snapshot', id, status: 'running', version: 1, error: null })
      await drain()
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const restart = sandbox.restart({ timeoutSeconds: 20 }).then(() => undefined, (failure: unknown) => failure)
      const frames = [
        { status: 'stopping', version: 2 },
        { status: 'stopped', version: 3, start_pending: true },
        { status: 'stopped', version: 4, start_pending: false, last_error: 'QUEUE_TIMEOUT', cause: 'start_timed_out', error: QUEUE_TIMED_OUT },
      ]
      for (const frame of frames) {
        await drain()
        socket.inject({ type: 'event', id, error: null, ...frame })
      }
      const error = await restart

      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ operation: 'restart', state: 'stopped', reason: QUEUE_TIMED_OUT })
      expect(sandbox).toMatchObject({ startPending: false, lastError: 'QUEUE_TIMEOUT' })
      expect(get.mock.calls.map((call) => call[0])).toEqual([`/sandboxes/${id}`])
    } finally {
      await hub.detach()
      await background
    }
  })

  it('throws SandboxTerminalStateError when its start returns to stopped in reads that carry no wake fields', async () => {
    // Without the events stream; the reads carry the version but not
    // start_pending or last_error: once the start began, stopped is its failure.
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping', version: 2, start_pending: true }, headers: {} })
    const reads = [['running', 1], ['stopping', 3], ['booting', 4], ['stopped', 5]] as const
    let next = 0
    jest.spyOn(api, 'get').mockImplementation(async () => {
      const [status, version] = reads[Math.min(next++, reads.length - 1)]!
      return { data: { ...detail(status), version, error: status === 'stopped' ? 'the boot failed' : null } }
    })
    const sandbox = createSandbox('sbx', api)

    const error = await sandbox.restart({ timeoutSeconds: 20 }).catch((failure: unknown) => failure)

    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).not.toBeInstanceOf(QueueTimeoutError)
    expect(error).toMatchObject({ operation: 'restart', state: 'stopped', reason: 'the boot failed' })
  })
})

/**
 * A start accepted while the events hub holds `running` from before it
 * (another wait keeps the subscription): the held target may predate the
 * start, so it is re-subscribed, not taken. `then` answers that subscribe and
 * follows it; `read` answers any read of the sandbox.
 */
async function startWithAHeldRunning(then: readonly Record<string, unknown>[], read?: string): Promise<{ state: string | undefined, reads: string[] }> {
  const id = 'abc-regiona'
  const api = createHttpClient('http://api.invalid')
  const posts: string[] = []
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    posts.push(url)
    return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
  })
  const get = jest.spyOn(api, 'get')
  if (read === undefined) get.mockRejectedValue(new ServiceUnavailableError('no read', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' }))
  else get.mockResolvedValue({ data: { ...detail(read), id, error: read === 'failed' ? 'the boot failed' : null }, headers: {} })
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { clientPingAfterMs: 60_000, subscribeFlushMs: 1, staleSweepTickMs: 0 })
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    while (socket.subscribes() < 1) await drain()
    socket.inject({ type: 'snapshot', id, status: 'running', version: 1, error: null })
    await drain()
    const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    let done = false
    const start = sandbox.start({ timeoutSeconds: 20 }).then(
      () => ({ failure: undefined as unknown }),
      (failure: unknown) => ({ failure }),
    ).finally(() => { done = true })
    // The held running is re-subscribed after the request was accepted.
    while (socket.subscribes() < 2 && !done) await drain()
    await drain()
    for (const [index, frame] of then.entries()) {
      expect(done).toBe(false)
      socket.inject({ id, version: index + 2, error: null, ...frame })
      await drain()
    }
    const { failure } = await start
    expect(posts.filter((url) => url.endsWith('/start'))).toEqual([`/sandboxes/${id}/start`])
    if (failure !== undefined) throw failure
    return { state: sandbox.state, reads: get.mock.calls.map((call) => String(call[0])) }
  } finally {
    await hub.detach()
    await background
  }
}

it('start does not end on a started the hub held before its request', async () => {
  // The fresh snapshot shows the sandbox still stopped (the start not yet
  // under way), then a live event reports it running: only that ends the wait,
  // with no read of the sandbox.
  const { state, reads } = await startWithAHeldRunning([
    { type: 'snapshot', status: 'stopped' },
    { type: 'event', status: 'running' },
  ])
  expect(state).toBe('started')
  expect(reads).toEqual([])
})

it('start surfaces the failure a fresh snapshot reports after a held started', async () => {
  // The accepted start failed: the snapshot answering the re-subscribe reports
  // failed, and the read that confirms it decides.
  const error = await startWithAHeldRunning([{ type: 'snapshot', status: 'failed' }], 'failed').catch((failure: unknown) => failure)
  expect(error).toBeInstanceOf(SandboxTerminalStateError)
  expect(error).toMatchObject({ state: 'error', rawState: 'failed', operation: 'start' })
})

// A GPU sandbox that runs in a virtual machine reboots in place: the API
// answers the restart with `running` once the old guest went down, the
// sandbox stays `running` throughout, and the wait ends once its toolbox
// answers again.
describe('a restart in place', () => {
  const IN_PLACE = { status: 202, body: { id: 'sbx', status: 'running' } }
  const proxyError = (status: number, code: string) => ({ status, body: { code, source: 'DAYTONA_PROXY', message: 'proxy says no' } })
  const VERSION = { status: 200, body: { version: '1.2.3' } }

  async function inPlace(responses: Parameters<typeof startFakeApi>[0]) {
    const api = await startFakeApi([IN_PLACE, ...responses])
    const sandbox = createSandbox('sbx', createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl: `${api.url}/toolbox`, accessToken: 'tok' })
    return { api, sandbox, paths: () => api.requests.map((request) => `${request.method} ${request.path}`) }
  }

  it('waits until the toolbox answers', async () => {
    const { api, sandbox, paths } = await inPlace([proxyError(502, 'BAD_GATEWAY'), proxyError(503, 'SERVICE_UNAVAILABLE'), VERSION])
    try {
      await sandbox.restart({ timeoutSeconds: 30 })
      // The sandbox's state never changes: nothing waits for one.
      expect(paths()).toEqual(['POST /sandboxes/sbx/restart', 'GET /toolbox/version', 'GET /toolbox/version', 'GET /toolbox/version'])
    } finally {
      await api.close()
    }
  })

  it('honours its timeout while the toolbox is down', async () => {
    const { api, sandbox, paths } = await inPlace(Array.from({ length: 20 }, () => proxyError(502, 'BAD_GATEWAY')))
    try {
      const began = Date.now()
      const error = await sandbox.restart({ timeoutSeconds: 1 }).catch((failure: unknown) => failure)
      const elapsed = Date.now() - began
      expect(error).toBeInstanceOf(RequestTimeoutError)
      expect(error).toMatchObject({ source: 'SDK', cause: expect.objectContaining({ statusCode: 502 }) })
      expect(elapsed).toBeGreaterThanOrEqual(900)
      expect(elapsed).toBeLessThan(2000)
      const [restart, ...probes] = paths()
      expect(restart).toBe('POST /sandboxes/sbx/restart')
      expect(new Set(probes)).toEqual(new Set(['GET /toolbox/version']))
    } finally {
      await api.close()
    }
  })

  it('cuts a stalled probe at its deadline', async () => {
    const probes: string[] = []
    const stalled = createServer((request) => { probes.push(`${request.method} ${request.url}`) })
    await new Promise<void>((resolve) => stalled.listen(0, '127.0.0.1', resolve))
    const api = await startFakeApi([IN_PLACE])
    const toolboxUrl = `http://127.0.0.1:${(stalled.address() as AddressInfo).port}`
    const sandbox = createSandbox('sbx', createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl, accessToken: 'tok' })
    try {
      const began = Date.now()
      const error = await sandbox.restart({ timeoutSeconds: 0.5 }).catch((failure: unknown) => failure)
      expect(error).toBeInstanceOf(RequestTimeoutError)
      expect(error).toMatchObject({ source: 'SDK' })
      expect(Date.now() - began).toBeLessThan(2000)
      expect(api.requests.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /sandboxes/sbx/restart'])
      // The probe went out and stalled; the deadline cut it.
      expect(probes).toEqual(['GET /version'])
    } finally {
      stalled.closeAllConnections()
      await new Promise<void>((resolve) => stalled.close(() => resolve()))
      await api.close()
    }
  })

  // A reboot that failed leaves the sandbox failed, and the toolbox proxy then
  // answers SANDBOX_START_FAILED; SANDBOX_NOT_RUNNING is the answer for a
  // sandbox that is not running.
  it.each(['SANDBOX_START_FAILED', 'SANDBOX_NOT_RUNNING'])('throws the sandbox state when the reboot failed (%s)', async (code) => {
    const { api, sandbox, paths } = await inPlace([
      proxyError(502, 'BAD_GATEWAY'),
      proxyError(409, code),
      { status: 200, body: { ...detail('failed'), error: 'the guest did not boot' } },
    ])
    try {
      const error = await sandbox.restart({ timeoutSeconds: 30 }).catch((failure: unknown) => failure)
      expect(error).toBeInstanceOf(SandboxTerminalStateError)
      expect(error).toMatchObject({ state: 'error', rawState: 'failed', operation: 'restart', reason: 'the guest did not boot' })
      expect((error as Error).message).toBe('restart did not complete: sandbox sbx is error: the guest did not boot')
      expect(paths()).toEqual(['POST /sandboxes/sbx/restart', 'GET /toolbox/version', 'GET /toolbox/version', 'GET /sandboxes/sbx'])
    } finally {
      await api.close()
    }
  })

  it.each([
    { code: 'SANDBOX_NOT_RUNNING', errorClass: SandboxNotRunningError },
    { code: 'SANDBOX_START_FAILED', errorClass: SandboxStartFailedError },
  ])('throws a $code toolbox refusal the API still runs', async ({ code, errorClass }) => {
    const { api, sandbox, paths } = await inPlace([proxyError(409, code), { status: 200, body: detail('running') }])
    try {
      await expect(sandbox.restart({ timeoutSeconds: 30 })).rejects.toBeInstanceOf(errorClass)
      expect(paths()).toEqual(['POST /sandboxes/sbx/restart', 'GET /toolbox/version', 'GET /sandboxes/sbx'])
    } finally {
      await api.close()
    }
  })

  it('asks the toolbox again after a read older than the restart\'s answer', async () => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'running', version: 4 } },
      proxyError(409, 'SANDBOX_NOT_RUNNING'),
      // A read from before the restart: it decides nothing and is not taken.
      { status: 200, body: { ...detail('booting'), version: 2 } },
      VERSION,
    ])
    const sandbox = createSandbox({ ...detail('running'), version: 1 } as never, createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl: `${api.url}/toolbox`, accessToken: 'tok' })
    try {
      await sandbox.restart({ timeoutSeconds: 30 })
      expect(api.requests.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /sandboxes/sbx/restart', 'GET /toolbox/version', 'GET /sandboxes/sbx', 'GET /toolbox/version'])
      expect(sandbox.state).toBe('started')
    } finally {
      await api.close()
    }
  })

  it.each([
    ['', []],
    // An earlier transient failure is not the latest answer.
    [' after a transient failure', [proxyError(503, 'SERVICE_UNAVAILABLE')]],
  ] as const)('times out with the toolbox\'s answer when every read is older than the restart\'s%s', async (_kind, first) => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'running', version: 4 } },
      ...first,
      ...Array.from({ length: 10 }, () => [proxyError(409, 'SANDBOX_NOT_RUNNING'), { status: 200, body: { ...detail('booting'), version: 2 } }]).flat(),
    ])
    const sandbox = createSandbox({ ...detail('running'), version: 1 } as never, createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl: `${api.url}/toolbox`, accessToken: 'tok' })
    try {
      const error = await sandbox.restart({ timeoutSeconds: 1 }).catch((failure: unknown) => failure)
      expect(error).toBeInstanceOf(RequestTimeoutError)
      expect((error as { cause?: unknown }).cause).toBeInstanceOf(SandboxNotRunningError)
      expect(sandbox.state).toBe('started')
    } finally {
      await api.close()
    }
  })

  it('takes no read older than one the handle took, with an unversioned answer', async () => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'running' } },
      proxyError(409, 'SANDBOX_NOT_RUNNING'),
      // Below the version 3 the handle already took: no answer.
      { status: 200, body: { ...detail('booting'), version: 2 } },
      VERSION,
    ])
    const sandbox = createSandbox({ ...detail('running'), version: 3 } as never, createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl: `${api.url}/toolbox`, accessToken: 'tok' })
    try {
      await sandbox.restart({ timeoutSeconds: 30 })
      expect(api.requests.map((request) => `${request.method} ${request.path}`)).toEqual(['POST /sandboxes/sbx/restart', 'GET /toolbox/version', 'GET /sandboxes/sbx', 'GET /toolbox/version'])
      expect([sandbox.state, sandbox.rawState]).toEqual(['started', 'running'])
    } finally {
      await api.close()
    }
  })

  it('ends at once when the client closes while it waits to ask the toolbox again', async () => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'running', version: 4 } },
      proxyError(409, 'SANDBOX_NOT_RUNNING'),
      { status: 200, body: { ...detail('booting'), version: 2 } },
      VERSION,
    ])
    const closing = new AbortController()
    const ensureOpen = (): void => { if (closing.signal.aborted) throw new ClientClosedError() }
    const sandbox = createSandbox({ ...detail('running'), version: 1 } as never, createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl: `${api.url}/toolbox`, accessToken: 'tok' }, undefined, { closed: closing.signal, ensureOpen })
    try {
      const outcome = sandbox.restart({ timeoutSeconds: 30 }).catch((failure: unknown) => failure)
      // The read older than the answer is in: the wait now paces its next probe.
      for (let i = 0; i < 200 && api.requests.length < 3; i++) await new Promise((r) => setTimeout(r, 2))
      expect(api.requests).toHaveLength(3)
      const closedAt = Date.now()
      closing.abort()
      expect(await outcome).toBeInstanceOf(ClientClosedError)
      expect(Date.now() - closedAt).toBeLessThan(200)
      expect(api.requests).toHaveLength(3)
    } finally {
      await api.close()
    }
  })

  it('sends no probe with less than a millisecond of its budget left', async () => {
    // Axios reads a 0 ms timeout as none, and a 1 ms floor would let an answer
    // arrive after the deadline: under a millisecond left, the wait ends.
    const { api, sandbox, paths } = await inPlace([VERSION])
    // Pin the clock so the acceptance and the probe fall in the same millisecond.
    const now = jest.spyOn(Date, 'now').mockReturnValue(1_000_000)
    try {
      await expect(sandbox.restart({ timeoutSeconds: 0.0005 })).rejects.toBeInstanceOf(RequestTimeoutError)
      expect(paths()).toEqual(['POST /sandboxes/sbx/restart'])
    } finally {
      now.mockRestore()
      await api.close()
    }
  })

  it('throws other toolbox refusals at once', async () => {
    const { api, sandbox, paths } = await inPlace([proxyError(404, 'NOT_FOUND')])
    try {
      await expect(sandbox.restart({ timeoutSeconds: 30 })).rejects.toBeInstanceOf(NotFoundError)
      expect(paths()).toEqual(['POST /sandboxes/sbx/restart', 'GET /toolbox/version'])
    } finally {
      await api.close()
    }
  })

  it('reads the toolbox URL first for a handle built from an id', async () => {
    const api = await startFakeApi([])
    const planned = [
      IN_PLACE,
      { status: 200, body: { ...detail('running'), toolbox_proxy_url: `${api.url}/toolbox` } },
      { status: 200, body: { access_token: 'tok', token_type: 'Bearer', expires_at: '2099-01-01T00:00:00Z', operations: ['toolbox'] } },
      proxyError(502, 'BAD_GATEWAY'),
      VERSION,
    ]
    ;(api as unknown as { responses: unknown[] }).responses.push(...planned)
    const sandbox = createSandbox('sbx', createHttpClient(api.url, 'key'), undefined, 'key')
    try {
      await sandbox.restart({ timeoutSeconds: 30 })
      expect(api.requests.map((request) => `${request.method} ${request.path}`)).toEqual([
        'POST /sandboxes/sbx/restart',
        'GET /sandboxes/sbx',
        'POST /sandboxes/sbx/access-token',
        'GET /toolbox/sbx/version',
        'GET /toolbox/sbx/version',
      ])
    } finally {
      await api.close()
    }
  })

  it.each([{ id: 'sbx' }, { id: 'sbx', status: null }, { id: 'sbx', status: 3 }, 'accepted'])('refuses an answer without a status: %p', async (body) => {
    const { sandbox, post, get } = polling(['running'])
    post.mockResolvedValue({ data: body, headers: {} })

    const error = await sandbox.restart().catch((failure: unknown) => failure)

    expect(error).toBeInstanceOf(BadRequestError)
    expect(error).toMatchObject({ source: 'SDK' })
    expect(get).not.toHaveBeenCalled()
  })
})
