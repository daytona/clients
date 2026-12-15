/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createDaytonaError } from '../src/v2/errors/DaytonaError'
import { rememberRetryAfter } from '../src/v2/retryAfterHint'
import { ImageBuilder } from '../src/v2/Image'
import { imageWire } from './artifactFixtures'
import { startFakeApi } from './networkPolicyTestServer'
import { clientAt } from './helpers/client'

describe('sandbox capacity refusal retries', () => {
  beforeEach(() => jest.useFakeTimers({ doNotFake: ['nextTick', 'setImmediate'] }))
  afterEach(() => { jest.useRealTimers(); jest.restoreAllMocks() })

  it.each(['create', 'createFromSnapshot', 'createMacos', 'createGpu', 'createFromBuild'] as const)(
    '%s retries a 503 hint with the same body and key', async (method) => {
      // Given a capacity refusal followed by acceptance.
      const client = clientAt('https://api.example')
      const post = jest.spyOn(client.v2['api'], 'post')
      const offset = method === 'createFromBuild' ? 1 : 0
      if (method === 'createFromBuild') {
        post.mockResolvedValueOnce({ data: { id: 'img_ready' } })
        jest.spyOn(client.v2['api'], 'get').mockResolvedValue({ data: imageWire({ id: 'img_ready', status: 'ready' }) })
      }
      post.mockRejectedValueOnce(createDaytonaError('busy', 503, 'CAPACITY_PENDING', 'DAYTONA_API', { retryAfterSeconds: 2 }))
        .mockResolvedValue({ data: { id: 'new', status: 'running' } })
      try {
        // When submitting through each create family.
        const acquire = {
          create: () => client.v2.create('img_source'),
          createFromSnapshot: () => client.v2.createFromSnapshot('snap_source'),
          createMacos: () => client.v2.createMacos('macos'),
          createGpu: () => client.v2.createGpu('img_source'),
          createFromBuild: () => client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine')),
        }
        const result = acquire[method]().catch((error: unknown) => error)
        await jest.advanceTimersByTimeAsync(1999)
        expect(post).toHaveBeenCalledTimes(offset + 1)
        await jest.advanceTimersByTimeAsync(1)
        // Then only the refused request is repeated, without changing identity or hold.
        expect(await result).toMatchObject({ id: 'new' })
        expect(post).toHaveBeenCalledTimes(offset + 2)
        expect(post.mock.calls[offset]).toEqual(post.mock.calls[offset + 1])
        expect(post.mock.calls[offset]?.[1]).toMatchObject({ wait_seconds: 60 })
      } finally { await client.close() }
    },
  )

  it.each(['OVERLOADED', 'RATE_LIMITED'])('retries 429 %s using its Retry-After header', async (code) => {
    // Given a transient 429 with a header but no body hint.
    const client = clientAt('https://api.example')
    const refusal = createDaytonaError('busy', 429, code)
    rememberRetryAfter(refusal, '3')
    const post = jest.spyOn(client.v2['api'], 'post').mockRejectedValueOnce(refusal).mockResolvedValue({ data: { id: 'new', status: 'running' } })
    try {
      // When the hinted pause elapses.
      const result = client.v2.create().catch((error: unknown) => error)
      await jest.advanceTimersByTimeAsync(2999)
      expect(post).toHaveBeenCalledTimes(1)
      await jest.advanceTimersByTimeAsync(1)
      // Then the create succeeds after one retry.
      expect(await result).toMatchObject({ id: 'new' })
      expect(post).toHaveBeenCalledTimes(2)
    } finally { await client.close() }
  })

  it.each([[429, 'LIMIT_EXCEEDED'], [500, 'INTERNAL_ERROR'], [409, 'SANDBOX_TRANSITION_IN_PROGRESS']] as const)(
    'preserves %s %s without retry', async (status, code) => {
      // Given a refusal that is unsafe or useless to retry.
      const client = clientAt('https://api.example')
      const error = createDaytonaError('refused', status, code)
      const post = jest.spyOn(client.v2['api'], 'post').mockRejectedValue(error)
      try {
        // When creating, then the original error is thrown immediately.
        await expect(client.v2.create()).rejects.toBe(error)
        expect(post).toHaveBeenCalledTimes(1)
        expect(jest.getTimerCount()).toBe(0)
      } finally { await client.close() }
    },
  )

  it('retries a real 429 envelope using the transport-mapped header', async () => {
    // Given a real HTTP refusal with only a Retry-After header.
    const api = await startFakeApi([
      { status: 429, body: { source: 'DAYTONA_API', code: 'OVERLOADED', message: 'busy' }, headers: { 'Retry-After': '2' } },
      { status: 202, body: { id: 'new', status: 'running' } },
    ])
    const client = clientAt(api.url)
    const failed = new Promise<void>((resolve) => {
      client.v2['api'].interceptors.response.use(undefined, (error: unknown) => { resolve(); throw error })
    })
    try {
      // When the mapped refusal reaches the capacity retry.
      const result = client.v2.create()
      await failed
      await jest.advanceTimersByTimeAsync(2000)
      // Then identical wire requests succeed, including the same generated key.
      await expect(result).resolves.toMatchObject({ id: 'new' })
      expect(api.requests).toHaveLength(2)
      expect(api.requests[0]?.body).toBe(api.requests[1]?.body)
      expect(api.requests[0]?.headers['idempotency-key']).toBe(api.requests[1]?.headers['idempotency-key'])
    } finally { await client.close(); await api.close() }
  })
})
