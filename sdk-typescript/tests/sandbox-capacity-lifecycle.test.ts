/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createDaytonaError } from '../src/v2/errors/DaytonaError'
import { createSandbox } from './helpers/sandbox'
import { clientAt } from './helpers/client'

const detail = {
  id: 'sbx', class: 'linux', status: 'running', name: 'sbx',
  cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [],
}

describe('capacity retry lifecycle readiness', () => {
  beforeEach(() => jest.useFakeTimers({ doNotFake: ['nextTick', 'setImmediate'] }))
  afterEach(() => { jest.useRealTimers(); jest.restoreAllMocks() })

  it.each([false, true])('deducts only refused create attempts, pauses and the reported hold (retry: %s)', async (retry) => {
    // Given a one-second refusal, one-second pause and a three-second accepted POST.
    const client = clientAt('https://api.example', { requestTimeoutSeconds: 1 })
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post')
    if (retry) post.mockImplementationOnce(async () => {
      jest.setSystemTime(Date.now() + 1000)
      throw createDaytonaError('busy', 503)
    })
    post.mockImplementationOnce(async () => {
      jest.setSystemTime(Date.now() + 3000)
      return { data: { id: 'sbx', status: 'pending', wait_cap_seconds: 1 } }
    })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: { sandboxes: [detail] } })
    try {
      // When creating with five seconds, a one-second server hold is reported.
      const result = client.v2.create({ waitSeconds: 5 })
      await jest.advanceTimersByTimeAsync(1000)
      await jest.advanceTimersByTimeAsync(25)
      // Then the accepted POST's latency is not charged a second time.
      await expect(result).resolves.toMatchObject({ state: 'started' })
      const readinessMs = (get.mock.calls[0]?.[1]?.timeout ?? Infinity) - 5000
      const remainingMs = retry ? 2000 : 4000
      expect(readinessMs).toBeLessThanOrEqual(remainingMs)
      expect(readinessMs).toBeGreaterThan(remainingMs - 100)
      expect(post.mock.calls[0]?.[1]).toMatchObject({ wait_seconds: 5 })
      expect(post.mock.calls[0]?.[2]).toMatchObject({ timeout: 10_000 })
      if (retry) expect(post.mock.calls[0]).toEqual(post.mock.calls[1])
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
    // Given a one-second refusal, one-second pause and a two-second accepted POST.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post').mockImplementationOnce(async () => {
      jest.setSystemTime(Date.now() + 1000)
      throw createDaytonaError('busy', 503)
    })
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
      // Then only the refusal and pause reduce readiness (less batch collection).
      await expect(result).resolves.toBeUndefined()
      expect(post.mock.calls.map(([path]) => path)).toEqual([`/sandboxes/sbx/${method}`, `/sandboxes/sbx/${method}`])
      expect(get).toHaveBeenCalledTimes(1)
      // Batched reads keep five seconds of request slack beyond the hold.
      const timeout = (get.mock.calls[0]?.[1]?.timeout ?? Infinity) - (byId ? 5000 : 0)
      expect(timeout).toBeGreaterThan(2900)
      expect(timeout).toBeLessThanOrEqual(3000)
      expect(get.mock.invocationCallOrder[0]).toBeGreaterThan(post.mock.invocationCallOrder[1] ?? Infinity)
    } finally { await client.close() }
  })

  it.each(['start', 'resume'] as const)('%s with zero keeps unlimited readiness after acceptance', async (method) => {
    // Given an unlimited lifecycle budget.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post').mockResolvedValue({ data: {}, headers: {} })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: detail })
    const sandbox = createSandbox('sbx', api)
    try {
      // When submission succeeds.
      await sandbox[method]({ timeoutSeconds: 0 })
      // Then readiness still runs with unbounded rounds.
      expect(post).toHaveBeenCalledTimes(1)
      expect(get).toHaveBeenCalledWith('/sandboxes/sbx', expect.objectContaining({ timeout: 35_000, params: expect.objectContaining({ timeout_ms: 30_000 }) }))
    } finally { await client.close() }
  })

  it.each(['start', 'resume'] as const)('%s with zero retries capacity refusals past sixty seconds', async (method) => {
    // Given an unlimited lifecycle budget and a refusal with a long retry hint.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const error = createDaytonaError('busy', 503, undefined, undefined, { retryAfterSeconds: 61 })
    const post = jest.spyOn(api, 'post').mockRejectedValueOnce(error).mockResolvedValue({ data: {}, headers: {} })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: detail })
    const sandbox = createSandbox('sbx', api)
    try {
      // When the pause exceeds the default sixty-second budget.
      const result = sandbox[method]({ timeoutSeconds: 0 })
      await jest.advanceTimersByTimeAsync(60_000)
      expect(post).toHaveBeenCalledTimes(1)
      await jest.advanceTimersByTimeAsync(1000)
      // Then a second submission succeeds and readiness remains unlimited.
      await expect(result).resolves.toBeUndefined()
      expect(post).toHaveBeenCalledTimes(2)
      expect(get).toHaveBeenCalledWith('/sandboxes/sbx', expect.objectContaining({ timeout: 35_000, params: expect.objectContaining({ timeout_ms: 30_000 }) }))
    } finally { await client.close() }
  })

  it.each(['start', 'resume'] as const)('%s keeps the full readiness budget after a late accepted POST without refusals', async (method) => {
    // Given an accepted request taking longer than the readiness budget.
    const client = clientAt('https://api.example')
    const api = client.v2['api']
    const post = jest.spyOn(api, 'post').mockImplementation(async () => {
      jest.setSystemTime(Date.now() + 6000)
      return { data: {}, headers: {} }
    })
    const get = jest.spyOn(api, 'get').mockResolvedValue({ data: detail })
    const sandbox = createSandbox('sbx', api)
    try {
      // When checking readiness after acceptance.
      await expect(sandbox[method]({ timeoutSeconds: 5 })).resolves.toBeUndefined()
      // Then the accepted request does not consume readiness.
      expect(post).toHaveBeenCalledTimes(1)
      expect(get).toHaveBeenCalledWith('/sandboxes/sbx', expect.objectContaining({ timeout: 5000, params: expect.objectContaining({ timeout_ms: 5000 }) }))
    } finally { await client.close() }
  })
})
