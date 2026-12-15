/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ClientClosedError, createDaytonaError } from '../src/v2/errors/DaytonaError'
import { SandboxCapacityBudget } from '../src/v2/sandboxCapacityRetry'
import { createHttpClient } from '../src/v2/http'
import { MAX_TIMER_DELAY_MS } from '../src/v2/options'
import { clientAt } from './helpers/client'

describe('capacity admission budget', () => {
  beforeEach(() => jest.useFakeTimers({ doNotFake: ['nextTick', 'setImmediate'] }))
  afterEach(() => { jest.useRealTimers(); jest.restoreAllMocks() })

  it('backs off at 1, 2, 4, 8 then 10 seconds and returns the last refusal', async () => {
    // Given repeated capacity refusals under the default create budget.
    const client = clientAt('https://api.example')
    const attempts: number[] = []
    const errors: Error[] = []
    const start = Date.now()
    jest.spyOn(client.v2['api'], 'post').mockImplementation(async () => {
      attempts.push(Date.now() - start)
      const error = createDaytonaError('busy', 503, 'SERVICE_UNAVAILABLE')
      errors.push(error)
      throw error
    })
    try {
      // When the default budget cannot admit another complete pause.
      const result = client.v2.create().catch((error: unknown) => error)
      await jest.advanceTimersByTimeAsync(60_000)
      // Then exponential fallback caps at ten seconds and preserves the last error.
      expect(await result).toBe(errors.at(-1))
      expect(attempts).toEqual([0, 1000, 3000, 7000, 15_000, 25_000, 35_000, 45_000, 55_000])
    } finally { await client.close() }
  })

  it.each([0, 1])('does not pause when waitSeconds %s cannot admit a retry', async (waitSeconds) => {
    // Given a refusal whose fallback delay fills the entire budget.
    const client = clientAt('https://api.example')
    const error = createDaytonaError('busy', 503)
    const post = jest.spyOn(client.v2['api'], 'post').mockRejectedValue(error)
    try {
      // When creating, then no pause or second request is made.
      await expect(client.v2.create({ waitSeconds })).rejects.toBe(error)
      expect(post).toHaveBeenCalledTimes(1)
      expect(jest.getTimerCount()).toBe(0)
    } finally { await client.close() }
  })

  it.each([0, 12_000])('honors a body hint of %s ms instead of fallback or the ten-second cap', async (hint) => {
    // Given a 503 carrying even the normally non-retryable quota code.
    const api = createHttpClient('https://api.example')
    const attempt = jest.fn().mockRejectedValueOnce(createDaytonaError('busy', 503, 'LIMIT_EXCEEDED', undefined, { retryAfterMs: hint })).mockResolvedValue('accepted')
    // When the exact hint elapses.
    const result = new SandboxCapacityBudget(60).submit(api, attempt)
    if (hint > 0) {
      await jest.advanceTimersByTimeAsync(hint - 1)
      expect(attempt).toHaveBeenCalledTimes(1)
    }
    await jest.advanceTimersByTimeAsync(hint === 0 ? 0 : 1)
    // Then admission succeeds without altering that hint.
    await expect(result).resolves.toBe('accepted')
    expect(attempt).toHaveBeenCalledTimes(2)
  })

  it('treats a budget above the timer maximum as unlimited', async () => {
    // Given a budget and hint too large for a single timer.
    const api = createHttpClient('https://api.example')
    const attempt = jest.fn().mockRejectedValueOnce(createDaytonaError('busy', 503, undefined, undefined, { retryAfterMs: MAX_TIMER_DELAY_MS + 1000 })).mockResolvedValue('accepted')
    // When the long hint is waited in timer-sized steps.
    const result = new SandboxCapacityBudget(MAX_TIMER_DELAY_MS / 1000 + 1).submit(api, attempt)
    await jest.advanceTimersByTimeAsync(MAX_TIMER_DELAY_MS)
    expect(attempt).toHaveBeenCalledTimes(1)
    await jest.advanceTimersByTimeAsync(1000)
    // Then a retry is still admitted, with no overflow to a one-ms timer.
    await expect(result).resolves.toBe('accepted')
  })

  it('ends a backoff immediately when the owning client closes', async () => {
    // Given a client sleeping after a capacity refusal.
    const client = clientAt('https://api.example')
    const post = jest.spyOn(client.v2['api'], 'post').mockRejectedValue(createDaytonaError('busy', 503))
    const result = client.v2.create().catch((error: unknown) => error)
    await jest.advanceTimersByTimeAsync(0)
    // When the owner closes.
    await client.close()
    // Then no retry or timer survives the close.
    expect(await result).toBeInstanceOf(ClientClosedError)
    expect(post).toHaveBeenCalledTimes(1)
    expect(jest.getTimerCount()).toBe(0)
  })

  it.each(['accepted', 'failed'] as const)('preserves an admitted POST outcome when it finishes late: %s', async (outcome) => {
    // Given a retry admitted with one second remaining.
    const client = clientAt('https://api.example', { requestTimeoutSeconds: 11 })
    const actualError = createDaytonaError('actual failure', 500)
    const post = jest.spyOn(client.v2['api'], 'post')
      .mockRejectedValueOnce(createDaytonaError('old refusal', 503))
      .mockImplementationOnce(async () => {
        jest.setSystemTime(Date.now() + 3000)
        if (outcome === 'failed') throw actualError
        return { data: { id: 'new', status: 'pending', wait_cap_seconds: 2 } }
      })
    try {
      // When the admitted POST finishes after admission's deadline.
      const result = client.v2.create({ waitSeconds: 2 }).catch((error: unknown) => error)
      await jest.advanceTimersByTimeAsync(1000)
      // Then the actual outcome wins and the original long-poll deadline is kept.
      if (outcome === 'accepted') expect(await result).toMatchObject({ id: 'new' })
      else expect(await result).toBe(actualError)
      expect(post).toHaveBeenCalledTimes(2)
      expect(post.mock.calls[1]?.[2]).toHaveProperty('timeout', 11_000)
    } finally { await client.close() }
  })
})
