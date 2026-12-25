/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Queue deadlines: QueueTimeoutError, the wake wait after an accepted start,
// resume or restart, and the image build queue.

import * as root from '../src/index'
import * as v2 from '../src/v2/index'
import { ClientClosedError, ImageBuilder, ImageBuildTimeoutError, QueueTimeoutError, RequestTimeoutError, SandboxTerminalStateError } from '../src/v2/index'
import { createHttpClient } from '../src/v2/http'
import { WaitHub, targetPredicate, terminalError } from '../src/v2/events'
import type { Predicate, WaitOutcome } from '../src/v2/events'
import { createDaytonaError } from '../src/v2/errors/DaytonaError'
import { RESUME_TERMINAL_STATES, waitForSandboxState } from '../src/v2/sandboxWait'
import type { SandboxWaitContext } from '../src/v2/sandboxWait'
import { createSandbox } from './helpers/sandbox'
import { clientAt } from './helpers/client'
import { jsonBody, startFakeApi } from './networkPolicyTestServer'

const TIMEOUT_AT = '2026-12-22T10:00:00Z'
const detail = { id: 'sbx', name: 'sbx', class: 'linux', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] }

function read(status: string, extra: Record<string, unknown> = {}) {
  return { data: { ...detail, status, ...extra }, headers: {} }
}

const QUEUE_TIMED_OUT = 'start was not placed on any runner within 300 s; the sandbox is stopped again, retry the start'

afterEach(() => { jest.restoreAllMocks() })

describe('QueueTimeoutError', () => {
  it('is a SandboxTerminalStateError and a timeout, 409 CONFLICT from the SDK', () => {
    const error = new QueueTimeoutError('sbx', 'stopped', { rawState: 'stopped', reason: 'QUEUE_TIMEOUT', operation: 'start', timeoutAt: TIMEOUT_AT })
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).toBeInstanceOf(v2.ConflictError)
    expect(error).toBeInstanceOf(v2.DaytonaErrorV2)
    expect(error).toBeInstanceOf(root.DaytonaTimeoutError)
    expect(error).toBeInstanceOf(root.DaytonaConflictError)
    expect(error).toMatchObject({
      name: 'QueueTimeoutError', sandboxId: 'sbx', state: 'stopped', rawState: 'stopped', reason: 'QUEUE_TIMEOUT',
      operation: 'start', timeoutAt: TIMEOUT_AT, statusCode: 409, code: 'CONFLICT', source: 'SDK',
      message: 'start of sandbox sbx timed out in the queue; the sandbox is stopped',
    })
    // A plain SandboxTerminalStateError is no queue timeout.
    expect(new SandboxTerminalStateError('sbx', 'error')).not.toBeInstanceOf(QueueTimeoutError)
    expect(new SandboxTerminalStateError('sbx', 'error')).not.toBeInstanceOf(root.DaytonaTimeoutError)
  })

  it.each([
    [undefined, 'create of sandbox sbx timed out in the queue (queue_timed_out)'],
    ['create', 'create of sandbox sbx timed out in the queue (queue_timed_out)'],
    ['resume', 'resume of sandbox sbx timed out in the queue; the sandbox is paused'],
    ['restart', 'restart of sandbox sbx timed out in the queue; the sandbox is paused'],
  ] as const)('names the %s operation in its message', (operation, message) => {
    const state = operation === undefined || operation === 'create' ? 'error' : 'paused'
    const error = new QueueTimeoutError('sbx', state, { operation })
    expect(error.message).toBe(message)
    expect(error.timeoutAt).toBeUndefined()
  })

  it('ImageBuildTimeoutError carries the reason', () => {
    expect(new ImageBuildTimeoutError('x', { imageId: 'img_1', reason: 'queue_timed_out' })).toMatchObject({ imageId: 'img_1', reason: 'queue_timed_out' })
    expect(new ImageBuildTimeoutError('x').reason).toBeUndefined()
  })
})

describe('create: a sandbox never placed before its create deadline', () => {
  it.each([0, 5])('throws QueueTimeoutError from the create response (waitSeconds %i)', async (waitSeconds) => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'failed', error: 'queue_timed_out', create_timeout_at: TIMEOUT_AT, wait_cap_seconds: waitSeconds } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const pending = client.v2.create({ waitSeconds })
      await expect(pending).rejects.toBeInstanceOf(QueueTimeoutError)
      await expect(pending).rejects.toMatchObject({
        sandboxId: 'sbx', operation: 'create', state: 'error', rawState: 'failed', reason: 'queue_timed_out', timeoutAt: TIMEOUT_AT,
        message: 'create of sandbox sbx timed out in the queue (queue_timed_out)',
      })
      expect(api.requests).toHaveLength(1)
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('throws QueueTimeoutError for an idempotent replay of the timed-out create', async () => {
    // The same key returns the failed sandbox, answered 200.
    const api = await startFakeApi([
      { status: 200, body: { id: 'sbx', status: 'failed', error: 'queue_timed_out' } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const pending = client.v2.create({ waitSeconds: 0, idempotencyKey: 'key-1' })
      await expect(pending).rejects.toBeInstanceOf(QueueTimeoutError)
      await expect(pending).rejects.toMatchObject({ timeoutAt: undefined, reason: 'queue_timed_out' })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('throws QueueTimeoutError when the wait reads it', async () => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'queued', wait_cap_seconds: 0, create_timeout_at: TIMEOUT_AT } },
      { status: 200, body: { ...detail, status: 'failed', error: 'queue_timed_out' } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const pending = client.v2.create({ waitSeconds: 5 })
      await expect(pending).rejects.toBeInstanceOf(QueueTimeoutError)
      await expect(pending).rejects.toMatchObject({ operation: 'create', state: 'error', rawState: 'failed', reason: 'queue_timed_out', timeoutAt: TIMEOUT_AT })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(['boot_timed_out', 'image_build_timed_out'])('keeps SandboxTerminalStateError for %s', async (reason) => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'failed', error: reason } },
      { status: 202, body: { id: 'sbx', status: 'pending', wait_cap_seconds: 0 } },
      { status: 200, body: { ...detail, status: 'failed', error: reason } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      for (const waitSeconds of [0, 5]) {
        const error: unknown = await client.v2.create({ waitSeconds }).catch((e: unknown) => e)
        expect(error).toBeInstanceOf(SandboxTerminalStateError)
        expect(error).not.toBeInstanceOf(QueueTimeoutError)
        expect(error).toMatchObject({ operation: 'create', state: 'error', rawState: 'failed', reason })
      }
    } finally {
      await client.close()
      await api.close()
    }
  })
})

describe('start, resume and restart: the wake wait', () => {
  function sandboxWith(postData: unknown, reads: ReturnType<typeof read>[]) {
    const api = createHttpClient('http://api.invalid')
    const post = jest.spyOn(api, 'post').mockResolvedValue({ data: postData, headers: {} })
    const get = jest.spyOn(api, 'get')
    for (const r of reads) get.mockResolvedValueOnce(r)
    return { sandbox: createSandbox('sbx', api), post, get }
  }
  const accepted = { id: 'sbx', status: 'starting', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }

  it('ends at started, ignoring a stale QUEUE_TIMEOUT from before the accepted start', async () => {
    const { sandbox, get } = sandboxWith(accepted, [
      read('stopped', { version: 9, start_pending: false, last_error: 'QUEUE_TIMEOUT' }),
      read('running', { version: 12, start_pending: false, last_error: null }),
    ])
    await sandbox.start({ timeoutSeconds: 10 })
    expect(get).toHaveBeenCalledTimes(2)
    expect(sandbox).toMatchObject({ state: 'started', startPending: false, lastError: undefined, rawLastError: undefined })
  })

  it('keeps waiting through stopped with a start pending (a start not placed yet)', async () => {
    const { sandbox, get } = sandboxWith(accepted, [
      read('stopped', { version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }),
      read('running', { version: 11, start_pending: false }),
    ])
    const pending = sandbox.resume({ timeoutSeconds: 10 })
    await expect(pending).resolves.toBeUndefined()
    expect(get).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['start', 'stopped'], ['resume', 'paused'],
  ] as const)('%s throws QueueTimeoutError when a read shows QUEUE_TIMEOUT', async (method, status) => {
    const { sandbox } = sandboxWith(accepted, [
      read(status, { version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }),
    ])
    expect(sandbox.startPending).toBe(false)
    const error: unknown = await sandbox[method]({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(QueueTimeoutError)
    expect(error).toMatchObject({
      sandboxId: 'sbx', operation: method, state: status, rawState: status, reason: QUEUE_TIMED_OUT, timeoutAt: TIMEOUT_AT,
      message: `${method} of sandbox sbx timed out in the queue; the sandbox is ${status}`,
    })
    expect(sandbox).toMatchObject({ state: status, startPending: false, lastError: 'QUEUE_TIMEOUT', rawLastError: 'QUEUE_TIMEOUT', startTimeoutAt: undefined })
  })

  it.each([
    ['a null last_error clears', { lastErrorSent: true }, undefined],
    ['a frame without last_error keeps', {}, 'QUEUE_TIMEOUT'],
  ] as const)('%s the cached last error of the handle', async (_kind, wake, expected) => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'starting' }, headers: {} })
    const frames: WaitOutcome[] = [
      { state: 'stopped', rawState: 'stopped', startPending: false, lastError: 'QUEUE_TIMEOUT', lastErrorSent: true },
      { state: 'started', rawState: 'running', ...wake },
    ]
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, _predicate: unknown, options: { onObserved?: (o: WaitOutcome) => void }) => {
        for (const frame of frames) options.onObserved?.(frame)
        return frames[frames.length - 1]
      },
    } as unknown as WaitHub
    const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await sandbox.start({ timeoutSeconds: 10 })
    expect(sandbox.rawLastError).toBe(expected)
  })

  it('throws SandboxTerminalStateError with the error text when the start ended for another reason', async () => {
    const { sandbox } = sandboxWith(accepted, [
      read('stopped', { version: 11, start_pending: false, error: 'the start was cancelled' }),
    ])
    const error: unknown = await sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).not.toBeInstanceOf(QueueTimeoutError)
    expect(error).toMatchObject({ operation: 'start', state: 'stopped', reason: 'the start was cancelled' })
  })

  it('an unknown last_error reads unknown, with the wire value kept', async () => {
    const { sandbox } = sandboxWith(accepted, [read('stopped', { version: 11, start_pending: false, last_error: 'SOMETHING_NEW', error: 'x' })])
    await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect(sandbox.lastError).toBe('unknown')
    expect(sandbox.rawLastError).toBe('SOMETHING_NEW')
  })

  it('a spent budget names the pending start and stop()', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }))
    const sandbox = createSandbox('sbx', api)
    const error: unknown = await sandbox.start({ timeoutSeconds: 1 }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(RequestTimeoutError)
    expect(error).not.toBeInstanceOf(QueueTimeoutError)
    expect(error).toMatchObject({
      statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK',
      message: 'sandbox sbx is still waiting to start; it will start when capacity frees up, or call stop() to cancel',
    })
    expect(sandbox).toMatchObject({ startPending: true, startTimeoutAt: TIMEOUT_AT })
  })

  it('an answer without a version keeps the old wait: stopped is no failure and the old timeout message stands', async () => {
    const api = createHttpClient('http://api.invalid')
    const post = jest.spyOn(api, 'post').mockResolvedValue({ data: {}, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { start_pending: false, last_error: 'QUEUE_TIMEOUT' }))
    const sandbox = createSandbox('sbx', api)
    const error: unknown = await sandbox.start({ timeoutSeconds: 1 }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(RequestTimeoutError)
    expect(error).toMatchObject({ message: 'sandbox failed to reach the requested state before timeout' })
    // No body: the request is today's, byte for byte.
    expect(post).toHaveBeenCalledWith('/sandboxes/sbx/start')
  })

  it('an answer without a version keeps resume failing on stopped', async () => {
    const { sandbox } = sandboxWith({ id: 'sbx', status: 'resuming' }, [read('stopped', { start_pending: true })])
    const error: unknown = await sandbox.resume({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).not.toBeInstanceOf(QueueTimeoutError)
  })

  it.each([
    [{ version: 'ten' }], [{ version: -1 }], [{ version: 1.5 }], ['not json'], [null],
  ])('a malformed answer (%j) is an answer without a version', async (data) => {
    const { sandbox } = sandboxWith(data, [read('running', { version: 1 })])
    await expect(sandbox.start({ timeoutSeconds: 10 })).resolves.toBeUndefined()
    expect(sandbox.startTimeoutAt).toBeUndefined()
  })

  it.each(['start', 'resume', 'restart'] as const)('%s sends queue_timeout_seconds only when passed', async (method) => {
    const { sandbox, post } = sandboxWith({ id: 'sbx', status: 'stopping', version: 3 }, [read('running', { version: 4 }), read('running', { version: 5 })])
    await sandbox[method]({ timeoutSeconds: 10, queueTimeoutSeconds: 30 })
    expect(post).toHaveBeenLastCalledWith(`/sandboxes/sbx/${method}`, { queue_timeout_seconds: 30 })
    await sandbox[method]({ timeoutSeconds: 10 })
    expect(post).toHaveBeenLastCalledWith(`/sandboxes/sbx/${method}`)
  })

  it.each([-1, 0])('passes queueTimeoutSeconds %i through for the server to judge', async (seconds) => {
    const { sandbox, post } = sandboxWith(accepted, [read('running', { version: 11 })])
    await sandbox.start({ queueTimeoutSeconds: seconds })
    expect(post).toHaveBeenCalledWith('/sandboxes/sbx/start', { queue_timeout_seconds: seconds })
  })

  it.each([-2, 1.5, Number.NaN, '30'])('refuses queueTimeoutSeconds %p before any request', async (seconds) => {
    const { sandbox, post } = sandboxWith(accepted, [])
    await expect(sandbox.start({ queueTimeoutSeconds: seconds as number })).rejects.toMatchObject({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK',
      message: 'queueTimeoutSeconds must be an integer from -1 (the server maximum) to 9007199254740991',
    })
    expect(post).not.toHaveBeenCalled()
  })

  it('refuses queueTimeoutSeconds on stop', async () => {
    const { sandbox, post } = sandboxWith({}, [])
    await expect(sandbox.stop({ queueTimeoutSeconds: 5 } as never)).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST' })
    expect(post).not.toHaveBeenCalled()
  })

  it("restart ignores the running from before the restart and waits through the stop's pending start", async () => {
    const { sandbox, get } = sandboxWith({ id: 'sbx', status: 'stopping', version: 10, start_pending: true }, [
      read('running', { version: 9, start_pending: false }),
      read('stopped', { version: 11, start_pending: true }),
      read('running', { version: 13, start_pending: false }),
    ])
    await sandbox.restart({ timeoutSeconds: 10 })
    expect(get).toHaveBeenCalledTimes(3)
    expect(sandbox.state).toBe('started')
  })

  it('a fenced restart takes no unversioned running for its first step', async () => {
    const { sandbox, get } = sandboxWith({ id: 'sbx', status: 'stopping', version: 10, start_pending: true }, [
      // A server mid-rollout: this running may be the one before the restart.
      read('running'),
      read('stopping', { version: 11 }),
      read('running', { version: 13, start_pending: false }),
    ])
    await sandbox.restart({ timeoutSeconds: 10 })
    expect(get).toHaveBeenCalledTimes(3)
    expect(sandbox.state).toBe('started')
  })

  it('restart throws QueueTimeoutError when its start timed out in the queue', async () => {
    const { sandbox } = sandboxWith({ id: 'sbx', status: 'stopping', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }, [
      read('stopped', { version: 12, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }),
    ])
    const error: unknown = await sandbox.restart({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(QueueTimeoutError)
    expect(error).toMatchObject({ operation: 'restart', state: 'stopped', timeoutAt: TIMEOUT_AT, message: 'restart of sandbox sbx timed out in the queue; the sandbox is stopped' })
  })

  it('a restart answer without a status throws and leaves the handle as it was', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', version: 12, start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} })
    const get = jest.spyOn(api, 'get')
    const sandbox = createSandbox({ ...detail, status: 'stopped', version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT' } as never, api)
    const error: unknown = await sandbox.restart({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect(get).not.toHaveBeenCalled()
    expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual([false, undefined, 'QUEUE_TIMEOUT'])
  })

  it('a refresh exposes the wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 4, start_pending: true, start_timeout_at: TIMEOUT_AT, last_error: null }))
    const sandbox = createSandbox('sbx', api)
    expect(sandbox).toMatchObject({ startPending: false, lastError: undefined, startTimeoutAt: undefined })
    await sandbox.refreshData()
    expect(sandbox).toMatchObject({ startPending: true, lastError: undefined, startTimeoutAt: TIMEOUT_AT })
    // The version stays internal.
    expect(Object.keys(sandbox.toJSON())).not.toContain('version')
  })

  it('batched reads decide a client wait by id', async () => {
    const api = await startFakeApi([
      { status: 202, body: accepted },
      { status: 200, body: { ...detail, status: 'stopped', version: 9, start_pending: false, last_error: 'QUEUE_TIMEOUT' } },
      { status: 200, body: { ...detail, status: 'stopped', version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const error: unknown = await client.v2.start('sbx', { timeoutSeconds: 20, queueTimeoutSeconds: 60 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ operation: 'start', state: 'stopped', reason: QUEUE_TIMED_OUT, timeoutAt: TIMEOUT_AT })
      expect(jsonBody(api.requests[0]!)).toEqual({ queue_timeout_seconds: 60 })
      expect(api.requests).toHaveLength(3)
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('a stale QUEUE_TIMEOUT read leaves the handle on the pending wake through a spent budget', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 9, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }))
    const sandbox = createSandbox({ ...detail, status: 'stopped', version: 8 }, api)
    const error: unknown = await sandbox.start({ timeoutSeconds: 1 }).catch((e: unknown) => e)
    expect(get).toHaveBeenCalled()
    expect(error).toBeInstanceOf(RequestTimeoutError)
    expect(error).toMatchObject({ message: 'sandbox sbx is still waiting to start; it will start when capacity frees up, or call stop() to cancel' })
    expect(sandbox).toMatchObject({ startPending: true, startTimeoutAt: TIMEOUT_AT, lastError: undefined, rawLastError: undefined, error: undefined })
  })

  it('keeps an empty last_error verbatim', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 4, last_error: '' }))
    const sandbox = createSandbox('sbx', api)
    await sandbox.refreshData()
    expect(sandbox.rawLastError).toBe('')
    expect(sandbox.lastError).toBe('unknown')
  })

  it.each([-1, 1.5, 2 ** 53, '3'])('refuses a sandbox read whose version is %p', async (version) => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('running', { version }))
    const sandbox = createSandbox('sbx', api)
    await expect(sandbox.refreshData()).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  })
})

describe('capacity refusals, stop and retry hints around a queued wake', () => {
  const accepted = { id: 'sbx', status: 'starting', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }

  it.each(['start', 'resume'] as const)('%s retries a 503, sending queue_timeout_seconds on every attempt, and fences from the accepted answer', async (method) => {
    const api = createHttpClient('http://api.invalid')
    const post = jest.spyOn(api, 'post')
      .mockRejectedValueOnce(createDaytonaError('no runner free', 503, 'SERVICE_UNAVAILABLE', 'DAYTONA_API', { retryAfterMs: 0 }))
      .mockResolvedValueOnce({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get')
      .mockResolvedValueOnce(read(method === 'start' ? 'stopped' : 'paused', { version: 9, start_pending: false, last_error: 'QUEUE_TIMEOUT' }))
      .mockResolvedValueOnce(read('running', { version: 11, start_pending: false }))
    const sandbox = createSandbox('sbx', api)
    await sandbox[method]({ timeoutSeconds: 10, queueTimeoutSeconds: 30 })
    expect(post.mock.calls).toEqual([
      [`/sandboxes/sbx/${method}`, { queue_timeout_seconds: 30 }],
      [`/sandboxes/sbx/${method}`, { queue_timeout_seconds: 30 }],
    ])
    // The read older than the accepted answer's version decided nothing.
    expect(get).toHaveBeenCalledTimes(2)
    expect(sandbox.state).toBe('started')
  })

  it('a failed wait\'s older terminal report leaves a newer pending wake\'s fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => ({ data: url.endsWith('/pause') ? { id: 'sbx', status: 'pausing' } : accepted, headers: {} }))
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, predicate: Predicate) => {
        if (predicate.wake !== undefined) throw new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
        // The pause's late report: running, from before the queued start.
        throw terminalError('sbx', predicate, { state: 'started', rawState: 'running', version: 5 })
      },
    } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'running' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
    await expect(sandbox.pause({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['started', true, TIMEOUT_AT])
  })

  it.each([
    ['an explicit null', { lastErrorSent: true }, undefined],
    ['a code', { lastError: 'QUEUE_TIMEOUT', lastErrorSent: true }, 'QUEUE_TIMEOUT'],
    ['no last_error at all', {}, 'QUEUE_TIMEOUT'],
  ] as const)('a queue timeout leaves the handle the last_error its observation named: %s', async (_kind, fields, expected) => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, predicate: Predicate) => {
        throw terminalError('sbx', predicate, { state: 'stopped', rawState: 'stopped', version: 11, startPending: false, cause: 'start_timed_out', ...fields })
      },
    } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'stopped', last_error: 'NO_CAPACITY' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(QueueTimeoutError)
    expect([sandbox.startPending, sandbox.lastError]).toEqual([false, expected])
  })

  it('a fenced macOS start reads unheld, after the events report too', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get')
      // The read after the reported target lags; the next shows it running.
      .mockResolvedValueOnce(read('stopped', { class: 'macos', version: 10, start_pending: true }))
      .mockResolvedValueOnce(read('running', { class: 'macos', version: 11, start_pending: false }))
    const frame: WaitOutcome = { state: 'started', rawState: 'running', version: 11 }
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, _predicate: unknown, options: { onObserved?: (o: WaitOutcome) => void }) => {
        options.onObserved?.(frame)
        return frame
      },
    } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, class: 'macos', status: 'stopped' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await sandbox.start({ timeoutSeconds: 10 })
    expect(get).toHaveBeenCalledTimes(2)
    expect(get.mock.calls.map((call) => (call[1] as { params?: unknown } | undefined)?.params)).toEqual([undefined, undefined])
  })

  it('a fenced resume reads unheld: a hold for running would miss the return to paused', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get')
      .mockResolvedValueOnce(read('paused', { version: 10, start_pending: true }))
      .mockResolvedValueOnce(read('paused', { version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }))
    const sandbox = createSandbox('sbx', api)
    await expect(sandbox.resume({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(QueueTimeoutError)
    expect(get.mock.calls.map((call) => (call[1] as { params?: unknown } | undefined)?.params)).toEqual([undefined, undefined])
  })

  it('with the events stream off, fenced waits on five sandboxes share unheld batch-wait rounds, decided by the items\' wake fields', async () => {
    const ids = ['s1-regiona', 's2-regiona', 's3-regiona', 's4-regiona', 's5-regiona']
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => ({ data: { ...accepted, id: url.split('/')[2] }, headers: {} }))
    let round = 0
    const get = jest.spyOn(api, 'get').mockImplementation(async (url: string, config?: { params?: unknown }) => {
      if (url !== '/sandboxes/batch-wait') throw new Error(`a fenced wait read ${url}`)
      round++
      // First round: still queued; then the queue timeout.
      const fields = round === 1
        ? { status: 'stopped', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }
        : { status: 'stopped', version: 11, start_pending: false, start_timeout_at: null, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }
      // Only the sandboxes the request names are answered.
      const asked = String((config?.params as { ids?: unknown } | undefined)?.ids ?? '').split(',').filter((id) => id !== '')
      return { data: { sandboxes: asked.map((id) => ({ ...detail, id, ...fields })) }, headers: {} }
    })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api, { batchMinIntervalMs: 10 })
    try {
      const sandboxes = ids.map((id) => createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub))
      const errors = await Promise.all(sandboxes.map((sandbox) => sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)))
      for (const error of errors) expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(get.mock.calls.length).toBe(2)
      for (const call of get.mock.calls) {
        expect(call[0]).toBe('/sandboxes/batch-wait')
        const params = (call[1] as { params?: { ids?: unknown; wait?: unknown } }).params
        expect(params?.wait).toBeUndefined()
        // Each round carries every waiting sandbox.
        expect(String(params?.ids).split(',').sort()).toEqual([...ids].sort())
      }
      for (const sandbox of sandboxes) expect([sandbox.startPending, sandbox.lastError]).toEqual([false, 'QUEUE_TIMEOUT'])
    } finally { await hub.detach() }
  })

  it.each([
    // An older server: the item carries no start_pending.
    ['an item without start_pending', { version: 11 }],
    // The server could not version the item.
    ['an item at version 0', { version: 0, start_pending: false, last_error: 'QUEUE_TIMEOUT' }],
  ])('with the events stream off, a fenced resume reads plainly after %s', async (_kind, fields) => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get').mockImplementation(async (url: string) => url === '/sandboxes/batch-wait'
      ? { data: { sandboxes: [{ ...detail, id, status: 'paused', ...fields }] }, headers: {} }
      : { data: { ...detail, id, status: 'paused', version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const error: unknown = await sandbox.resume({ timeoutSeconds: 10 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ operation: 'resume', state: 'paused', reason: QUEUE_TIMED_OUT, timeoutAt: TIMEOUT_AT })
      expect(get.mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait', `/sandboxes/${id}`])
      expect((get.mock.calls[0]?.[1] as { params?: { wait?: unknown } }).params?.wait).toBeUndefined()
      expect((get.mock.calls[1]?.[1] as { params?: unknown } | undefined)?.params).toBeUndefined()
    } finally { await hub.detach() }
  })

  it('with the events stream off, a fenced resume reads plainly after a batch-wait answer that omits its id', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get').mockImplementation(async (url: string) => url === '/sandboxes/batch-wait'
      ? { data: { sandboxes: [] }, headers: {} }
      : { data: { ...detail, id, status: 'paused', version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      // The plain read decides, never the omission as a not-found.
      const error: unknown = await sandbox.resume({ timeoutSeconds: 10 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(get.mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait', `/sandboxes/${id}`])
      expect((get.mock.calls[1]?.[1] as { params?: unknown } | undefined)?.params).toBeUndefined()
    } finally { await hub.detach() }
  })

  it.each([
    ['at version 0 leaves them', 0, [false, undefined]],
    ['at a version takes them', 12, [true, TIMEOUT_AT]],
  ] as const)('a batched item\'s wake fields %s', async (_kind, version, expected) => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [{ ...detail, id, status: 'stopped', version, start_pending: true, start_timeout_at: TIMEOUT_AT }] }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      await sandbox.wait({ until: 'stopped', timeoutSeconds: 10 })
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual(expected)
    } finally { await hub.detach() }
  })

  it('many fenced waits an older server makes read plainly each get a slot of their own, found by their sandbox', async () => {
    const api = createHttpClient('http://api.invalid')
    const plainUrls: string[] = []
    const get = jest.spyOn(api, 'get').mockImplementation((url, config) => {
      // Items without start_pending: every wait falls back to its plain read.
      if (url === '/sandboxes/batch-wait') {
        const ids = String((config?.params as { ids?: unknown } | undefined)?.ids ?? '').split(',').filter((id) => id !== '')
        return Promise.resolve({ data: { sandboxes: ids.map((id) => ({ ...detail, id, status: 'stopped', version: 2 })) }, headers: {} })
      }
      plainUrls.push(url)
      return new Promise((_resolve, reject) => {
        (config?.signal as AbortSignal | undefined)?.addEventListener('abort', () => { reject(new Error('aborted')) })
      })
    })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    const count = 800
    const predicate = targetPredicate(new Set(['started']), new Set(['destroyed']), { fence: 1 })
    try {
      const waits = Array.from({ length: count }, (_, i) => hub.wait(`sbx${i}-regiona`, predicate, { timeout: 60_000 }).catch(() => undefined))
      for (let i = 0; i < 400 && plainUrls.length < count; i++) await new Promise((r) => setTimeout(r, 5))
      expect(plainUrls).toHaveLength(count)
      const slots = (hub as unknown as { slots: Map<string, unknown[]> }).slots
      const plainKeys = [...slots.keys()].filter((key) => key.includes(':plain:'))
      expect(plainKeys).toHaveLength(count)
      for (const key of plainKeys) expect(slots.get(key)).toHaveLength(1)
      expect(get.mock.calls.length - count).toBeLessThan(count / 10)
      await hub.detach()
      await Promise.all(waits)
    } finally { await hub.detach() }
  })

  it('with the events stream off, an unfenced wait still reads through batch-wait', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id, status: 'resuming' }, headers: {} })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [{ ...detail, id, status: 'running' }] }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      await createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub).resume({ timeoutSeconds: 10 })
      expect(get.mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
    } finally { await hub.detach() }
  })

  it('a started frame without start_pending clears the pending start', async () => {
    const api = createHttpClient('http://api.invalid')
    const frame: WaitOutcome = { state: 'started', rawState: 'running' }
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, _predicate: unknown, options: { onObserved?: (o: WaitOutcome) => void }) => {
        options.onObserved?.(frame)
        return frame
      },
    } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'stopped', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await sandbox.wait({ until: 'started', timeoutSeconds: 10 })
    expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['started', false, undefined])
  })

  it('a plain read of a running sandbox clears the pending start', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('running', { version: 11 }))
    const sandbox = createSandbox({ ...detail, status: 'stopped', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT } as never, api)
    await sandbox.refreshData()
    expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['started', false, undefined])
  })

  it('a batched read of a running sandbox clears the pending start', async () => {
    // Batch-wait items carry no start_pending; their running state alone ends the wake.
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [{ ...detail, id, status: 'running', version: 11 }] }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox({ ...detail, id, status: 'stopped', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['stopped', true, TIMEOUT_AT])
      await sandbox.wait({ until: 'started', timeoutSeconds: 10 })
      expect(get.mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
      expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['started', false, undefined])
    } finally { await hub.detach() }
  })

  it('an unfenced resume still holds its reads for running', async () => {
    const { get, sandbox } = (() => {
      const api = createHttpClient('http://api.invalid')
      jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'resuming' }, headers: {} })
      const get = jest.spyOn(api, 'get').mockResolvedValue(read('running'))
      return { get, sandbox: createSandbox('sbx', api) }
    })()
    await sandbox.resume({ timeoutSeconds: 10 })
    expect(get.mock.calls[0]?.[1]).toMatchObject({ params: { wait: 'running' } })
  })

  it('stop waits for paused when it cancelled a pending resume', async () => {
    const api = createHttpClient('http://api.invalid')
    const post = jest.spyOn(api, 'post').mockResolvedValueOnce({ data: accepted, headers: {} }).mockResolvedValueOnce({ data: { id: 'sbx', status: 'paused' }, headers: {} })
    let stopped = false
    const get = jest.spyOn(api, 'get').mockImplementation(async () => stopped
      ? read('paused', { version: 12, start_pending: false })
      : read('paused', { version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }))
    const sandbox = createSandbox('sbx', api)
    // A resume whose wait ran out while the platform still held it.
    await expect(sandbox.resume({ timeoutSeconds: 0.5 })).rejects.toBeInstanceOf(RequestTimeoutError)
    stopped = true
    expect(sandbox).toMatchObject({ startPending: true, startTimeoutAt: TIMEOUT_AT })
    await sandbox.stop({ timeoutSeconds: 10 })
    expect(post).toHaveBeenLastCalledWith('/sandboxes/sbx/stop')
    expect(get).toHaveBeenLastCalledWith('/sandboxes/sbx', expect.objectContaining({ params: expect.objectContaining({ wait: 'paused' }) }))
    expect(sandbox).toMatchObject({ state: 'paused', startPending: false, startTimeoutAt: undefined })
  })

  it('a stop that lands stopped clears a pending start the reads still showed', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping' }, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 12, start_pending: true, start_timeout_at: TIMEOUT_AT }))
    const sandbox = createSandbox({ ...detail, status: 'stopped', start_pending: true, start_timeout_at: TIMEOUT_AT } as never, api)
    expect(sandbox).toMatchObject({ startPending: true, startTimeoutAt: TIMEOUT_AT })
    await sandbox.stop({ timeoutSeconds: 10 })
    expect(sandbox).toMatchObject({ state: 'stopped', startPending: false, startTimeoutAt: undefined })
  })

  it.each([
    ['with no events hub', false],
    ['with the events stream off', true],
  ])('a close while a fenced start reads, %s, rejects with ClientClosedError', async (_kind, withHub) => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    const closing = new AbortController()
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get').mockImplementation(async () => {
      // The client closes while this read is on the wire; the read still
      // answers, with the start pending.
      closing.abort()
      return read('stopped', { id, version: 10, start_pending: true })
    })
    const hub = withHub
      ? new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
      : undefined
    try {
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, { closed: closing.signal }, hub)
      await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(ClientClosedError)
      expect(get).toHaveBeenCalledTimes(1)
    } finally { await hub?.detach() }
  })

  it('a stop whose wait times out still clears the pending start', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping' }, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopping', { version: 12, start_pending: true, start_timeout_at: TIMEOUT_AT }))
    const sandbox = createSandbox({ ...detail, status: 'stopped', start_pending: true, start_timeout_at: TIMEOUT_AT } as never, api)
    await expect(sandbox.stop({ timeoutSeconds: 0.3 })).rejects.toBeInstanceOf(RequestTimeoutError)
    expect(sandbox).toMatchObject({ startPending: false, startTimeoutAt: undefined })
  })

  it.each(['start', 'resume'] as const)('a fenced macOS %s with the events stream off reads unheld: one batch-wait, then its read after the target', async (method) => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const item = { ...detail, id, class: 'macos', status: 'running', version: 11, start_pending: false }
    const get = jest.spyOn(api, 'get').mockImplementation(async (url: string) => url === '/sandboxes/batch-wait'
      ? { data: { sandboxes: [item] }, headers: {} }
      : { data: item, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox({ ...detail, id, class: 'macos', status: method === 'start' ? 'stopped' : 'paused' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      await sandbox[method]({ timeoutSeconds: 10 })
      expect(get.mock.calls.map(([url]) => url)).toEqual(['/sandboxes/batch-wait', `/sandboxes/${id}`])
      expect((get.mock.calls[0]?.[1] as { params?: { wait?: unknown } }).params?.wait).toBeUndefined()
      expect((get.mock.calls[1]?.[1] as { params?: unknown }).params).toBeUndefined()
      expect(sandbox.state).toBe('started')
    } finally { await hub.detach() }
  })

  describe('a wake the handle accepts while a stop waits', () => {
    const resumed = { id: 'sbx', status: 'resuming', version: 7, start_pending: true, start_timeout_at: TIMEOUT_AT }
    function postsFor(api: ReturnType<typeof createHttpClient>): void {
      jest.spyOn(api, 'post').mockImplementation(async (url: string) => ({ data: url.endsWith('/stop') ? { id: 'sbx', status: 'stopping' } : resumed, headers: {} }))
    }

    it('keeps its pending start through the stop\'s older read and the stop\'s end', async () => {
      const api = createHttpClient('http://api.invalid')
      postsFor(api)
      let release: () => void = () => undefined
      const gate = new Promise<void>((resolve) => { release = resolve })
      let stopReading = false
      jest.spyOn(api, 'get').mockImplementation(async (_url: string, config?: { params?: unknown }) => {
        if ((config?.params as { wait?: string } | undefined)?.wait === 'stopped') {
          stopReading = true
          await gate
          return read('stopped', { version: 6, start_pending: false })
        }
        return read('paused', { version: 7, start_pending: true, start_timeout_at: TIMEOUT_AT })
      })
      const sandbox = createSandbox('sbx', api)
      const stopping = sandbox.stop({ timeoutSeconds: 10 })
      for (let i = 0; i < 100 && !stopReading; i++) await new Promise((r) => setTimeout(r, 5))
      await expect(sandbox.resume({ timeoutSeconds: 0.3 })).rejects.toBeInstanceOf(RequestTimeoutError)
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
      release()
      await stopping
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
    })

    it('keeps its pending start through an older frame the stop\'s wait observes', async () => {
      const api = createHttpClient('http://api.invalid')
      postsFor(api)
      let release: () => void = () => undefined
      const gate = new Promise<void>((resolve) => { release = resolve })
      let stopWaiting = false
      const hub = {
        closed: false,
        enabled: true,
        wait: async (_id: string, predicate: { states: ReadonlySet<string> }, options: { onObserved?: (o: WaitOutcome) => void }) => {
          if (!predicate.states.has('stopped')) throw new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
          stopWaiting = true
          await gate
          const frame: WaitOutcome = { state: 'stopped', rawState: 'stopped', startPending: false, version: 6 }
          options.onObserved?.(frame)
          return frame
        },
      } as unknown as WaitHub
      const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const stopping = sandbox.stop({ timeoutSeconds: 10 })
      for (let i = 0; i < 100 && !stopWaiting; i++) await new Promise((r) => setTimeout(r, 5))
      await expect(sandbox.resume({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
      release()
      await stopping
      expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['stopped', true, TIMEOUT_AT])
    })

    it.each([
      // The resume's 202 is older than the stop's: a late answer to a wake
      // the stop cancelled, not a wake accepted after it.
      ['an older wake\'s late answer', 6, 5, [false, undefined]],
      ['a newer wake', 6, 7, [true, TIMEOUT_AT]],
      // Unversioned stop: the count of accepted wakes decides.
      ['a wake after an unversioned stop', undefined, 5, [true, TIMEOUT_AT]],
    ] as const)('decides by versions when both are known: %s', async (_kind, stopVersion, wakeVersion, expected) => {
      const api = createHttpClient('http://api.invalid')
      jest.spyOn(api, 'post').mockImplementation(async (url: string) => ({
        data: url.endsWith('/stop')
          ? { id: 'sbx', status: 'stopping', ...(stopVersion === undefined ? {} : { version: stopVersion }) }
          : { ...resumed, version: wakeVersion },
        headers: {},
      }))
      let release: () => void = () => undefined
      const gate = new Promise<void>((resolve) => { release = resolve })
      let stopWaiting = false
      const hub = {
        closed: false,
        enabled: true,
        wait: async (_id: string, predicate: { states: ReadonlySet<string> }, options: { onObserved?: (o: WaitOutcome) => void }) => {
          if (!predicate.states.has('stopped')) throw new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
          stopWaiting = true
          await gate
          // No wake fields: only the stop's own end can clear the pending start.
          const frame: WaitOutcome = { state: 'stopped', rawState: 'stopped', version: 8 }
          options.onObserved?.(frame)
          return frame
        },
      } as unknown as WaitHub
      const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const stopping = sandbox.stop({ timeoutSeconds: 10 })
      for (let i = 0; i < 100 && !stopWaiting; i++) await new Promise((r) => setTimeout(r, 5))
      await expect(sandbox.resume({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
      release()
      await stopping
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual(expected)
    })

    describe('a late wake answer older than the handle\'s latest', () => {
      // The start (v5) is sent before the stop (v6) and its 202 is held until
      // the case lets it through: a pre-stop answer that is actually in flight.
      const EARLIER_TIMEOUT_AT = '2026-12-22T09:00:00Z'
      async function until(condition: () => boolean): Promise<void> {
        for (let i = 0; i < 200 && !condition(); i++) await new Promise((r) => setTimeout(r, 5))
        expect(condition()).toBe(true)
      }
      function lateWakeSandbox() {
        const api = createHttpClient('http://api.invalid')
        let answerStart: () => void = () => undefined
        const startHeld = new Promise<void>((resolve) => { answerStart = resolve })
        const posted: string[] = []
        jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
          posted.push(url.split('/').pop()!)
          if (url.endsWith('/start')) {
            await startHeld
            return { data: { id: 'sbx', status: 'starting', version: 5, start_pending: true, start_timeout_at: EARLIER_TIMEOUT_AT }, headers: {} }
          }
          return { data: url.endsWith('/stop') ? { id: 'sbx', status: 'stopping', version: 6 } : { ...resumed, version: 7 }, headers: {} }
        })
        let releaseStop: () => void = () => undefined
        const stopGate = new Promise<void>((resolve) => { releaseStop = resolve })
        let stopWaiting = false
        const hub = {
          closed: false,
          enabled: true,
          wait: async (_id: string, predicate: { states: ReadonlySet<string> }, options: { onObserved?: (o: WaitOutcome) => void }) => {
            if (!predicate.states.has('stopped')) throw new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
            stopWaiting = true
            await stopGate
            // No wake fields: only the stop's own end can clear the pending start.
            const frame: WaitOutcome = { state: 'stopped', rawState: 'stopped', version: 8 }
            options.onObserved?.(frame)
            return frame
          },
        } as unknown as WaitHub
        const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
        // The older wake goes out first; its answer stays on the wire.
        const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
        return { sandbox, starting, posted, answerStart, releaseStop, stopWaiting: () => stopWaiting }
      }

      it('keeps the newer wake\'s fields, and a stop between them keeps it pending', async () => {
        const { sandbox, starting, posted, answerStart, releaseStop, stopWaiting } = lateWakeSandbox()
        await until(() => posted.includes('start'))
        const stopping = sandbox.stop({ timeoutSeconds: 10 })
        await until(stopWaiting)
        // A resume accepted at v7 after the stop, then the start's 202 at v5.
        await expect(sandbox.resume({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
        answerStart()
        expect(await starting).toBeInstanceOf(RequestTimeoutError)
        expect(posted).toEqual(['start', 'stop', 'resume'])
        expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
        releaseStop()
        await stopping
        expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
      })

      it('a pre-stop answer arriving while the stop waits leaves the stop\'s clear', async () => {
        const { sandbox, starting, posted, answerStart, releaseStop, stopWaiting } = lateWakeSandbox()
        await until(() => posted.includes('start'))
        const stopping = sandbox.stop({ timeoutSeconds: 10 })
        await until(stopWaiting)
        answerStart()
        expect(await starting).toBeInstanceOf(RequestTimeoutError)
        releaseStop()
        await stopping
        expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
      })

      it('a pre-stop answer arriving after the stop finished leaves it cleared', async () => {
        const { sandbox, starting, posted, answerStart, releaseStop } = lateWakeSandbox()
        await until(() => posted.includes('start'))
        releaseStop()
        await sandbox.stop({ timeoutSeconds: 10 })
        answerStart()
        expect(await starting).toBeInstanceOf(RequestTimeoutError)
        expect(posted).toEqual(['start', 'stop'])
        expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
      })
    })

    it.each([
      ['an observation older than the newer wake', 6, false, [true, TIMEOUT_AT, undefined]],
      ['an unversioned observation, bounded by the older fence', undefined, false, [true, TIMEOUT_AT, undefined]],
      ['an observation newer than the newer wake', 8, false, [false, undefined, 'QUEUE_TIMEOUT']],
      // A plain confirming read carries its version only in its detail.
      ['a plain read older than the newer wake', 6, true, [true, TIMEOUT_AT, undefined]],
      ['a plain read newer than the newer wake', 8, true, [false, undefined, 'QUEUE_TIMEOUT']],
    ] as const)('an older wake\'s queue timeout leaves a newer wake\'s fields: %s', async (_kind, seenAt, plainRead, expected) => {
      const api = createHttpClient('http://api.invalid')
      jest.spyOn(api, 'post').mockImplementation(async (url: string) => ({
        data: url.endsWith('/start')
          ? { id: 'sbx', status: 'starting', version: 5, start_pending: true, start_timeout_at: '2026-12-22T09:00:00Z' }
          : resumed,
        headers: {},
      }))
      let release: () => void = () => undefined
      const gate = new Promise<void>((resolve) => { release = resolve })
      let startWaiting = false
      const hub = {
        closed: false,
        enabled: true,
        wait: async (_id: string, predicate: Predicate) => {
          if (predicate.wake?.fence !== 5) throw new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
          startWaiting = true
          await gate
          const outcome: WaitOutcome = plainRead
            ? { state: 'stopped', rawState: 'stopped', fullRead: true, detail: { ...detail, status: 'stopped', version: seenAt, start_pending: false, last_error: 'QUEUE_TIMEOUT' } as never }
            : { state: 'stopped', rawState: 'stopped', startPending: false, lastError: 'QUEUE_TIMEOUT', ...(seenAt === undefined ? {} : { version: seenAt }) }
          throw terminalError('sbx', predicate, outcome)
        },
      } as unknown as WaitHub
      const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
      for (let i = 0; i < 100 && !startWaiting; i++) await new Promise((r) => setTimeout(r, 5))
      await expect(sandbox.resume({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
      release()
      const error = await starting
      // The start's own call still ends with its timeout.
      expect(error).toBeInstanceOf(QueueTimeoutError)
      expect(error).toMatchObject({ operation: 'start' })
      expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual(expected)
    })

    it('a stop answer older than a wake the handle took first leaves that wake pending', async () => {
      const api = createHttpClient('http://api.invalid')
      let answerStop: () => void = () => undefined
      const stopHeld = new Promise<void>((resolve) => { answerStop = resolve })
      const posted: string[] = []
      jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
        posted.push(url.split('/').pop()!)
        if (url.endsWith('/stop')) {
          await stopHeld
          return { data: { id: 'sbx', status: 'stopping', version: 6 }, headers: {} }
        }
        return { data: resumed, headers: {} }
      })
      const hub = {
        closed: false,
        enabled: true,
        wait: async (_id: string, predicate: { states: ReadonlySet<string> }, options: { onObserved?: (o: WaitOutcome) => void }) => {
          if (!predicate.states.has('stopped')) throw new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
          const frame: WaitOutcome = { state: 'stopped', rawState: 'stopped', version: 8 }
          options.onObserved?.(frame)
          return frame
        },
      } as unknown as WaitHub
      const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const stopping = sandbox.stop({ timeoutSeconds: 10 })
      for (let i = 0; i < 100 && !posted.includes('stop'); i++) await new Promise((r) => setTimeout(r, 5))
      // The resume (v7) is accepted while the stop's answer (v6) is on the wire.
      await expect(sandbox.resume({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
      answerStop()
      await stopping
      expect(posted).toEqual(['stop', 'resume'])
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
    })

    it('a refresh older than the stop does not mark a start pending', async () => {
      const api = createHttpClient('http://api.invalid')
      jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping', version: 6 }, headers: {} })
      jest.spyOn(api, 'get')
        .mockResolvedValueOnce(read('stopped', { version: 6, start_pending: false }))
        .mockResolvedValueOnce(read('stopped', { version: 5, start_pending: true, start_timeout_at: TIMEOUT_AT }))
      const sandbox = createSandbox('sbx', api)
      await sandbox.stop({ timeoutSeconds: 10 })
      await sandbox.refreshData()
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
    })

    it('keeps a pending start the handle saw at a version above the stop\'s', async () => {
      const api = createHttpClient('http://api.invalid')
      jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping', version: 6 }, headers: {} })
      // Another caller's start, accepted after the stop.
      jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 7, start_pending: true, start_timeout_at: TIMEOUT_AT }))
      let release: () => void = () => undefined
      const gate = new Promise<void>((resolve) => { release = resolve })
      let stopWaiting = false
      const hub = {
        closed: false,
        enabled: true,
        wait: async (_id: string, _predicate: Predicate, options: { onObserved?: (o: WaitOutcome) => void }) => {
          stopWaiting = true
          await gate
          const frame: WaitOutcome = { state: 'stopped', rawState: 'stopped', version: 7 }
          options.onObserved?.(frame)
          return frame
        },
      } as unknown as WaitHub
      const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const stopping = sandbox.stop({ timeoutSeconds: 10 })
      for (let i = 0; i < 100 && !stopWaiting; i++) await new Promise((r) => setTimeout(r, 5))
      await sandbox.refreshData()
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
      release()
      await stopping
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
    })

    it('a batched item without start_pending does not date a pending start the stop then keeps', async () => {
      const api = createHttpClient('http://api.invalid')
      jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping', version: 6 }, headers: {} })
      let release: () => void = () => undefined
      const gate = new Promise<void>((resolve) => { release = resolve })
      let batchAsked = false
      jest.spyOn(api, 'get').mockImplementation(async (url: string) => {
        if (url === '/sandboxes/batch-wait') {
          batchAsked = true
          await gate
          // Newer than the stop, but silent on the pending start.
          return { data: { sandboxes: [{ ...detail, status: 'stopped', version: 8 }] }, headers: {} }
        }
        // A read at the stop's own version shows a pending start: no newer one.
        return read('stopped', { version: 6, start_pending: true, start_timeout_at: TIMEOUT_AT })
      })
      const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
      try {
        const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)
        const stopping = sandbox.stop({ timeoutSeconds: 10 })
        for (let i = 0; i < 100 && !batchAsked; i++) await new Promise((r) => setTimeout(r, 5))
        expect(batchAsked).toBe(true)
        await sandbox.refreshData()
        expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
        release()
        await stopping
        expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
      } finally { await hub.detach() }
    })

    it('a stop with no wake accepted meanwhile still clears what its wait observed', async () => {
      const api = createHttpClient('http://api.invalid')
      postsFor(api)
      jest.spyOn(api, 'get').mockResolvedValue(read('stopped', { version: 12, start_pending: true, start_timeout_at: TIMEOUT_AT }))
      const sandbox = createSandbox('sbx', api)
      await sandbox.stop({ timeoutSeconds: 10 })
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
    })
  })

  it('with the events stream off, a fenced start surfaces a LIMIT_EXCEEDED read at once, after the failed batch-wait', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get').mockRejectedValue(createDaytonaError('read limit', 429, 'LIMIT_EXCEEDED', 'DAYTONA_API'))
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const error: unknown = await sandbox.start({ timeoutSeconds: 2 }).catch((e: unknown) => e)
      expect(error).toMatchObject({ statusCode: 429, code: 'LIMIT_EXCEEDED' })
      // A failed batch-wait sends the fenced wait to its plain read.
      expect(get.mock.calls.map(([url]) => url)).toEqual(['/sandboxes/batch-wait', `/sandboxes/${id}`])
    } finally { await hub.detach() }
  })

  it('with the events stream off, a fenced start reads plainly after a batch-wait that fails for good', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const get = jest.spyOn(api, 'get').mockImplementation(async (url: string) => {
      if (url === '/sandboxes/batch-wait') throw createDaytonaError('batch refused', 409, 'CONFLICT', 'DAYTONA_API')
      return { data: { ...detail, id, status: 'running', version: 11, start_pending: false }, headers: {} }
    })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox(id, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      // The plain read decides, not the batch's failure.
      await sandbox.start({ timeoutSeconds: 10 })
      expect(sandbox.state).toBe('started')
      expect(get.mock.calls.map(([url]) => url)).toEqual(['/sandboxes/batch-wait', `/sandboxes/${id}`])
    } finally { await hub.detach() }
  })

  it('an ordinary stop still waits for stopped', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping' }, headers: {} })
    const get = jest.spyOn(api, 'get').mockResolvedValue(read('stopped'))
    const sandbox = createSandbox('sbx', api)
    await sandbox.stop({ timeoutSeconds: 10 })
    expect(get).toHaveBeenLastCalledWith('/sandboxes/sbx', expect.objectContaining({ params: expect.objectContaining({ wait: 'stopped' }) }))
  })

  it.each([
    ['a header-only hint', { code: 'SERVICE_UNAVAILABLE', message: 'no runner free' }, 10, 10_000],
    ['a body hint over the header', { code: 'SERVICE_UNAVAILABLE', message: 'no runner free', retry_after_seconds: 3 }, 3, undefined],
  ] as const)('a 503 exposes %s on retryAfterSeconds', async (_name, body, seconds, ms) => {
    const api = await startFakeApi([{ status: 503, body, headers: { 'retry-after': '10' } }])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const error: unknown = await client.v2.restart('sbx').catch((e: unknown) => e)
      expect(error).toBeInstanceOf(v2.ServiceUnavailableError)
      expect(error).toMatchObject({ statusCode: 503, retryAfterSeconds: seconds })
      expect((error as v2.DaytonaErrorV2).retryAfterMs).toBe(ms)
      expect(api.requests).toHaveLength(1)
    } finally {
      await client.close()
      await api.close()
    }
  })
})

describe('an observation without a version, once the handle knows one', () => {
  const accepted = { id: 'sbx', status: 'starting', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }
  // `labels` is a field each observation changes on its own: it shows the observation was applied.
  const timedOut = { status: 'stopped', start_pending: false, start_timeout_at: null, last_error: 'QUEUE_TIMEOUT', labels: { seen: 'yes' } }
  const spent = () => new RequestTimeoutError('budget spent', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })

  /** A handle whose versioned start (v10) is pending, its wait's budget spent; `hubWait` serves its later waits. */
  async function pendingHandle(api: ReturnType<typeof createHttpClient>, later?: (predicate: Predicate, options: { onObserved?: (o: WaitOutcome) => void }) => Promise<WaitOutcome>) {
    let first = true
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, predicate: Predicate, options: { onObserved?: (o: WaitOutcome) => void }) => {
        if (first || later === undefined) { first = false; throw spent() }
        return later(predicate, options)
      },
    } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'stopped' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
    expect([sandbox.state, sandbox.labels, sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual(['stopped', {}, true, TIMEOUT_AT, undefined])
    return sandbox
  }

  it('a frame leaves the wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const sandbox = await pendingHandle(api, async (_predicate, options) => {
      // A frame carries no detail: its state is what shows it was applied.
      options.onObserved?.({ state: 'starting', rawState: 'starting', startPending: false, lastError: 'QUEUE_TIMEOUT', lastErrorSent: true })
      throw spent()
    })
    await expect(sandbox.wait({ until: 'started', timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
    expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual(['starting', true, TIMEOUT_AT, undefined])
  })

  it('a read leaves the wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', timedOut))
    const sandbox = await pendingHandle(api)
    await sandbox.refreshData()
    expect([sandbox.state, sandbox.labels, sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual(['stopped', { seen: 'yes' }, true, TIMEOUT_AT, undefined])
  })

  it('a batched item leaves the wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const sandbox = await pendingHandle(api, async (_predicate, options) => {
      const item: WaitOutcome = { state: 'stopped', rawState: 'stopped', detail: { ...detail, ...timedOut } as never }
      options.onObserved?.(item)
      return item
    })
    await sandbox.wait({ until: 'stopped', timeoutSeconds: 10 })
    expect([sandbox.state, sandbox.labels, sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual(['stopped', { seen: 'yes' }, true, TIMEOUT_AT, undefined])
  })

  it('a replayed terminal report leaves the wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: accepted, headers: {} })
    const sandbox = await pendingHandle(api, async (predicate) => {
      throw terminalError('sbx', predicate, { state: 'started', rawState: 'running' })
    })
    await expect(sandbox.pause({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(SandboxTerminalStateError)
    expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['started', true, TIMEOUT_AT])
  })

  it('a wake accepted at version 0 is unversioned: a later read still counts', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { ...accepted, version: 0 }, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', timedOut))
    const hub = { closed: false, enabled: true, wait: async () => { throw spent() } } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'stopped' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
    await sandbox.refreshData()
    expect([sandbox.labels, sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual([{ seen: 'yes' }, false, undefined, 'QUEUE_TIMEOUT'])
  })

  it('against a server that sends no versions, every observation counts', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'starting', start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} })
    jest.spyOn(api, 'get').mockResolvedValue(read('stopped', timedOut))
    const hub = { closed: false, enabled: true, wait: async () => { throw spent() } } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'stopped' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await expect(sandbox.start({ timeoutSeconds: 10 })).rejects.toBeInstanceOf(RequestTimeoutError)
    await sandbox.refreshData()
    expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual([false, undefined, 'QUEUE_TIMEOUT'])
  })
})

describe('a batched item\'s wake fields, each on its own', () => {
  const LATER = '2026-12-22T11:00:00Z'
  it.each([
    ['omitted fields keep the handle\'s', 'stopped', { start_pending: true }, [true, TIMEOUT_AT, 'QUEUE_TIMEOUT']],
    ['a null last_error clears it', 'stopped', { last_error: null }, [true, TIMEOUT_AT, undefined]],
    ['a null start_timeout_at clears the deadline', 'stopped', { start_timeout_at: null }, [true, undefined, 'QUEUE_TIMEOUT']],
    ['a carried deadline replaces it', 'stopped', { start_timeout_at: LATER }, [true, LATER, 'QUEUE_TIMEOUT']],
    ['start_pending false clears the deadline', 'stopped', { start_pending: false }, [false, undefined, 'QUEUE_TIMEOUT']],
    ['a started item clears the pending start and the deadline', 'running', {}, [false, undefined, 'QUEUE_TIMEOUT']],
  ] as const)('%s', async (_kind, status, fields, expected) => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [{ ...detail, id, status, version: 3, ...fields }] }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox({ ...detail, id, status: 'stopped', start_pending: true, start_timeout_at: TIMEOUT_AT, last_error: 'QUEUE_TIMEOUT' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      await sandbox.wait({ until: status === 'running' ? 'started' : 'stopped', timeoutSeconds: 10 })
      expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual(expected)
    } finally { await hub.detach() }
  })
})

describe('an observation older than one the handle has seen', () => {
  it('a batch item read before an accepted stop does not bring the cancelled resume back', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => url.endsWith('/stop')
      ? { data: { id, status: 'paused' }, headers: {} }
      : { data: { id, status: 'resuming', version: 5, start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} })
    let answerFirst: () => void = () => undefined
    const firstAnswered = new Promise<void>((resolve) => { answerFirst = resolve })
    let batches = 0
    let answered = false
    const get = jest.spyOn(api, 'get').mockImplementation(async (url: string, config) => {
      const ids = String((config?.params as { ids?: string } | undefined)?.ids ?? id).split(',')
      if (answered) {
        // Later rounds of the resume's wait never answer: only the late item decides.
        return new Promise<never>(() => undefined)
      }
      if (url === '/sandboxes/batch-wait' && ++batches === 1) {
        // The resume's round, still in flight while the stop completes.
        await firstAnswered
        return { data: { sandboxes: ids.map((i) => ({ ...detail, id: i, status: 'paused', version: 5, start_pending: true, start_timeout_at: TIMEOUT_AT })) }, headers: {} }
      }
      const rested = { ...detail, status: 'paused', version: 6, start_pending: false }
      return url === '/sandboxes/batch-wait'
        ? { data: { sandboxes: ids.map((i) => ({ ...rested, id: i })) }, headers: {} }
        : { data: { ...rested, id }, headers: {} }
    })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox({ ...detail, id, status: 'paused' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      const resuming = sandbox.resume({ timeoutSeconds: 2 }).catch((e: unknown) => e)
      for (let i = 0; i < 100 && batches === 0; i++) await new Promise((r) => setTimeout(r, 5))
      expect(batches).toBe(1)
      await sandbox.stop({ timeoutSeconds: 10 })
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
      answered = true
      answerFirst()
      expect(await resuming).toBeInstanceOf(RequestTimeoutError)
      // The resume's round and the stop's own held one.
      expect(get.mock.calls.map(([, config]) => (config as { params?: { wait?: string } }).params?.wait)).toEqual([undefined, 'paused'])
      expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['paused', false, undefined])
    } finally { await hub.detach() }
  })

  it('a full read that lands after a newer one keeps the newer wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get')
      .mockResolvedValueOnce(read('paused', { version: 6, start_pending: false, last_error: null }))
      .mockResolvedValueOnce(read('paused', { version: 5, start_pending: true, start_timeout_at: TIMEOUT_AT, last_error: 'QUEUE_TIMEOUT' }))
    const sandbox = createSandbox({ ...detail, status: 'paused' } as never, api)
    await sandbox.refreshData()
    await sandbox.refreshData()
    expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual([false, undefined, undefined])
  })

  it('a frame older than a read the handle took keeps the newer wake fields', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('paused', { version: 6, start_pending: false, last_error: null }))
    const frame: WaitOutcome = { state: 'paused', rawState: 'paused', version: 5, startPending: true, lastError: 'QUEUE_TIMEOUT' }
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, _predicate: unknown, options: { onObserved?: (o: WaitOutcome) => void }) => {
        options.onObserved?.(frame)
        return frame
      },
    } as unknown as WaitHub
    const sandbox = createSandbox({ ...detail, status: 'paused' } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await sandbox.refreshData()
    await sandbox.wait({ until: 'paused', timeoutSeconds: 10 })
    expect([sandbox.startPending, sandbox.lastError]).toEqual([false, undefined])
  })

  it('a queue timeout read before a newer pending wake leaves that wake\'s fields', async () => {
    const LATER = '2026-12-22T11:00:00Z'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'starting', version: 10, start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} })
    let answerWaitRead: () => void = () => undefined
    const waitReadAnswered = new Promise<void>((resolve) => { answerWaitRead = resolve })
    let gets = 0
    jest.spyOn(api, 'get').mockImplementation(async () => {
      if (++gets === 1) {
        // The start's own read, answered only after the refresh below.
        await waitReadAnswered
        return read('stopped', { version: 11, start_pending: false, last_error: 'QUEUE_TIMEOUT', error: QUEUE_TIMED_OUT })
      }
      // Another caller's wake, pending at version 12.
      return read('stopped', { version: 12, start_pending: true, start_timeout_at: LATER, last_error: null })
    })
    const sandbox = createSandbox({ ...detail, status: 'stopped' } as never, api)
    const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    for (let i = 0; i < 100 && gets === 0; i++) await new Promise((r) => setTimeout(r, 5))
    await sandbox.refreshData()
    expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual([true, LATER, undefined])
    answerWaitRead()
    // The wait's own verdict stands; the handle keeps the newer wake.
    expect(await starting).toBeInstanceOf(QueueTimeoutError)
    expect(gets).toBe(2)
    expect([sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]).toEqual([true, LATER, undefined])
  })
})

describe('a full read that ends the pending start', () => {
  it.each([
    ['start_pending false', 'stopped', { start_pending: false }, false],
    ['a started sandbox', 'running', {}, false],
  ] as const)('drops the deadline it carries: %s', async (_kind, status, fields, pending) => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read(status, { ...fields, start_timeout_at: TIMEOUT_AT }))
    const sandbox = createSandbox({ ...detail, status: 'stopped', start_pending: true, start_timeout_at: TIMEOUT_AT } as never, api)
    await sandbox.refreshData()
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([pending, undefined])
  })
})

describe('a wake accepted without a version', () => {
  it.each([
    ['no version', {}],
    ['version 0', { version: 0 }],
  ] as const)('takes the wake fields it names, with no fence: %s', async (_kind, version) => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'starting', start_pending: true, start_timeout_at: TIMEOUT_AT, ...version }, headers: {} })
    const sandbox = createSandbox({ ...detail, status: 'stopped', last_error: 'QUEUE_TIMEOUT' } as never, api)
    let atRead: unknown[] | undefined
    // First a resting read at version 0 that says no start is pending: a wait
    // fenced at 0 would take it as the wake's end and throw; unfenced, the
    // wait goes on to the running one.
    const get = jest.spyOn(api, 'get').mockImplementation(async () => {
      if (atRead !== undefined) return read('running')
      atRead = [sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]
      return read('stopped', { version: 0, start_pending: false })
    })
    await sandbox.start({ timeoutSeconds: 10 })
    expect(atRead).toEqual([true, TIMEOUT_AT, undefined])
    expect(sandbox.state).toBe('started')
    // Unfenced: the reads wait on the server for the target's wire status.
    expect(get.mock.calls.map(([, config]) => (config as { params?: { wait?: string } }).params?.wait)).toEqual(['running', 'running'])
  })

  /** A wake and a stop whose answers and the stop's read the test releases; the wake's own wait reads fail at once. */
  function raced() {
    const api = createHttpClient('http://api.invalid')
    let answerWake: () => void = () => undefined
    const wakeAnswered = new Promise<void>((resolve) => { answerWake = resolve })
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
      if (url.endsWith('/stop')) return { data: { id: 'sbx', status: 'stopping' }, headers: {} }
      await wakeAnswered
      return { data: { id: 'sbx', status: 'starting', start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} }
    })
    let releaseStopRead: () => void = () => undefined
    const stopRead = new Promise<void>((resolve) => { releaseStopRead = resolve })
    let stopReading = false
    jest.spyOn(api, 'get').mockImplementation(async (_url, config) => {
      if ((config?.params as { wait?: string } | undefined)?.wait !== 'stopped') throw createDaytonaError('gone', 404, 'NOT_FOUND', 'DAYTONA_API')
      stopReading = true
      await stopRead
      // The stop's read still shows the wake pending: the stop's final clear decides.
      return read('stopped', { start_pending: true, start_timeout_at: TIMEOUT_AT, last_error: 'QUEUE_TIMEOUT' })
    })
    const sandbox = createSandbox({ ...detail, status: 'stopped', last_error: 'QUEUE_TIMEOUT' } as never, api)
    const untilStopReads = async () => { for (let i = 0; i < 100 && !stopReading; i++) await new Promise((r) => setTimeout(r, 5)); expect(stopReading).toBe(true) }
    return { sandbox, answerWake, releaseStopRead, untilStopReads }
  }
  const fields = (sandbox: v2.Sandbox) => [sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]

  it('a late answer to a wake sent before a stop changes nothing', async () => {
    const { sandbox, answerWake, releaseStopRead, untilStopReads } = raced()
    const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    const stopping = sandbox.stop({ timeoutSeconds: 10 })
    await untilStopReads()
    answerWake()
    expect(await starting).toMatchObject({ statusCode: 404 })
    expect(fields(sandbox)).toEqual([false, undefined, 'QUEUE_TIMEOUT'])
    releaseStopRead()
    await stopping
    // Not counted as a newer wake: the stop's final clear still runs.
    expect(fields(sandbox)).toEqual([false, undefined, 'QUEUE_TIMEOUT'])
  })

  it('an answer to a wake sent after the stop applies', async () => {
    const { sandbox, answerWake, releaseStopRead, untilStopReads } = raced()
    const stopping = sandbox.stop({ timeoutSeconds: 10 })
    await untilStopReads()
    const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    answerWake()
    expect(await starting).toMatchObject({ statusCode: 404 })
    expect(fields(sandbox)).toEqual([true, TIMEOUT_AT, undefined])
    releaseStopRead()
    await stopping
    // A newer wake: the stop leaves its pending start.
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([true, TIMEOUT_AT])
  })

  it('a versioned answer below a version the handle observed changes nothing', async () => {
    const api = createHttpClient('http://api.invalid')
    let answerWake: () => void = () => undefined
    const wakeAnswered = new Promise<void>((resolve) => { answerWake = resolve })
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
      if (url.endsWith('/stop')) return { data: { id: 'sbx', status: 'stopping' }, headers: {} }
      await wakeAnswered
      return { data: { id: 'sbx', status: 'starting', version: 5, start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} }
    })
    const startReads: unknown[] = []
    jest.spyOn(api, 'get').mockImplementation(async (_url, config) => {
      const wait = (config?.params as { wait?: string } | undefined)?.wait
      if (wait === 'stopped') return read('stopped', { version: 6, start_pending: false })
      startReads.push(wait)
      throw createDaytonaError('gone', 404, 'NOT_FOUND', 'DAYTONA_API')
    })
    const sandbox = createSandbox({ ...detail, status: 'stopped' } as never, api)
    const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    // The unversioned stop ends on a read at version 6 that shows no start pending.
    await sandbox.stop({ timeoutSeconds: 10 })
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
    answerWake()
    expect(await starting).toMatchObject({ statusCode: 404 })
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
    // The start's own wait still fences at the answer's version: unheld reads.
    expect(startReads).toEqual([undefined])
  })

  it.each([
    ['409', 409, 'SANDBOX_TRANSITION_IN_PROGRESS'],
    ['403', 403, 'FORBIDDEN'],
  ] as const)('an answer to a wake sent before a refused stop (%s) applies', async (_kind, status, code) => {
    const api = createHttpClient('http://api.invalid')
    let answerWake: () => void = () => undefined
    const wakeAnswered = new Promise<void>((resolve) => { answerWake = resolve })
    jest.spyOn(api, 'post').mockImplementation(async (url: string) => {
      if (url.endsWith('/stop')) throw createDaytonaError('refused', status, code, 'DAYTONA_API')
      await wakeAnswered
      return { data: { id: 'sbx', status: 'starting', start_pending: true, start_timeout_at: TIMEOUT_AT }, headers: {} }
    })
    jest.spyOn(api, 'get').mockRejectedValue(createDaytonaError('gone', 404, 'NOT_FOUND', 'DAYTONA_API'))
    const sandbox = createSandbox({ ...detail, status: 'stopped', last_error: 'QUEUE_TIMEOUT' } as never, api)
    const starting = sandbox.start({ timeoutSeconds: 10 }).catch((e: unknown) => e)
    await expect(sandbox.stop({ timeoutSeconds: 10 })).rejects.toMatchObject({ statusCode: status })
    answerWake()
    expect(await starting).toMatchObject({ statusCode: 404 })
    // The refused stop cancelled nothing: the wake's answer is its own.
    expect(fields(sandbox)).toEqual([true, TIMEOUT_AT, undefined])
  })

  it('an answer that names no wake field leaves the handle\'s', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'starting' }, headers: {} })
    const sandbox = createSandbox({ ...detail, status: 'stopped', last_error: 'QUEUE_TIMEOUT' } as never, api)
    let atRead: unknown[] = []
    jest.spyOn(api, 'get').mockImplementation(async () => {
      atRead = [sandbox.startPending, sandbox.startTimeoutAt, sandbox.lastError]
      return read('running')
    })
    await sandbox.start({ timeoutSeconds: 10 })
    expect(atRead).toEqual([false, undefined, 'QUEUE_TIMEOUT'])
  })
})

describe('a started sandbox has no start pending, whatever it says', () => {
  const pending = { start_pending: true, start_timeout_at: TIMEOUT_AT }

  it('on a full read', async () => {
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('running', pending))
    const sandbox = createSandbox({ ...detail, status: 'stopped', ...pending } as never, api)
    await sandbox.refreshData()
    expect([sandbox.state, sandbox.startPending, sandbox.startTimeoutAt]).toEqual(['started', false, undefined])
  })

  it('on a listed or created handle', () => {
    const sandbox = createSandbox({ ...detail, status: 'running', ...pending } as never, createHttpClient('http://api.invalid'))
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
  })

  it('on a batched item', async () => {
    const id = 'abc-regiona'
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [{ ...detail, id, status: 'running', version: 3, ...pending }] }, headers: {} })
    const hub = new WaitHub('http://api.invalid', 'key', { enabled: false, reconcileIntervalMs: 0 }, (() => { throw new Error('no socket') }) as never, api)
    try {
      const sandbox = createSandbox({ ...detail, id, status: 'stopped', ...pending } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
      await sandbox.wait({ until: 'started', timeoutSeconds: 10 })
      expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
    } finally { await hub.detach() }
  })

  it('on a frame', async () => {
    const hub = {
      closed: false,
      enabled: true,
      wait: async (_id: string, _predicate: Predicate, options: { onObserved?: (o: WaitOutcome) => void }) => {
        const frame: WaitOutcome = { state: 'started', rawState: 'running', startPending: true }
        options.onObserved?.(frame)
        return frame
      },
    } as unknown as WaitHub
    const api = createHttpClient('http://api.invalid')
    jest.spyOn(api, 'get').mockResolvedValue(read('running'))
    const sandbox = createSandbox({ ...detail, status: 'stopped', ...pending } as never, api, undefined, undefined, undefined, {}, undefined, undefined, hub)
    await sandbox.wait({ until: 'started', timeoutSeconds: 10 })
    expect([sandbox.startPending, sandbox.startTimeoutAt]).toEqual([false, undefined])
  })
})

describe('the read after an events target (macOS)', () => {
  // A hub that reports the target at once; the read after it then decides.
  const hub = { closed: false, enabled: true, wait: async () => ({ state: 'started', rawState: 'running' }) } as unknown as WaitHub

  function context(reads: WaitOutcome[], observed: WaitOutcome[] = []): SandboxWaitContext & { reads: number } {
    const ctx = {
      id: 'sbx', hub, reads: 0,
      read: async () => { const next = reads[Math.min(ctx.reads, reads.length - 1)]!; ctx.reads++; return next },
      current: () => ({ state: 'starting' as const, rawState: 'booting' }),
      observe: (outcome: WaitOutcome) => { observed.push(outcome) },
      adopt: () => {},
    }
    return ctx
  }
  const options = { timeoutSeconds: 10, terminalStates: RESUME_TERMINAL_STATES, readAfterTarget: () => true, operation: 'start' }

  it('polls on past a read older than the wake', async () => {
    const ctx = context([
      { state: 'started', rawState: 'running', version: 9 },
      { state: 'started', rawState: 'running', version: 11 },
    ])
    await waitForSandboxState(ctx, ['started'], { ...options, wake: { fence: 10 } })
    expect(ctx.reads).toBe(2)
  })

  it('polls on through a start still pending, then throws QueueTimeoutError once the start is over', async () => {
    const ctx = context([
      { state: 'stopped', rawState: 'stopped', version: 10, startPending: true },
      { state: 'stopped', rawState: 'stopped', version: 11, startPending: false, lastError: 'QUEUE_TIMEOUT' },
    ])
    const error: unknown = await waitForSandboxState(ctx, ['started'], { ...options, wake: { fence: 10 } }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(QueueTimeoutError)
    expect(ctx.reads).toBe(2)
  })

  it('without a fence, a lagging stopped read polls on and a target read ends the wait', async () => {
    const ctx = context([
      { state: 'stopped', rawState: 'stopped', startPending: false, lastError: 'QUEUE_TIMEOUT' },
      { state: 'stopped', rawState: 'stopped', startPending: false, lastError: 'QUEUE_TIMEOUT' },
      { state: 'started', rawState: 'running' },
    ])
    // A start's terminal states: stopped is none, so the reads poll on through it.
    await waitForSandboxState(ctx, ['started'], { ...options, terminalStates: undefined })
    expect(ctx.reads).toBe(3)
  })
})

describe('images: the build queue', () => {
  const image = (status: string, extra: Record<string, unknown> = {}) => ({
    id: 'img_1', name: 'base', anonymous: false, region_ids: ['region-a'], class: 'linux',
    created_at: '2026-09-30T00:00:00Z', updated_at: '2026-09-30T02:00:00Z',
    origin: 'dockerfile', region_id: 'region-a', retention: 'permanent', status,
    format_version: 2, format_outdated: false, platform: false, default: false, deprecated: false, ...extra,
  })

  it('maps buildStartedAt and queueWaitSeconds, and keeps queued as a status', async () => {
    const api = await startFakeApi([{ status: 200, body: image('queued', { build_started_at: TIMEOUT_AT, queue_wait_seconds: 42 }) }, { status: 200, body: image('pending') }])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      await expect(client.v2.images.get('img_1')).resolves.toMatchObject({ status: 'queued', buildStartedAt: TIMEOUT_AT, queueWaitSeconds: 42 })
      await expect(client.v2.images.get('img_1')).resolves.toMatchObject({ status: 'pending', buildStartedAt: undefined, queueWaitSeconds: undefined })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each([
    [{ createTimeoutSeconds: 30 }, { create_timeout_seconds: 30 }],
    [{ createTimeoutSeconds: -1 }, { create_timeout_seconds: -1 }],
    [{}, {}],
  ])('build sends createTimeoutSeconds only when passed (%j)', async (options, wire) => {
    const api = await startFakeApi([{ status: 202, body: { id: 'img_1' } }, { status: 200, body: image('queued') }])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      await client.v2.images.build(ImageBuilder.fromRegistry('python:3.12'), options)
      const body = jsonBody(api.requests[0]!) as Record<string, unknown>
      expect(body).toMatchObject(wire)
      if (!('create_timeout_seconds' in wire)) expect(body).not.toHaveProperty('create_timeout_seconds')
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('refuses a malformed createTimeoutSeconds before the build', async () => {
    const client = clientAt('http://api.invalid', { events: { enabled: false } })
    try {
      await expect(client.v2.images.build(ImageBuilder.fromRegistry('python:3.12'), { createTimeoutSeconds: 1.5 })).rejects.toMatchObject({
        statusCode: 400, message: 'createTimeoutSeconds must be an integer from -1 (the server maximum) to 9007199254740991',
      })
    } finally { await client.close() }
  })

  it('refuses createTimeoutSeconds 0 before any upload or request', async () => {
    // An unreachable API: a request or upload would fail otherwise.
    const client = clientAt('http://api.invalid', { events: { enabled: false } })
    const refused = { constructor: v2.BadRequestError, statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: 'createTimeoutSeconds must not be 0' }
    try {
      await expect(client.v2.images.build(ImageBuilder.fromRegistry('python:3.12'), { createTimeoutSeconds: 0 })).rejects.toMatchObject(refused)
      await expect(client.v2.images.pull('python:3.12', { createTimeoutSeconds: 0 })).rejects.toMatchObject(refused)
      await expect(client.v2.images.buildFromContext('/nonexistent-context', { createTimeoutSeconds: 0 })).rejects.toMatchObject(refused)
    } finally { await client.close() }
  })

  it('pull throws ImageBuildTimeoutError for a build no builder took', async () => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'img_1' } },
      { status: 200, body: image('failed', { error: 'queue_timed_out' }) },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const error: unknown = await client.v2.images.pull('python:3.12', { createTimeoutSeconds: 20 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(ImageBuildTimeoutError)
      expect(error).toMatchObject({ imageId: 'img_1', reason: 'queue_timed_out', message: 'image build of img_1 timed out waiting for a builder (queue_timed_out)' })
      expect(jsonBody(api.requests[0]!)).toMatchObject({ create_timeout_seconds: 20 })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('createFromBuild throws ImageBuildTimeoutError for a build no builder took, creating no sandbox', async () => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'img_1' } },
      { status: 200, body: image('queued') },
      { status: 200, body: image('failed', { error: 'queue_timed_out' }) },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const error: unknown = await client.v2.createFromBuild(ImageBuilder.fromDockerfile('FROM python:3.12\n')).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(ImageBuildTimeoutError)
      expect(error).toMatchObject({ imageId: 'img_1', reason: 'queue_timed_out', message: 'image build of img_1 timed out waiting for a builder (queue_timed_out); no sandbox was created' })
      expect(api.requests.some((r) => r.path.startsWith('/sandboxes'))).toBe(false)
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(['queued', 'pending'])('createFromBuild charges a %s build against createTimeoutSeconds', async (status) => {
    const api = await startFakeApi([
      { status: 202, body: { id: 'img_1' } },
      ...Array.from({ length: 10 }, () => ({ status: 200, body: image(status) })),
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      const error: unknown = await client.v2.createFromBuild(ImageBuilder.fromDockerfile('FROM python:3.12\n'), { createTimeoutSeconds: 1 }).catch((e: unknown) => e)
      expect(error).toBeInstanceOf(ImageBuildTimeoutError)
      expect(error).toMatchObject({ imageId: 'img_1', reason: undefined, message: 'image build did not start within createTimeoutSeconds (1 s); no sandbox was created' })
    } finally {
      await client.close()
      await api.close()
    }
  })
})
