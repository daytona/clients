/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Windows creation: POST /sandboxes/windows and the windows sandbox class.
// Mirrors sdk-python/tests/test_windows_create.py.

import { BadRequestError, FeatureNotEnabledError, ImageBuilder } from '../src/v2/index'
import type { CreateWindowsSandboxOptions } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { FakeApi, PlannedResponse } from './networkPolicyTestServer'

const CREATED = { id: 'sbx', status: 'running', wait_cap_seconds: 3 }

async function withApi<T>(responses: PlannedResponse[], run: (api: FakeApi, client: ReturnType<typeof clientAt>) => Promise<T>): Promise<T> {
  const api = await startFakeApi(responses)
  const client = clientAt(api.url)
  try {
    return await run(api, client)
  } finally {
    await client.close()
    await api.close()
  }
}

it('sends every option to the Windows route', async () => {
  await withApi([{ status: 202, body: CREATED }], async (api, client) => {
    const sandbox = await client.v2.createWindows('img_win', {
      name: 'desk',
      env: { MODE: 'test' },
      labels: { team: 'qa' },
      resources: { cpu: 2, cpuMax: 4, memoryMib: 8192, memoryMaxMib: 16384, diskMib: 65536, diskMaxMib: 131072 },
      ports: [{ port: 8080 }],
      secrets: ['API_TOKEN'],
      spot: true,
      persistent: true,
      lifecyclePolicy: { timeoutSeconds: 3600, onTimeout: 'pause' },
      networkPolicy: null,
      region: 'win-region',
      createTimeoutSeconds: 1800,
    })
    expect(api.requests[0].method).toBe('POST')
    expect(api.requests[0].path).toBe('/sandboxes/windows')
    expect(JSON.parse(api.requests[0].body)).toEqual({
      image: 'img_win',
      name: 'desk',
      env: { MODE: 'test' },
      labels: { team: 'qa', name: 'desk' },
      cpu: 2,
      cores_max: 4,
      memory_mib: 8192,
      memory_max_mib: 16384,
      disk_mib: 65536,
      disk_max_mib: 131072,
      ports: [{ port: 8080, proto: 'tcp' }],
      secrets: ['API_TOKEN'],
      spot: true,
      persistent: true,
      lifecycle_policy: { timeout_seconds: 3600, on_timeout: 'pause' },
      network_policy: null,
      region_id: 'win-region',
      wait_seconds: 60,
      create_timeout_seconds: 1800,
    })
    expect(api.requests[0].headers['x-daytona-region']).toBe('win-region')
    expect(api.requests[0].headers['idempotency-key']).toBe('name:desk')
    expect(sandbox.sandboxClass).toBe('windows')
    expect(sandbox.rawSandboxClass).toBe('windows')
    expect(sandbox.persistent).toBe(true)
  })
})

it('sends only what was given', async () => {
  await withApi([{ status: 202, body: CREATED }], async (api, client) => {
    await client.v2.createWindows('win2025')
    expect(JSON.parse(api.requests[0].body)).toEqual({ image: 'win2025', wait_seconds: 60 })
  })
})

it('throws FeatureNotEnabledError without Windows access', async () => {
  await withApi([{ status: 403, body: { code: 'FEATURE_NOT_ENABLED', source: 'DAYTONA_API', message: 'nope' } }], async (_api, client) => {
    await expect(client.v2.createWindows('win2025')).rejects.toThrow(FeatureNotEnabledError)
  })
})

it.each<[CreateWindowsSandboxOptions, RegExp]>([
  [{ lifecyclePolicy: { timeoutSeconds: 60, onTimeout: 'stop' } }, /onTimeout=stop/],
  [{ lifecyclePolicy: { timeoutSeconds: 60, onTimeout: 'pause' } }, /onTimeout=pause/],
  [{ persistent: true, lifecyclePolicy: { wakeOnRequest: true } }, /wakeOnRequest/],
  [{ resources: { cpuMax: 1.25 } }, /multiple of 0\.5/],
  [{ volumes: [] } as CreateWindowsSandboxOptions, /volumes/],
])('refuses %j before any request', async (options, message) => {
  await withApi([], async (api, client) => {
    const error: unknown = await client.v2.createWindows('win2025', options).catch((raised: unknown) => raised)
    expect(error).toBeInstanceOf(BadRequestError)
    expect((error as Error).message).toMatch(message)
    expect(api.requests).toHaveLength(0)
  })
})

it('does not build an image', async () => {
  await withApi([], async (_api, client) => {
    const builder = ImageBuilder.fromDockerfile('FROM scratch') as unknown as string
    await expect(client.v2.createWindows(builder)).rejects.toThrow('Windows sandboxes do not build images')
  })
})

it('filters search by the windows class', async () => {
  await withApi([{ status: 200, body: { sandboxes: [], next_cursor: null, total: 0, total_relation: 'eq' } }], async (api, client) => {
    await client.v2.search({ sandboxClass: 'windows' })
    expect(api.requests[0].path).toContain('class=windows')
  })
})
