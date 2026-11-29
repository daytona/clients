/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// `sandbox.restart()`: the request, its typed refusals and its wait. A restart
// ends in `started`, the state it begins in, so the wait counts `started` only
// after it has seen the sandbox leave it. The Python twin is
// tests/test_sandbox_restart.py, the Go one sandbox_restart_test.go.

import { WaitHub } from '../src/v2/events'
import type { WaitOutcome } from '../src/v2/events'
import { createHttpClient } from '../src/v2/http'
import { BadRequestError, ConflictError, NotSupportedForClassError, OrgSuspendedError, RequestTimeoutError, SandboxTerminalStateError } from '../src/v2/errors/DaytonaError'
import type { SandboxState } from '../src/v2/types'
import { createSandbox } from './helpers/sandbox'
import { startFakeApi } from './networkPolicyTestServer'

const PUBLIC: Record<string, SandboxState> = {
  assigned: 'creating',
  booting: 'starting',
  running: 'started',
  stopping: 'stopping',
  stopped: 'stopped',
  failed: 'error',
}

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
  const { sandbox, post } = polling(['running'])

  await expect(sandbox.restart({ timeoutSeconds: -1 })).rejects.toBeInstanceOf(BadRequestError)
  await expect(sandbox.restart({ timeout: 5 } as never)).rejects.toThrow('`timeout` was renamed to `timeoutSeconds` (seconds)')
  expect(post).not.toHaveBeenCalled()
})

it.each([
  { status: 409, code: 'NOT_SUPPORTED_FOR_CLASS', errorClass: NotSupportedForClassError },
  { status: 409, code: 'CONFLICT', errorClass: ConflictError },
  { status: 402, code: 'ORG_SUSPENDED', errorClass: OrgSuspendedError },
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

it('does not end on the started state the events hub holds', async () => {
  // A hub that holds the sandbox's last reported state (`running`, from
  // before the restart) and then delivers the restart's frames in order, as
  // the real hub does for each wait registered on it.
  const api = createHttpClient('http://api.invalid')
  jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping' }, headers: {} })
  let held = 'running'
  // A read shows what the hub last reported.
  const get = jest.spyOn(api, 'get').mockImplementation(async () => ({ data: detail(held) }))
  const hub = new WaitHub('http://api.invalid', 'key', { enabled: true }, async () => { throw new Error('unexpected socket') }, api)
  const frames = ['stopping', 'stopped', 'booting', 'running']
  jest.spyOn(hub, 'wait').mockImplementation(async (id, predicate, options) => {
    for (;;) {
      const frame: WaitOutcome = { state: PUBLIC[held]!, rawState: held }
      if (predicate.states.has(frame.state)) return frame
      if (predicate.terminalStates.has(frame.state)) throw new SandboxTerminalStateError(id, frame.state, { rawState: held })
      options?.onObserved?.(frame)
      const next = frames.shift()
      if (next === undefined) throw new RequestTimeoutError('sandbox failed to reach the requested state before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
      held = next
    }
  })
  const sandbox = createSandbox('sbx', api, undefined, undefined, undefined, {}, undefined, undefined, hub)

  await sandbox.restart({ timeoutSeconds: 30 })

  expect(sandbox.state).toBe('started')
  expect(frames).toEqual([])
  // A target event is followed by one read that fills in the handle.
  expect(get.mock.calls.length).toBeGreaterThan(0)
})
