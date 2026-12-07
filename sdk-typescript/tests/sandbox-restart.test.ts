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
import { RESTART_START_TERMINAL_STATES } from '../src/v2/sandboxWait'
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
  send(): void {}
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
 * Restart through a real events hub that holds the `running` from before the
 * restart: another wait keeps the subscription and the socket then stays
 * quiet, so the hub's early probes (reads) decide and its held state is never
 * updated. Each read answers the next of `answers` (`'503'` fails it; the last
 * one repeats). Resolves with what the reads answered.
 */
type Run = (sandbox: ReturnType<typeof createSandbox>) => Promise<void>

const restartRun: Run = async (sandbox) => { await sandbox.restart({ timeoutSeconds: 20 }) }

/** The last restart phase's wait, run directly on the engine with confirmation. */
const lastPhaseRun: Run = async (sandbox) => {
  // SAFETY: a test reaches the handle's private engine entry point.
  const engine = sandbox as unknown as { waitForState: (states: readonly string[], options: Record<string, unknown>) => Promise<void> }
  await engine.waitForState(['started'], { timeoutSeconds: 20, terminalStates: RESTART_START_TERMINAL_STATES, confirmHeld: true })
}

const FAILED_READS: Record<string, () => Error> = {
  '503': () => new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' }),
  '403': () => new ForbiddenError('refused', { statusCode: 403, code: 'FORBIDDEN', source: 'DAYTONA_API' }),
  '404': () => new NotFoundError('refused', { statusCode: 404, code: 'NOT_FOUND', source: 'DAYTONA_API' }),
}

async function restartWithAHeldRunning(answers: readonly string[], held = 'running', run: Run = restartRun): Promise<{ state: string | undefined, seen: string[] }> {
  const id = 'abc-regiona'
  const queue = [...answers]
  const seen: string[] = []
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    return { data: { id, status: 'stopping' }, headers: {} }
  })
  jest.spyOn(api, 'get').mockImplementation(async () => {
    const status = queue.length > 1 ? queue.shift()! : queue[0]!
    seen.push(status)
    const failure = FAILED_READS[status]
    if (failure !== undefined) throw failure()
    return { data: { ...detail(status), id } }
  })
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { earlyProbeMs: 20, noFrameTimeoutMs: 60_000, clientPingAfterMs: 60_000 })
  // Another wait keeps the subscription, so the hub holds what the socket
  // reports. It has no poll function, so it reads none of the scripted reads.
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    await drain()
    socket.inject({ type: 'snapshot', id, status: held, version: 1, error: null })
    await drain()
    const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await run(sandbox)
    return { state: sandbox.state, seen }
  } finally {
    await hub.detach()
    await background
  }
}

it('does not end on a held started whose confirming read fails', async () => {
  // Phase 1 is decided by a probe that reads `stopped`; the next phase
  // registers on the hub, which resolves at once on the `running` it held
  // from before the restart, and the read that would confirm it fails.
  // Reads: phase 1's probe, the failing confirming read, then the long polls.
  const { state, seen } = await restartWithAHeldRunning(['stopped', '503', 'stopped', 'booting', 'running'])

  expect(state).toBe('started')
  // The restart returned only once a read showed the sandbox running again.
  expect(seen).toEqual(['stopped', '503', 'stopped', 'booting', 'running'])
})

it('does not end on a held started a read contradicts', async () => {
  const { state, seen } = await restartWithAHeldRunning(['stopped', 'stopped', 'booting', 'running'])

  expect(state).toBe('started')
  // Phase 1's probe, the confirming read (`stopped`), then the long polls.
  expect(seen).toEqual(['stopped', 'stopped', 'booting', 'running'])
})

it('start confirms a started state the real hub held before submission', async () => {
  // Given the existing hub still holds running from before this start.
  // When start is accepted, its confirming read and then a long poll decide.
  const { state, seen } = await restartWithAHeldRunning(
    ['booting', 'running'], 'running', async (sandbox) => { await sandbox.start({ timeoutSeconds: 20 }) },
  )

  // Then a stale held target cannot finish the newly accepted start.
  expect(state).toBe('started')
  expect(seen).toEqual(['booting', 'running'])
})

it('start surfaces the failure read after a held started state', async () => {
  // Given a stale running report while the accepted start actually failed.
  // When the real hub returns its held target, the read must decide.
  const pending = restartWithAHeldRunning(
    ['failed'], 'running', async (sandbox) => { await sandbox.start({ timeoutSeconds: 20 }) },
  )

  // Then start does not report the pre-submission success.
  await expect(pending).rejects.toMatchObject({ state: 'error', rawState: 'failed', operation: 'start' })
})

// The hub holds `stopped` (as it can hold the stop of the restart itself when
// a read decided the phase before), so the last phase's wait rejects at once
// on it, and the read that confirms it decides.
it.each([
  { refused: '403', errorClass: ForbiddenError },
  { refused: '404', errorClass: NotFoundError },
])('throws a $refused read of a held stopped as itself', async ({ refused, errorClass }) => {
  const error = await restartWithAHeldRunning([refused], 'stopped', lastPhaseRun).catch((failure: unknown) => failure)

  expect(error).toBeInstanceOf(errorClass)
  expect(error).not.toBeInstanceOf(SandboxTerminalStateError)
})

it('reads past a held stopped whose read fails transiently', async () => {
  const { state, seen } = await restartWithAHeldRunning(['503', 'booting', 'running'], 'stopped', lastPhaseRun)

  expect(state).toBe('started')
  expect(seen).toEqual(['503', 'booting', 'running'])
})

it('throws a held stopped a read confirms', async () => {
  const error = await restartWithAHeldRunning(['booting', 'stopped'], 'stopped', lastPhaseRun).catch((failure: unknown) => failure)

  expect(error).toBeInstanceOf(SandboxTerminalStateError)
  expect((error as SandboxTerminalStateError).state).toBe('stopped')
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
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { earlyProbeMs: 60_000, noFrameTimeoutMs: 60_000, clientPingAfterMs: 60_000 })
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

it('throws a live terminal event whose confirming read fails, without polling on', async () => {
  // Events received during each step (none held from before it): stopping,
  // booting, then stopped once the start began. The read that confirms
  // stopped fails (503): as for any wait, the event's state is the outcome.
  const id = 'abc-regiona'
  const answers = ['503', 'running']
  const seen: string[] = []
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data: { ticket: 't0k3n', expires_in_ms: 30_000, subprotocol: 'daytona.events.v1' }, headers: {} }
    return { data: { id, status: 'stopping' }, headers: {} }
  })
  jest.spyOn(api, 'get').mockImplementation(async () => {
    const status = answers.length > 1 ? answers.shift()! : answers[0]!
    seen.push(status)
    const failure = FAILED_READS[status]
    if (failure !== undefined) throw failure()
    return { data: { ...detail(status), id } }
  })
  const socket = new FakeSocket()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true, reconcileIntervalMs: 0 }, (() => socket) as never, api, { earlyProbeMs: 60_000, noFrameTimeoutMs: 60_000, clientPingAfterMs: 60_000 })
  const background = hub
    .wait(id, targetPredicate(new Set<SandboxState>(['destroyed']), new Set<SandboxState>()), { timeout: 0 })
    .catch(() => undefined)
  try {
    await drain()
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
    expect(seen).toEqual(['503'])
  } finally {
    await hub.detach()
    await background
  }
})
