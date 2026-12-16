/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { RequestTimeoutError, SandboxTerminalStateError } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'

describe('create wait error ownership', () => {
  it.each([undefined, 'newer diagnostic'])('preserves the create reason when the sandbox disappears with wait reason %s', async (reason) => {
    // Given a create diagnostic and a wait read with an optional newer reason.
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', status: 'pending', error: 'placement interrupted' } },
      { status: 200, body: { id: 'sbx', class: 'linux', status: 'booting', error: reason ?? null, name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] } },
      { status: 200, body: { sandboxes: [] } },
    ])
    const client = clientAt(api.url)
    try {
      // When the sandbox disappears during the accepted create wait.
      const pending = client.v2.create()
      // Then the latest known reason wins, falling back to the create response.
      await expect(pending).rejects.toBeInstanceOf(SandboxTerminalStateError)
      await expect(pending).rejects.toMatchObject({
        sandboxId: 'sbx', operation: 'create', state: 'destroyed', reason: reason ?? 'placement interrupted',
      })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(['create', 'createFromSnapshot', 'createMacos'] as const)('returns the handle when %s encounters a server 408 while waiting', async (route) => {
    // Given an accepted create followed by a failed API read.
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', class: 'linux', status: 'pending', wait_cap_seconds: 0, name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] } },
      { status: 408, body: { code: 'REQUEST_TIMEOUT', source: 'DAYTONA_API', message: 'request timed out' } },
    ])
    const client = clientAt(api.url)
    try {
      const acquire = {
        create: () => client.v2.create(),
        createFromSnapshot: () => client.v2.createFromSnapshot('snap_source'),
        createMacos: () => client.v2.createMacos('macos'),
      }
      // When a wait read fails after successful submission.
      const sandbox = await acquire[route]()
      // Then acquisition succeeds with the last known state, after the failed wait read.
      expect(sandbox).toMatchObject({ id: 'sbx', state: 'creating' })
      expect(api.requests.map((request) => [request.method, request.path.split('?')[0]])).toEqual([
        ['POST', { create: '/sandboxes', createFromSnapshot: '/sandboxes/from-snapshot', createMacos: '/sandboxes/macos' }[route]],
        ['GET', '/sandboxes/batch-wait'],
      ])
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('returns the handle when the batch read itself answers 404 while create waits', async () => {
    // Given an accepted create whose batched read is refused with 404.
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', class: 'linux', status: 'pending', wait_cap_seconds: 0, name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] } },
      { status: 404, body: { code: 'NOT_FOUND', source: 'DAYTONA_API', message: 'route not found' } },
    ])
    const client = clientAt(api.url)
    try {
      // When the wait's batch request fails for good (the SDK reads the
      // route's 404 as batched reads not being served).
      const sandbox = await client.v2.create()
      // Then the failed batch request is not read as the sandbox being gone.
      expect(sandbox).toMatchObject({ id: 'sbx', state: 'creating' })
      expect(api.requests.map((request) => [request.method, request.path.split('?')[0]])).toEqual([
        ['POST', '/sandboxes'],
        ['GET', '/sandboxes/batch-wait'],
      ])
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(['create', 'createFromSnapshot', 'createMacos'] as const)('preserves a server 408 when the %s POST fails', async (route) => {
    // Given a server-originated submission timeout.
    const api = await startFakeApi([{ status: 408, body: { code: 'REQUEST_TIMEOUT', source: 'DAYTONA_API', message: 'server timeout' } }])
    const client = clientAt(api.url)
    try {
      const acquire = {
        create: () => client.v2.create(),
        createFromSnapshot: () => client.v2.createFromSnapshot('snap_source'),
        createMacos: () => client.v2.createMacos('macos'),
      }
      // When submission fails before a handle is available.
      const pending = acquire[route]()
      // Then the server error is not reclassified as a client timeout.
      await expect(pending).rejects.toBeInstanceOf(RequestTimeoutError)
      await expect(pending).rejects.toMatchObject({ statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'DAYTONA_API', message: 'server timeout' })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(['create', 'createFromSnapshot', 'createMacos'] as const)('throws when %s observes a terminal sandbox state', async (route) => {
    // Given an accepted create whose sandbox fails during provisioning.
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx', class: 'linux', status: 'pending', wait_cap_seconds: 0, name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] } },
      { status: 200, body: { id: 'sbx', class: 'linux', status: 'failed', error: 'provisioning failed', name: 'sbx', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] } },
    ])
    const client = clientAt(api.url)
    try {
      const acquire = {
        create: () => client.v2.create(),
        createFromSnapshot: () => client.v2.createFromSnapshot('snap_source'),
        createMacos: () => client.v2.createMacos('macos'),
      }
      // When the wait observes the terminal state.
      const pending = acquire[route]()
      // Then the error identifies the failed sandbox for recovery.
      await expect(pending).rejects.toBeInstanceOf(SandboxTerminalStateError)
      await expect(pending).rejects.toMatchObject({
        sandboxId: 'sbx', operation: 'create', state: 'error', rawState: 'failed', reason: 'provisioning failed',
      })
    } finally {
      await client.close()
      await api.close()
    }
  })
})
