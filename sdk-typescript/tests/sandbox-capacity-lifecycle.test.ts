/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createDaytonaError, RequestTimeoutError } from '../src/v2/errors/DaytonaError'
import { createSandbox } from './helpers/sandbox'
import { clientAt } from './helpers/client'

const detail = {
  id: 'sbx', class: 'linux', status: 'running', name: 'sbx',
  cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [],
}

describe('capacity retry lifecycle readiness', () => {
  beforeEach(() => jest.useFakeTimers({ doNotFake: ['nextTick', 'setImmediate'] }))
  afterEach(() => { jest.useRealTimers(); jest.restoreAllMocks() })

  it('charges create submission retries and latency to readiness, ignoring an unrequested server hold', async () => {
    // Given one second of backoff and two seconds in the accepted POST.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    jest.spyOn(api, 'post').mockRejectedValueOnce(createDaytonaError('busy', 503))
      .mockImplementationOnce(async () => {
        jest.setSystemTime(Date.now() + 2000)
        return { data: { id: 'sbx', status: 'pending', wait_cap_seconds: 60 } }
      })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [detail] } })
    try {
      // When creating with a five-second total budget.
      const result = client.v2.create({ waitSeconds: 5 })
      await jest.advanceTimersByTimeAsync(1000)
      await jest.advanceTimersByTimeAsync(25)
      // Then local readiness observes started with only the remaining two seconds.
      await expect(result).resolves.toMatchObject({ state: 'started' })
      const readinessMs = (get.mock.calls[0]?.[1]?.timeout ?? Infinity) - 5000
      expect(readinessMs).toBeLessThanOrEqual(2000)
      expect(readinessMs).toBeGreaterThan(1900)
    } finally { await client.close() }
  })

  it('returns an accepted create immediately at waitSeconds zero', async () => {
    // Given an accepted but not yet started sandbox.
    const client = clientAt('https://api.example')
    jest.spyOn(client.v2['api'], 'post').mockResolvedValue({ data: { id: 'sbx', status: 'pending' } })
    const get = jest.spyOn(client.v2['api'], 'get')
    try {
      // When creating without waiting, then readiness sends no request.
      await expect(client.v2.create({ waitSeconds: 0 })).resolves.toMatchObject({ id: 'sbx', state: 'creating' })
      expect(get).not.toHaveBeenCalled()
    } finally { await client.close() }
  })

  it.each([
    ['start', false], ['resume', false], ['start', true], ['resume', true],
  ] as const)('%s succeeds after a refusal (by-id: %s) with only the remaining readiness budget', async (method, byId) => {
    // Given a refusal followed by a two-second accepted submission.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post').mockRejectedValueOnce(createDaytonaError('busy', 503))
      .mockImplementationOnce(async () => {
        jest.setSystemTime(Date.now() + 2000)
        return { data: {}, headers: {} }
      })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: byId ? { sandboxes: [detail] } : detail })
    const sandbox = createSandbox('sbx', api)
    try {
      // When retrying within five seconds through either public entry point.
      const result = byId ? client.v2[method]('sbx', { timeoutSeconds: 5 }) : sandbox[method]({ timeoutSeconds: 5 })
      await jest.advanceTimersByTimeAsync(1000)
      await jest.advanceTimersByTimeAsync(25)
      // Then the two-second readiness remainder (less batch collection) is used.
      await expect(result).resolves.toBeUndefined()
      expect(post.mock.calls.map(([path]) => path)).toEqual([`/sandboxes/sbx/${method}`, `/sandboxes/sbx/${method}`])
      expect(get).toHaveBeenCalledTimes(1)
      // Batched reads keep five seconds of request slack beyond the hold.
      const timeout = (get.mock.calls[0]?.[1]?.timeout ?? Infinity) - (byId ? 5000 : 0)
      expect(timeout).toBeGreaterThan(1900)
      expect(timeout).toBeLessThanOrEqual(2000)
      expect(get.mock.invocationCallOrder[0]).toBeGreaterThan(post.mock.invocationCallOrder[1] ?? Infinity)
    } finally { await client.close() }
  })

  it.each(['start', 'resume'] as const)('%s with zero retries no refusal but keeps unlimited readiness after acceptance', async (method) => {
    // Given zero, which disables capacity retries but not the readiness wait.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post').mockResolvedValue({ data: {}, headers: {} })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: detail })
    const sandbox = createSandbox('sbx', api)
    try {
      // When the sole submission succeeds.
      await sandbox[method]({ timeoutSeconds: 0 })
      // Then readiness still runs with unbounded rounds.
      expect(post).toHaveBeenCalledTimes(1)
      expect(get).toHaveBeenCalledWith('/sandboxes/sbx', expect.objectContaining({ timeout: 35_000, params: expect.objectContaining({ timeout_ms: 30_000 }) }))
    } finally { await client.close() }
  })

  it.each(['start', 'resume'] as const)('%s with zero preserves a capacity refusal without retry', async (method) => {
    // Given a zero retry budget and a refused submission.
    const client = clientAt('https://api.example')
    const error = createDaytonaError('busy', 503)
    const post = jest.spyOn(client.v2['api'], 'post').mockRejectedValue(error)
    try {
      // When submitting by id, then the refusal returns without any timer.
      await expect(client.v2[method]('sbx', { timeoutSeconds: 0 })).rejects.toBe(error)
      expect(post).toHaveBeenCalledTimes(1)
      expect(jest.getTimerCount()).toBe(0)
    } finally { await client.close() }
  })

  it.each(['start', 'resume'] as const)('%s does not start a new readiness budget after a late accepted POST', async (method) => {
    // Given an accepted request that consumes the entire shared budget.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post').mockImplementation(async () => {
      jest.setSystemTime(Date.now() + 6000)
      return { data: {}, headers: {} }
    })
    const get = jest.spyOn(api, 'get')
    const sandbox = createSandbox('sbx', api)
    try {
      // When checking readiness after acceptance.
      await expect(sandbox[method]({ timeoutSeconds: 5 })).rejects.toBeInstanceOf(RequestTimeoutError)
      // Then no second POST or late readiness read is sent.
      expect(post).toHaveBeenCalledTimes(1)
      expect(get).not.toHaveBeenCalled()
    } finally { await client.close() }
  })
})
