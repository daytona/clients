/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// `sandbox.restart()`: the request, its typed refusals and its wait. A restart
// ends in `started`, the state it begins in, so the wait counts `started` only
// after it has seen the sandbox leave it. The Python twin is
// tests/test_sandbox_restart.py, the Go one sandbox_restart_test.go.

import { WaitHub, targetPredicate } from '../src/v2/events'
import { createHttpClient } from '../src/v2/http'
import { BadRequestError, ConflictError, ForbiddenError, NotFoundError, NotSupportedForClassError, OrgSuspendedError, ProjectBudgetExceededError, RequestTimeoutError, SandboxTerminalStateError, ServiceUnavailableError } from '../src/v2/errors/DaytonaError'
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
