/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ImageBuilder, SandboxTerminalStateError } from '../src/v2/index'
import type { CreateSandboxOptions } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { PlannedResponse } from './networkPolicyTestServer'

const sources = ['create', 'createFromSnapshot', 'createMacos', 'createGpu', 'createFromBuild'] as const
type Source = typeof sources[number]
const terminalStates = [
  ['failed', 'error'], ['lost', 'error'], ['deleting', 'destroying'], ['deleted', 'destroyed'],
] as const
const detail = { id: 'sbx', name: 'sbx', class: 'linux', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [] }

function buildResponses(source: Source): PlannedResponse[] {
  return source === 'createFromBuild' ? [
    { status: 202, body: { id: 'img_ready' } },
    { status: 200, body: {
      id: 'img_ready', name: 'base', anonymous: false, region_ids: ['region-a'], class: 'linux',
      created_at: '2026-09-30T00:00:00Z', updated_at: '2026-09-30T02:00:00Z',
      origin: 'registry', region_id: 'region-a', retention: 'permanent', status: 'ready',
      format_version: 2, format_outdated: false, platform: false, default: false, deprecated: false,
    } },
  ] : []
}

function create(client: ReturnType<typeof clientAt>, source: Source, options: CreateSandboxOptions) {
  switch (source) {
    case 'create': return client.v2.create('img_source', options)
    case 'createFromSnapshot': return client.v2.createFromSnapshot('snap_source', options)
    case 'createMacos': return client.v2.createMacos('macos', options)
    case 'createGpu': return client.v2.createGpu('img_source', options)
    case 'createFromBuild': return client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), options)
    default: {
      const unreachable: never = source
      throw new TypeError(`unknown source: ${unreachable}`)
    }
  }
}

describe.each(sources)('%s terminal state', (source) => {
  it.each(terminalStates)('throws immediately on %s even with no wait', async (status, state) => {
    // Given a create response that already reports failure.
    const api = await startFakeApi([
      ...buildResponses(source),
      { status: 202, body: { id: 'sbx', status, error: 'provisioning failed' } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      // When creating without a wait.
      const pending = create(client, source, { waitSeconds: 0 })
      // Then failure is not returned as a usable handle, and no wait read occurs.
      await expect(pending).rejects.toBeInstanceOf(SandboxTerminalStateError)
      await expect(pending).rejects.toMatchObject({
        sandboxId: 'sbx', state, rawState: status, reason: 'provisioning failed', operation: 'create',
        statusCode: 409, code: 'CONFLICT', source: 'SDK',
      })
      expect(api.requests).toHaveLength(source === 'createFromBuild' ? 3 : 1)
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(terminalStates)('throws when a wait reads %s', async (status, state) => {
    // Given an accepted create followed by a terminal wait read.
    const api = await startFakeApi([
      ...buildResponses(source),
      { status: 202, body: { id: 'sbx', status: 'pending', wait_cap_seconds: 0 } },
      { status: 200, body: { ...detail, status, error: 'boot failed' } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      // When waiting for creation.
      const pending = create(client, source, { waitSeconds: 5 })
      // Then the create operation keeps the wait's status and explanation.
      await expect(pending).rejects.toBeInstanceOf(SandboxTerminalStateError)
      await expect(pending).rejects.toMatchObject({
        sandboxId: 'sbx', operation: 'create', state, rawState: status, reason: 'boot failed',
      })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('throws destroyed when the created sandbox disappears during its wait', async () => {
    // Given a created sandbox absent from the wait response.
    const api = await startFakeApi([
      ...buildResponses(source),
      { status: 202, body: { id: 'sbx', status: 'pending', wait_cap_seconds: 0 } },
      { status: 200, body: { sandboxes: [] } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      // When waiting for creation.
      const pending = create(client, source, { waitSeconds: 5 })
      // Then the error identifies the missing sandbox without inventing a wire status.
      await expect(pending).rejects.toBeInstanceOf(SandboxTerminalStateError)
      await expect(pending).rejects.toMatchObject({
        sandboxId: 'sbx', operation: 'create', state: 'destroyed', rawState: undefined,
      })
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each([401, 403, 408])('returns the queued handle when a wait read fails with %i', async (status) => {
    // Given an accepted create followed by a non-terminal SDK read failure.
    const api = await startFakeApi([
      ...buildResponses(source),
      { status: 202, body: { id: 'sbx', status: 'pending', wait_cap_seconds: 0 } },
      { status, body: { message: 'read refused' } },
    ])
    const client = clientAt(api.url, { events: { enabled: false } })
    try {
      // When creating, then a failed read does not imply a failed sandbox.
      await expect(create(client, source, { waitSeconds: 5 })).resolves.toMatchObject({ id: 'sbx', state: 'creating' })
    } finally {
      await client.close()
      await api.close()
    }
  })
})

it.each([
  { status: 'failed', waitSeconds: 5, wait_cap_seconds: 0 },
  { status: 'deleted', waitSeconds: 5, wait_cap_seconds: 5 },
])('throws for a terminal create response with wait budget %j', async (response) => {
  // Given a terminal response, even if the server spent the full wait budget.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', ...response } }])
  const client = clientAt(api.url, { events: { enabled: false } })
  try {
    // When creating with a positive budget, then terminal state still throws.
    await expect(client.v2.create({ waitSeconds: response.waitSeconds })).rejects.toMatchObject({
      sandboxId: 'sbx', operation: 'create',
    })
    expect(api.requests).toHaveLength(1)
  } finally {
    await client.close()
    await api.close()
  }
})

it('retains the last server reason when the sandbox disappears', async () => {
  // Given a queued sandbox whose last read carries a diagnostic before it disappears.
  const api = await startFakeApi([
    { status: 202, body: { id: 'sbx', status: 'queued', wait_cap_seconds: 0 } },
    { status: 200, body: { ...detail, status: 'queued', error: 'placement interrupted' } },
    { status: 200, body: { sandboxes: [] } },
  ])
  const client = clientAt(api.url, { events: { enabled: false } })
  try {
    // When the create wait can no longer find the sandbox.
    const pending = client.v2.create({ waitSeconds: 5 })
    // Then the failure retains the known server diagnostic, not the not-found message.
    await expect(pending).rejects.toMatchObject({
      sandboxId: 'sbx', operation: 'create', state: 'destroyed', rawState: undefined,
      reason: 'placement interrupted',
    })
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([
  { waitSeconds: 0, wait_cap_seconds: 0 },
  { waitSeconds: 1, wait_cap_seconds: 1 },
])('returns queued handles without a remaining wait %j', async (options) => {
  // Given an accepted create whose wait is disabled or spent by the server.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', status: 'queued', ...options } }])
  const client = clientAt(api.url, { events: { enabled: false } })
  try {
    // When creating, then the pending sandbox is still returned.
    await expect(client.v2.create({ waitSeconds: options.waitSeconds })).resolves.toMatchObject({ id: 'sbx', state: 'queued' })
    expect(api.requests).toHaveLength(1)
  } finally {
    await client.close()
    await api.close()
  }
})

it.each(['start', 'wait'] as const)('includes sandboxId on %s terminal errors', async (operation) => {
  // Given a handle whose lifecycle wait observes failure.
  const api = await startFakeApi([
    { status: 200, body: { ...detail, status: 'stopped' } },
    ...(operation === 'start' ? [{ status: 202, body: {} }] : []),
    { status: 200, body: { ...detail, status: 'lost', error: 'host lost' } },
  ])
  const client = clientAt(api.url, { events: { enabled: false } })
  try {
    const sandbox = await client.v2.get('sbx')
    // When starting or explicitly waiting, then the same recovery id is public.
    await expect(sandbox[operation]({ timeoutSeconds: 5 })).rejects.toMatchObject({
      sandboxId: 'sbx', operation, state: 'error', rawState: 'lost', reason: 'host lost',
    })
  } finally {
    await client.close()
    await api.close()
  }
})
