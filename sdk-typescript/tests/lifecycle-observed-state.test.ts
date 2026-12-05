/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { WaitHub } from '../src/v2/events'
import { createHttpClient } from '../src/v2/http'
import { ClientClosedError, ConnectionError, NotFoundError, RequestTimeoutError, SandboxTerminalStateError } from '../src/v2/errors/DaytonaError'
import type { SandboxInfo } from '../src/v2/types'
import { createSandbox } from './helpers/sandbox'
import { createSandbox as createSandboxRequest } from '../src/v2/clientCreate'

const eventsSetting = process.env.DAYTONA_SANDBOX_EVENTS
beforeEach(() => { delete process.env.DAYTONA_SANDBOX_EVENTS })
afterEach(() => {
  if (eventsSetting === undefined) delete process.env.DAYTONA_SANDBOX_EVENTS
  else process.env.DAYTONA_SANDBOX_EVENTS = eventsSetting
  jest.restoreAllMocks()
  jest.useRealTimers()
})

// Only a macOS start or resume reads the sandbox after the events hub reports
// its target (the boot mode and the reservation change); the other waits read
// nothing after it (tests/wait-target-revalidation.test.ts).
const MACOS: SandboxInfo = { sandboxId: 'sbx', sandboxClass: 'macos', rawSandboxClass: 'macos' }

function macosDetail(status: string, extra: { readonly mac_boot_mode?: string } = {}) {
  return { data: { id: 'sbx', class: 'macos', status, name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [], ...extra } }
}

it.each(['start', 'resume'] as const)('preserves observed started when the final macOS %s metadata refresh fails', async (method) => {
  // Given an event-backed target observation and an unavailable detail read.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  jest.spyOn(api, 'post').mockResolvedValue({ data: {} })
  const get = jest.spyOn(api, 'get')
  if (method === 'start') get.mockResolvedValueOnce(macosDetail('stopped'))
  get.mockRejectedValue(new ConnectionError('refresh unavailable'))
  const sandbox = createSandbox(MACOS, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When the lifecycle wait observes its target.
  await sandbox[method]()
  // Then the observed success survives a failed refresh without retry.
  expect(sandbox.state).toBe('started')
  expect(get).toHaveBeenCalledTimes(method === 'start' ? 2 : 1)
})

it('keeps the state a successful macOS refresh reads after the hub observed the target', async () => {
  // Given an event-backed target observation and a detail read showing a later state.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  jest.spyOn(api, 'post').mockResolvedValue({ data: {} })
  jest.spyOn(api, 'get')
    .mockResolvedValueOnce(macosDetail('stopping'))
    .mockResolvedValue(macosDetail('running', { mac_boot_mode: 'warm' }))
  const sandbox = createSandbox(MACOS, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When the resume's wait resolves and the refresh succeeds.
  await sandbox.resume()
  // Then the handle reports what the server said last, not the event-time
  // state; a read outside the targets kept the wait going until one showed a target.
  expect([sandbox.state, sandbox.rawState, sandbox.macBootMode]).toEqual(['started', 'running', 'warm'])
})

const TERMINAL_REPORTS = [
  { path: 'same state', before: { state: 'error', rawState: 'failed', error: 'the guest crashed' }, frameReason: undefined, kept: undefined },
  { path: 'other wire status', before: { state: 'error', rawState: 'lost', error: 'the host went away' }, frameReason: undefined, kept: undefined },
  { path: 'other state', before: { state: 'started', rawState: 'running', error: 'an earlier failure' }, frameReason: undefined, kept: undefined },
  { path: 'frame message', before: { state: 'error', rawState: 'failed', error: 'an earlier failure' }, frameReason: 'the guest crashed', kept: 'the guest crashed' },
] as const

describe.each([
  // A live frame: the waiter observes it, then the hub rejects.
  { source: 'live frame', observed: true },
  // The state the hub holds: no waiter observes it.
  { source: 'held state', observed: false },
])('a terminal report from a $source', ({ observed }) => {
  it.each(TERMINAL_REPORTS)('takes the frame\'s error message verbatim ($path)', async ({ before, frameReason, kept }) => {
    // Given a report of `error` the hub confirmed (with its confirming read).
    const api = createHttpClient('http://api.invalid')
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
    jest.spyOn(hub, 'wait').mockImplementation(async (_id, _predicate, options) => {
      if (observed) options!.onObserved!({ state: 'error', rawState: 'failed', reason: frameReason })
      throw new SandboxTerminalStateError('sbx', 'error', { rawState: 'failed', reason: frameReason })
    })
    const get = jest.spyOn(api, 'get')
    const sandbox = createSandbox({ sandboxId: 'sbx', sandboxClass: 'linux', ...before }, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    // When the wait ends on the report: no read follows it.
    await expect(sandbox.wait({ timeoutSeconds: 5 })).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect(get).not.toHaveBeenCalled()
    // Then the frame's message, or its absence, replaces the handle's.
    expect([sandbox.state, sandbox.rawState, sandbox.error]).toEqual(['error', 'failed', kept])
  })
})

it('a target event without a message clears one read with the same state', async () => {
  // Given a handle read as started with a message the server has since cleared.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  const get = jest.spyOn(api, 'get')
  const sandbox = createSandbox({ sandboxId: 'sbx', sandboxClass: 'linux', state: 'started', rawState: 'running', error: 'an earlier failure' }, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When a started event without a message decides the wait.
  await sandbox.wait({ timeoutSeconds: 5 })
  // Then the message is cleared, with no read.
  expect([sandbox.state, sandbox.rawState, sandbox.error]).toEqual(['started', 'running', undefined])
  expect(get).not.toHaveBeenCalled()
})

it('a sandbox gone in a delete drops an error message read with another state', async () => {
  // Given a delete whose wait finds the sandbox gone.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockRejectedValue(new NotFoundError('gone', { statusCode: 404, code: 'NOT_FOUND', source: 'SDK' }))
  jest.spyOn(api, 'delete').mockResolvedValue({ data: {}, headers: {} })
  const sandbox = createSandbox({ sandboxId: 'sbx', sandboxClass: 'linux', state: 'started', rawState: 'running', error: 'an earlier failure' }, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When the delete completes.
  await sandbox.delete({ timeoutSeconds: 5 })
  // Then the handle is destroyed with no message.
  expect([sandbox.state, sandbox.rawState, sandbox.error]).toEqual(['destroyed', 'deleted', undefined])
})

it.each(['linux', 'macos'] as const)('a %s resume whose class a read during the wait learned reads after the target only for macOS', async (sandboxClass) => {
  // Given a handle built from an id alone, and an events wait whose batched read reports the class.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockImplementation(async (_id, _predicate, options) => {
    const read = { id: 'sbx', class: sandboxClass, status: 'booting', name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] }
    options!.onObserved!({ state: 'starting', rawState: 'booting', detail: read as never })
    const frame = { state: 'started', rawState: 'running' } as const
    options!.onObserved!(frame)
    return frame
  })
  jest.spyOn(api, 'post').mockResolvedValue({ data: {}, headers: {} })
  const get = jest.spyOn(api, 'get')
    .mockResolvedValue({ data: { id: 'sbx', class: sandboxClass, status: 'running', name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] } })
  const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  expect(sandbox.sandboxClass).toBeUndefined()
  // When the resume's wait ends on the events report.
  await sandbox.resume({ timeoutSeconds: 30 })
  // Then for macOS one read after the report, and none otherwise.
  expect(sandbox.state).toBe('started')
  expect(get).toHaveBeenCalledTimes(sandboxClass === 'macos' ? 1 : 0)
})

it('does not refresh or time out when the hub observes its target at the deadline', async () => {
  // Given an event arriving exactly at the caller's deadline.
  jest.useFakeTimers({ now: 0 })
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockImplementation(async () => {
    jest.setSystemTime(1000)
    return { state: 'started', rawState: 'running' }
  })
  const get = jest.spyOn(api, 'get')
  const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When waiting for the observed target.
  const result = await sandbox.wait({ timeoutSeconds: 1 })
  // Then target observation wins over budget exhaustion.
  expect(result.state).toBe('started')
  expect(get).not.toHaveBeenCalled()
})

it('propagates programming errors from the post-observation macOS refresh', async () => {
  // Given a successful state observation followed by a bug in the refresh.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  jest.spyOn(api, 'post').mockResolvedValue({ data: {} })
  const error = new TypeError('bug')
  jest.spyOn(api, 'get').mockRejectedValue(error)
  const sandbox = createSandbox(MACOS, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When refreshing observed metadata.
  const pending = sandbox.resume()
  // Then a programming error is not hidden as a transport failure.
  await expect(pending).rejects.toBe(error)
})

it('holds a sandbox wait for its budget, not the shorter request timeout', async () => {
  // Given a shorter request timeout than the sandbox wait budget.
  const api = createHttpClient('http://api.invalid', undefined, 20)
  const get = jest.spyOn(api, 'get').mockRejectedValue(new RequestTimeoutError('server timeout'))
  const sandbox = createSandbox('sbx', api)
  // When the wait sends a long-poll request.
  const pending = sandbox.wait({ timeoutSeconds: 2 })
  // Then the hold and the read are the wait budget, never the 20 ms request timeout.
  await expect(pending).rejects.toBeInstanceOf(RequestTimeoutError)
  const [, config] = get.mock.calls[0] ?? []
  const hold: unknown = (config?.params as { readonly timeout_ms?: unknown } | undefined)?.timeout_ms
  expect(hold).toBeGreaterThan(1_000)
  expect(hold).toBeLessThanOrEqual(2_000)
  expect(config?.timeout).toBeGreaterThan(1_000)
  expect(config?.timeout).toBeLessThanOrEqual(2_000)
})

it.each(['linux', 'macos'] as const)('a %s create whose wait sees started reads after the target only for macOS', async (sandboxClass) => {
  // Given a create answered pending and an events wait that reports started.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', class: sandboxClass, status: 'pending', wait_cap_seconds: 0 }, headers: {} })
  const get = jest.spyOn(api, 'get')
    .mockResolvedValue({ data: { ...macosDetail('running').data, class: sandboxClass, reservation_id: 'r1' }, headers: {} })
  // When the create's wait ends on the events report.
  const sandbox = await createSandboxRequest(
    { api, buildSandbox: (source, options) => createSandbox(source, api, undefined, 'key', undefined, options, undefined, undefined, hub) },
    { path: `/sandboxes${sandboxClass === 'macos' ? '/macos' : ''}`, body: { wait_seconds: 30 }, metadata: { autoDelete: false, waitSeconds: 30, image: 'img', sandboxClass } },
  )
  // Then for macOS one read after the report fills in the reservation, and none otherwise.
  expect(sandbox.state).toBe('started')
  expect(get).toHaveBeenCalledTimes(sandboxClass === 'macos' ? 1 : 0)
  expect(sandbox.reservationId).toBe(sandboxClass === 'macos' ? 'r1' : undefined)
})

it.each(['started', 'stopped'] as const)('a macOS fork whose wait sees %s reads after the target only when it is started', async (target) => {
  // Given a macOS source read running (a fork that comes up started) or
  // stopped (a fork that stays stopped), and an events wait that reports it.
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: target, rawState: target === 'started' ? 'running' : 'stopped' })
  jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'f', forked_from: 'sbx', status: 'pending' }, headers: {} })
  const fork = (status: string, extra: Record<string, unknown> = {}) => ({ data: { ...macosDetail(status).data, id: 'f', ...extra }, headers: {} })
  const get = jest.spyOn(api, 'get')
    .mockResolvedValueOnce({ ...macosDetail(target === 'started' ? 'running' : 'stopped'), headers: {} })
    .mockResolvedValueOnce(fork('pending'))
    .mockResolvedValue(fork('running', { reservation_id: 'r1' }))
  const sandbox = createSandbox(MACOS, api, undefined, 'key', undefined, {}, undefined, undefined, hub)
  // When the fork's wait ends on the events report.
  const forked = await sandbox.fork({ waitSeconds: 30 })
  // Then a fork that came up started is read once more; a stopped one is not.
  expect(forked.state).toBe(target)
  expect(get).toHaveBeenCalledTimes(target === 'started' ? 3 : 2)
  expect(forked.reservationId).toBe(target === 'started' ? 'r1' : undefined)
})

it('a start that finds the sandbox already started still ends with a close that began during its read', async () => {
  // Given a close that begins while start's first read is on the wire, and a
  // sandbox that read shows started (so start needs nothing more).
  const api = createHttpClient('http://api.invalid')
  const closing = new AbortController()
  jest.spyOn(api, 'get').mockImplementation(async () => {
    closing.abort()
    return macosDetail('running')
  })
  const post = jest.spyOn(api, 'post')
  const sandbox = createSandbox(MACOS, api, undefined, 'key', undefined, {}, undefined, { closed: closing.signal })
  // When start returns, then the close wins over the no-op success.
  await expect(sandbox.start({ timeoutSeconds: 5 })).rejects.toBeInstanceOf(ClientClosedError)
  expect(post).not.toHaveBeenCalled()
})

it.each(['answers', 'fails'] as const)('a macOS start whose settling wait sees started succeeds when its read after the target spends the budget (%s)', async (read) => {
  // Given a macOS start that finds the sandbox stopping, a settling wait the
  // events hub ends on started, and a read after the target that is still on
  // the wire when the budget runs out.
  jest.useFakeTimers({ now: 0 })
  const api = createHttpClient('http://api.invalid')
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  const post = jest.spyOn(api, 'post')
  const get = jest.spyOn(api, 'get')
    .mockResolvedValueOnce(macosDetail('stopping'))
    .mockImplementationOnce(async () => {
      jest.setSystemTime(60_000)
      if (read === 'fails') throw new ConnectionError('refresh unavailable')
      return macosDetail('running', { mac_boot_mode: 'warm' })
    })
  const sandbox = createSandbox(MACOS, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
  // When the start runs with a 30 s budget.
  await sandbox.start({ timeoutSeconds: 30 })
  // Then the observed target is the success: no timeout, no start request.
  expect(sandbox.state).toBe('started')
  expect(get).toHaveBeenCalledTimes(2)
  expect(post).not.toHaveBeenCalled()
  expect(sandbox.macBootMode).toBe(read === 'answers' ? 'warm' : undefined)
})

it('a close during the read after a macOS settling wait saw started wins', async () => {
  // Given a macOS start that finds the sandbox stopping, a settling wait the
  // events hub ends on started, and a close that begins while the read after
  // the target is on the wire (whose answer still arrives).
  const api = createHttpClient('http://api.invalid')
  const closing = new AbortController()
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  jest.spyOn(hub, 'wait').mockResolvedValue({ state: 'started', rawState: 'running' })
  const post = jest.spyOn(api, 'post')
  jest.spyOn(api, 'get')
    .mockResolvedValueOnce(macosDetail('stopping'))
    .mockImplementationOnce(async () => {
      closing.abort()
      return macosDetail('running')
    })
  const sandbox = createSandbox(MACOS, api, undefined, 'key', undefined, {}, undefined, { closed: closing.signal }, hub)
  // When / Then: the close wins over the observed success.
  await expect(sandbox.start({ timeoutSeconds: 30 })).rejects.toBeInstanceOf(ClientClosedError)
  expect(post).not.toHaveBeenCalled()
})
