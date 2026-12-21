/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// How many requests a sandbox wait spends: the reads the server answers at
// once are spaced out, a stop's long poll is held through `stopping`, and a
// fork waits for the state its source moves to.
// sdk-python/tests/test_wait_request_budget.py and
// sdk-go/wait_request_budget_test.go hold the same expectations.

import { waitQueryKey } from '../src/v2/events'
import { createHttpClient } from '../src/v2/http'
import { forkWaitStates } from '../src/v2/Sandbox'
import type { SandboxClass, SandboxState } from '../src/v2/types'
import { PollSpacing, WAIT_FOR_STATE_MAX_INTERVAL_MS, WAIT_FOR_STATE_MIN_INTERVAL_MS } from '../src/v2/waitConstants'
import { createSandbox } from './helpers/sandbox'

const detail = (id: string, status: string): Record<string, unknown> => ({
  id, class: 'linux', status, name: id, cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [], persistent: true,
})

describe('poll spacing', () => {
  it('doubles while the state stays and resets on a change', () => {
    const spacing = new PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_MS, WAIT_FOR_STATE_MAX_INTERVAL_MS)
    expect(Array.from({ length: 6 }, () => spacing.observe('pending', 0))).toEqual([200, 400, 800, 1600, 2000, 2000])
    expect(spacing.observe('running', 0)).toBe(200)
  })

  it('follows a read that took longer than the spacing at once', () => {
    const spacing = new PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_MS, WAIT_FOR_STATE_MAX_INTERVAL_MS)
    spacing.observe('pending', 0)
    spacing.observe('pending', 0)
    // A read the server held for 30 s: no pause before the next one.
    expect(spacing.observe('pending', 30_000)).toBe(0)
  })

  it('doubles for reads slower than its floor', () => {
    // A slow network (300 ms a read) does not hold the spacing at its floor:
    // the next read starts the spacing after this one began.
    const spacing = new PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_MS, WAIT_FOR_STATE_MAX_INTERVAL_MS)
    expect(Array.from({ length: 5 }, () => spacing.observe('pending', 300))).toEqual([0, 100, 500, 1300, 1700])
  })
})

it.each([
  [undefined, 'wait'],
  ['running', 'wait'],
  ['stopping', 'wait_exact'],
  ['deleting', 'wait'],
] as const)('holds a stop wait exactly once the sandbox is stopping (observed %p)', (observed, key) => {
  expect(waitQueryKey('stopped', ['destroying', 'destroyed', 'error'], observed)).toBe(key)
})

it.each([
  ['started', 'linux', undefined, ['started']],
  ['creating', 'linux', undefined, ['started']],
  ['queued', 'linux', undefined, ['started']],
  ['starting', 'macos', undefined, ['started']],
  ['paused', 'linux', undefined, ['paused']],
  ['pausing', 'linux', undefined, ['paused']],
  ['pausing', 'linux', false, ['stopped']],
  ['paused', 'macos', undefined, ['stopped']],
  ['paused', 'unknown', undefined, ['paused', 'stopped']],
  ['pausing', 'unknown', false, ['stopped']],
  ['stopping', 'linux', undefined, ['stopped']],
  ['stopped', 'linux', true, ['stopped']],
  ['unknown', 'linux', undefined, ['started', 'paused', 'stopped']],
  ['error', 'linux', undefined, ['started', 'paused', 'stopped']],
] as const)('a fork of a %s %s source (memory %p) waits for %p', (source, sandboxClass, memory, states) => {
  expect(forkWaitStates(source as SandboxState, sandboxClass as SandboxClass, memory)).toEqual(states)
})

describe('sandbox waits without the events stream', () => {
  const savedEvents = process.env['DAYTONA_SANDBOX_EVENTS']
  beforeEach(() => {
    process.env['DAYTONA_SANDBOX_EVENTS'] = '0'
    jest.useFakeTimers({ doNotFake: ['nextTick', 'setImmediate'] })
  })
  afterEach(() => {
    if (savedEvents === undefined) delete process.env['DAYTONA_SANDBOX_EVENTS']
    else process.env['DAYTONA_SANDBOX_EVENTS'] = savedEvents
    jest.useRealTimers()
    jest.restoreAllMocks()
  })

  it('reads a stop once while stopping, then holds until stopped', async () => {
    const api = createHttpClient('https://api.example', 'key')
    const get = jest.spyOn(api, 'get')
      .mockResolvedValueOnce({ data: detail('sbx', 'stopping') })
      .mockResolvedValueOnce({ data: detail('sbx', 'stopped') })
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'sbx', status: 'stopping' }, headers: {} })
    const sandbox = createSandbox(detail('sbx', 'running') as never, api)

    const stopping = sandbox.stop({ timeoutSeconds: 60 })
    await jest.advanceTimersByTimeAsync(1_000)
    await stopping

    expect(sandbox.state).toBe('stopped')
    const params = get.mock.calls.map((call) => (call[1] as { params?: Record<string, unknown> } | undefined)?.params)
    expect(params).toEqual([
      { wait: 'stopped', timeout_ms: 30_000 },
      { wait_exact: 'stopped', timeout_ms: 30_000 },
    ])
  })

  it('waits for started when the fork source is read while it starts', async () => {
    // The source read lags the start the API already saw: it is forked as a
    // running sandbox, so its fork comes up started, and the wait ends there
    // instead of waiting out its budget for `stopped`.
    const api = createHttpClient('https://api.example', 'key')
    const get = jest.spyOn(api, 'get').mockImplementation(async (path, config) => {
      if (path === '/sandboxes/src') return { data: detail('src', 'pending') }
      const params = (config as { params?: Record<string, unknown> } | undefined)?.params
      return { data: detail('fork', params === undefined ? 'pending' : 'running') }
    })
    jest.spyOn(api, 'post').mockResolvedValue({ data: { id: 'fork', status: 'pending', forked_from: 'src' }, headers: {} })
    const source = createSandbox(detail('src', 'running') as never, api)

    const forking = source.fork({ waitSeconds: 60 })
    await jest.advanceTimersByTimeAsync(1_000)
    const fork = await forking

    expect(fork.state).toBe('started')
    const last = get.mock.calls[get.mock.calls.length - 1]
    expect(last?.[0]).toBe('/sandboxes/fork')
    expect((last?.[1] as { params?: Record<string, unknown> } | undefined)?.params).toMatchObject({ wait: 'running' })
  })

  it('spaces out reads of an unchanged state in a wait for several states', async () => {
    const api = createHttpClient('https://api.example', 'key')
    const readAt: number[] = []
    let reads = 0
    jest.spyOn(api, 'get').mockImplementation(async () => {
      readAt.push(Date.now())
      reads++
      return { data: detail('sbx', reads > 6 ? 'stopped' : 'pending') }
    })
    const sandbox = createSandbox(detail('sbx', 'pending') as never, api)

    const waiting = sandbox.wait({ until: ['stopped', 'paused'], timeoutSeconds: 0 })
    await jest.advanceTimersByTimeAsync(10_000)
    await waiting

    // Plain reads (a wait for several states holds no long poll): 200 ms after
    // the first, doubling up to 2 s while the sandbox stays `pending`.
    expect(readAt.slice(1).map((at, index) => at - (readAt[index] ?? 0))).toEqual([200, 400, 800, 1600, 2000, 2000])
  })
})
