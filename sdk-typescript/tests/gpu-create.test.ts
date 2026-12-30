/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// GPU creation: POST /sandboxes/gpu, GpuType, the gpuCount / gpuType
// options and the gpuCount / gpuType reads. Mirrors
// sdk-python/tests/test_gpu_create.py.

import { GpuType as API_GPU_TYPES } from '../src/v2/gen/api-enums'
import { BadRequestError, FeatureNotEnabledError, Sandbox, ServiceUnavailableError } from '../src/v2/index'
import type { CreateGpuSandboxOptions, GpuType } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { FakeApi, PlannedResponse } from './networkPolicyTestServer'

const CREATED = { id: 'sbx', status: 'running', wait_cap_seconds: 3 }

// A DGX Spark (GB10) sandbox as the API reports it: class linux, one GPU of type
// gb10.
const SPARK_DETAIL = {
  id: 'sbx',
  name: 'sbx',
  class: 'linux',
  status: 'running',
  region_id: 'spark-region',
  cpu: 4,
  cores_max: 8,
  memory_mib: 16384,
  disk_mib: 51200,
  port_map: [],
  gpu_count: 1,
  gpu_type: 'gb10',
  toolbox_proxy_url: 'https://proxy.invalid/sandboxes',
}

const GPU_DETAIL = {
  ...SPARK_DETAIL,
  class: 'gpu',
  region_id: 'gpu-region',
  gpu_count: 1,
  gpu_type: 'h100',
}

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

function body(api: FakeApi, index = 0): Record<string, unknown> {
  return JSON.parse(api.requests[index].body) as Record<string, unknown>
}

it('posts the GPU route with one GPU by default and leaves the class unknown', async () => {
  await withApi([{ status: 202, body: CREATED }], async (api, client) => {
    const sandbox = await client.v2.createGpu('img_abc', { region: 'gpu-region' })
    expect(api.requests[0].method).toBe('POST')
    expect(api.requests[0].path).toBe('/sandboxes/gpu')
    expect(body(api)).toEqual({ image: 'img_abc', region_id: 'gpu-region', gpu: 1, wait_seconds: 60 })
    expect(api.requests[0].headers['x-daytona-region']).toBe('gpu-region')
    // The class depends on the type the API picked: unknown until a read reports it.
    expect(sandbox.sandboxClass).toBeUndefined()
    expect(sandbox.rawSandboxClass).toBeUndefined()
    expect(sandbox.gpuCount).toBeUndefined()
    expect(sandbox.gpuType).toBeUndefined()
    // Never persistent, which the request fixes (its body has no such field).
    expect(sandbox.persistent).toBe(false)
  })
})

it.each<[CreateGpuSandboxOptions['gpuType'], string | string[]]>([
  ['gb10', 'gb10'],
  // Open: a type this SDK does not list is sent unchanged.
  ['future-gpu', 'future-gpu'],
  [['gb10', 'h100'], ['gb10', 'h100']],
  [['h100', 'gb10'], ['h100', 'gb10']],
])('sends gpuCount and gpuType %j', async (gpuType, wire) => {
  await withApi([{ status: 202, body: CREATED }], async (api, client) => {
    await client.v2.createGpu('img_abc', { gpuType, gpuCount: 2 })
    expect(body(api).gpu).toBe(2)
    expect(body(api).gpu_type).toEqual(wire)
  })
})

it('omits gpuType when it is null, as Python omits None', async () => {
  await withApi([{ status: 202, body: CREATED }], async (api, client) => {
    await client.v2.createGpu('img_abc', { gpuType: null as unknown as undefined })
    expect(body(api)).not.toHaveProperty('gpu_type')
  })
})

it.each<[CreateGpuSandboxOptions]>([[{ gpuCount: 0 }], [{ gpuCount: 9 }], [{ gpuType: [] }], [{ gpuType: '' }]])(
  'leaves counts and types to the API: %j',
  async (options) => {
    // No client-side GPU rules: the API owns them and its 400 explains them.
    await withApi([{ status: 400, body: { code: 'BAD_REQUEST', message: 'unknown gpu_type; valid types: gb10' } }], async (api, client) => {
      await expect(client.v2.createGpu('img_abc', options)).rejects.toThrow(BadRequestError)
      expect(api.requests).toHaveLength(1)
    })
  },
)

it('surfaces the API 400 message unchanged', async () => {
  await withApi([{ status: 400, body: { code: 'BAD_REQUEST', message: 'unknown gpu_type; valid types: gb10' } }], async (_api, client) => {
    await expect(client.v2.createGpu('img_abc', { gpuType: 'nope' })).rejects.toThrow(/valid types: gb10/)
  })
})

it.each([
  [403, 'FEATURE_NOT_ENABLED', FeatureNotEnabledError],
  [503, 'SERVICE_UNAVAILABLE', ServiceUnavailableError],
] as const)('throws the typed API error for %d %s', async (status, code, errorClass) => {
  await withApi([{ status, body: { code, source: 'DAYTONA_API', message: 'nope' } }], async (_api, client) => {
    await expect(client.v2.createGpu('img_abc', { gpuType: 'gb10', waitSeconds: 0 })).rejects.toBeInstanceOf(errorClass)
  })
})

it('types GpuType as the offered slugs', () => {
  const offered: GpuType[] = ['gb10', 'h100', 'rtx-pro-6000', 't4']
  expect(offered).toEqual(['gb10', 'h100', 'rtx-pro-6000', 't4'])
  // @ts-expect-error GpuType names only the offered slugs
  const unlisted: GpuType = 'future-gpu'
  void unlisted
})

it('lists the contract GpuType values, no more, no fewer', () => {
  const offered: Record<GpuType, true> = { gb10: true, h100: true, 'rtx-pro-6000': true, t4: true }
  expect(Object.keys(offered).sort()).toEqual([...API_GPU_TYPES].sort())
})

it('sends Linux sizing and never Linux-only fields', async () => {
  await withApi([{ status: 202, body: CREATED }], async (api, client) => {
    await client.v2.createGpu('img_abc', {
      resources: { cpu: 4, cpuMax: 8, memoryMib: 16384, diskMib: 51200 },
      user: 'root',
      networkPolicy: { blockAll: true },
    })
    const sent = body(api)
    expect([sent.cpu, sent.cores_max, sent.memory_mib, sent.disk_mib]).toEqual([4, 8, 16384, 51200])
    expect(sent.user).toBe('root')
    expect(sent.network_policy).toEqual({ block_all: true })
    // CreateGpuSandboxRequest is closed (additionalProperties: false).
    for (const key of ['persistent', 'spot', 'cpu_arch', 'cpu_type', 'desktop']) expect(sent).not.toHaveProperty(key)
  })
})

it.each<[Record<string, unknown>, string | RegExp]>([
  [{ gpuCount: true }, 'gpuCount must be an integer'],
  [{ gpuCount: 1.5 }, 'gpuCount must be an integer'],
  [{ gpuCount: null }, 'gpuCount must be an integer'],
  [{ gpuType: 10 }, 'gpuType must be a string or a list of strings'],
  [{ gpuType: ['gb10', 10] }, 'gpuType must be a string or a list of strings'],
  [{ gpuType: 'gb\ud80010' }, 'gpuType entries must not contain a lone surrogate'],
  [{ gpuType: ['gb10', 'h\udc00100'] }, 'gpuType entries must not contain a lone surrogate'],
  [{ lifecyclePolicy: { onTimeout: 'stop' } }, 'lifecyclePolicy.onTimeout=stop'],
  [{ lifecyclePolicy: { onTimeout: 'pause' } }, 'lifecyclePolicy.onTimeout=pause'],
  [{ persistent: true }, /persistent/],
  [{ spot: true }, /spot/],
])('refuses %j before any request', async (options, message) => {
  await withApi([], async (api, client) => {
    await expect(client.v2.createGpu('img_abc', options as CreateGpuSandboxOptions)).rejects.toMatchObject({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringMatching(message),
    })
    expect(api.requests).toHaveLength(0)
  })
})

it('reads the class and gpuCount of a GPU sandbox', async () => {
  await withApi([{ status: 200, body: { ...SPARK_DETAIL, class: 'gpu', gpu_count: 1 } }], async (_api, client) => {
    const sandbox = await client.v2.get('sbx')
    expect(sandbox.sandboxClass).toBe('gpu')
    expect(sandbox.gpuCount).toBe(1)
  })
})

it.each([false, true])('a GB10 create takes its class from the first read (refresh first: %s)', async (refreshFirst) => {
  // No class is assumed at create: fork() reads the source first, so it
  // behaves the same before and after refreshData().
  const fork = { id: 'sbx-fork', status: 'running', forked_from: 'sbx', toolbox_proxy_url: 'https://proxy.invalid/sandboxes' }
  const responses: PlannedResponse[] = [
    { status: 202, body: CREATED },
    ...(refreshFirst ? [{ status: 200, body: SPARK_DETAIL }] : []),
    // A waiting fork reads its source, then reads the fork's detail.
    { status: 200, body: SPARK_DETAIL },
    { status: 202, body: fork },
    { status: 200, body: { ...SPARK_DETAIL, id: 'sbx-fork', forked_from: 'sbx' } },
  ]
  await withApi(responses, async (api, client) => {
    const sandbox = await client.v2.createGpu('img_abc', { gpuType: 'gb10', waitSeconds: 0 })
    expect(sandbox.sandboxClass).toBeUndefined()
    if (refreshFirst) {
      await sandbox.refreshData()
      expect([sandbox.sandboxClass, sandbox.gpuCount, sandbox.gpuType]).toEqual(['linux', 1, 'gb10'])
    }
    const forked = await sandbox.fork({ waitSeconds: 5 })
    expect(forked.id).toBe('sbx-fork')
    expect(api.requests.filter((request) => request.method === 'POST' && request.path === '/sandboxes/sbx/fork')).toHaveLength(1)
    expect([sandbox.sandboxClass, sandbox.gpuCount, sandbox.gpuType]).toEqual(['linux', 1, 'gb10'])
  })
})

it.each<[Record<string, unknown>, string | undefined]>([
  [{ gpu_type: 'h100' }, 'h100'],
  [{ gpu_type: 'gb10' }, 'gb10'],
  // Open: a type this SDK does not list is kept as reported.
  [{ gpu_type: 'future-gpu' }, 'future-gpu'],
  // Absent: no GPUs, or a GPU sandbox not placed on a machine yet.
  [{}, undefined],
  [{ gpu_type: null }, undefined],
  // An empty type names no type.
  [{ gpu_type: '' }, undefined],
])('reads the gpuType of %j', async (fields, expected) => {
  const { gpu_type: _omitted, ...rest } = GPU_DETAIL
  await withApi([{ status: 200, body: { ...rest, ...fields } }], async (_api, client) => {
    const sandbox = await client.v2.get('sbx')
    expect(sandbox.gpuType).toBe(expected)
    expect(sandbox.toJSON().gpuType).toBe(expected)
    expect('gpuType' in sandbox.toJSON()).toBe(expected !== undefined)
  })
})

it('compares the gpuType with GpuType values', async () => {
  await withApi([{ status: 200, body: SPARK_DETAIL }], async (_api, client) => {
    const sandbox = await client.v2.get('sbx')
    const spark: GpuType = 'gb10'
    expect(sandbox.gpuType === spark).toBe(true)
  })
})

it.each([10, true, ['h100'], { type: 'h100' }])('refuses a gpu_type of %j as a malformed response', async (value) => {
  await withApi([{ status: 200, body: { ...GPU_DETAIL, gpu_type: value } }], async (_api, client) => {
    await expect(client.v2.get('sbx')).rejects.toMatchObject({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringMatching(/gpu_type/),
    })
  })
})

it.each<[string, Record<string, unknown>, string | undefined]>([
  ['carried', { gpu_type: 'gb10' }, 'gb10'],
  // Omitted or null: batch-wait items leave it out; the handle keeps its own.
  ['omitted', {}, 'h100'],
  ['null', { gpu_type: null }, 'h100'],
  // Carried empty: no type, which clears the handle's, as in Python and Go.
  ['empty', { gpu_type: '' }, undefined],
])('a batched wait read takes the gpuType it carries (%s)', async (_name, carried, expected) => {
  const { gpu_type: _type, toolbox_proxy_url: _url, ...rest } = GPU_DETAIL
  const item = { ...rest, ...carried }
  await withApi([
    { status: 200, body: { ...GPU_DETAIL, status: 'starting' } },
    { status: 200, body: { sandboxes: [item] } },
  ], async (api, client) => {
    const sandbox = await client.v2.get('sbx')
    expect(sandbox.gpuType).toBe('h100')
    await sandbox.wait({ timeoutSeconds: 5 })
    expect(api.requests[1].path).toMatch(/^\/sandboxes\/batch-wait\?/)
    expect(sandbox.state).toBe('started')
    expect(sandbox.gpuType).toBe(expected)
  })
})

it('reads the gpuType of list and search items', async () => {
  const { gpu_type: _type, gpu_count: _count, ...cpu } = GPU_DETAIL
  const items = [{ ...GPU_DETAIL, id: 'sbx-h100' }, { ...SPARK_DETAIL, id: 'sbx-spark' }, { ...cpu, class: 'linux', id: 'sbx-cpu' }]
  const page = { sandboxes: items, next_cursor: null, total: 3, total_relation: 'eq' }
  // list() reads the search route too.
  await withApi([{ status: 200, body: page }, { status: 200, body: page }], async (_api, client) => {
    const listed = await client.v2.list()
    const found = await client.v2.search({ sandboxClass: 'gpu' })
    for (const result of [listed, found]) {
      expect(result.items.map((item) => [item.id, item.gpuType])).toEqual([
        ['sbx-h100', 'h100'],
        ['sbx-spark', 'gb10'],
        ['sbx-cpu', undefined],
      ])
    }
  })
})

it.each([2 ** 31, -(2 ** 31) - 1, 2 ** 32 + 1])('refuses a gpu_count outside int32 (%d) as a malformed response', async (count) => {
  await withApi([{ status: 200, body: { ...SPARK_DETAIL, gpu_count: count } }], async (_api, client) => {
    await expect(client.v2.get('sbx')).rejects.toMatchObject({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringMatching(/gpu_count/),
    })
  })
})

it.each([2 ** 31 - 1, -(2 ** 31)])('accepts a gpu_count at the int32 bound (%d)', async (count) => {
  await withApi([{ status: 200, body: { ...SPARK_DETAIL, gpu_count: count } }], async (_api, client) => {
    const sandbox = await client.v2.get('sbx')
    expect(sandbox.gpuCount).toBe(count)
  })
})

it('learns the endpoint a GPU create answers from for the created id', async () => {
  // Never for the route's last segment.
  const learned: [string, string | undefined][] = []
  const spy = jest.spyOn(Sandbox.prototype, 'learnEventDestination').mockImplementation(function (this: Sandbox, destination: string | undefined) {
    learned.push([this.id, destination])
  })
  try {
    await withApi([{ status: 202, body: CREATED, headers: { 'x-daytona-cell': 'endpoint-b' } }], async (_api, client) => {
      await client.v2.createGpu('img_abc', { waitSeconds: 0 })
    })
  } finally {
    spy.mockRestore()
  }
  expect(learned).toEqual([['sbx', 'endpoint-b']])
})
