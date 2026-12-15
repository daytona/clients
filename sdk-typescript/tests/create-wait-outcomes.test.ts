/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { RequestTimeoutError, Sandbox, TransferCancelledError } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'

afterEach(() => jest.restoreAllMocks())

// These outcomes cannot be sent as HTTP responses: the wait's own deadline,
// caller cancellation and non-SDK implementation failures. Keep HTTP submission
// real and replace only the internal wait that produces them.
it('returns the queued handle when the local create wait budget expires', async () => {
  // Given an accepted create whose internal wait runs out of time.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', status: 'queued', wait_cap_seconds: 0 } }])
  const client = clientAt(api.url)
  jest.spyOn(Sandbox.prototype, 'waitUntilCreated').mockRejectedValueOnce(new RequestTimeoutError('wait expired', { source: 'SDK' }))
  try {
    // When creating, then timeout is not reclassified as terminal failure.
    await expect(client.v2.create()).resolves.toMatchObject({ id: 'sbx', state: 'queued' })
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([new TransferCancelledError(), new TypeError('unexpected wait failure')])('propagates a wait failure unchanged: %p', async (failure) => {
  // Given an accepted create whose wait is cancelled or fails unexpectedly.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', status: 'pending', wait_cap_seconds: 0 } }])
  const client = clientAt(api.url)
  jest.spyOn(Sandbox.prototype, 'waitUntilCreated').mockRejectedValueOnce(failure)
  try {
    // When creating, then the exact failure still escapes.
    await expect(client.v2.create()).rejects.toBe(failure)
  } finally {
    await client.close()
    await api.close()
  }
})
