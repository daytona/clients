/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { BadRequestError } from '../src/v2/index'
import { createHttpClient } from '../src/v2/http'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { sentRequest, startFakeApi } from './networkPolicyTestServer'
import type { Daytona } from '../src/Daytona'

// One rule for `null` on every create and fork option: it behaves exactly as
// Python's `None` does for that parameter — omitted, refused, or (the network
// policy) an explicit null. Python's twin table is tests/test_null_options.py.
type Route = 'create' | 'createFromSnapshot' | 'createMacos'
const OMITTED: Readonly<Record<Route, readonly string[]>> = {
  create: ['name', 'labels', 'ports', 'lifecyclePolicy', 'region', 'createTimeoutSeconds', 'idempotencyKey', 'volumes', 'env', 'resources', 'secrets', 'spot', 'user', 'cpuArch', 'cpuType', 'persistent'],
  createFromSnapshot: ['name', 'labels', 'ports', 'lifecyclePolicy', 'region', 'createTimeoutSeconds', 'idempotencyKey'],
  createMacos: ['name', 'labels', 'ports', 'lifecyclePolicy', 'region', 'createTimeoutSeconds', 'idempotencyKey', 'volumes', 'env', 'secrets', 'resources', 'desktop', 'persistent', 'reservation', 'autoRenew', 'model', 'caCertificates'],
}

function call(client: Daytona, route: Route, options: Record<string, unknown>): Promise<unknown> {
  const all = { waitSeconds: 0, ...options }
  return route === 'create' ? client.v2.create('img_1', all)
    : route === 'createFromSnapshot' ? client.v2.createFromSnapshot('snap_1', all)
      : client.v2.createMacos('sonoma', all)
}

async function body(route: Route, options: Record<string, unknown>): Promise<Record<string, unknown>> {
  const api = await startFakeApi([{ status: 200, body: { id: 'sbx', status: 'running' } }])
  const client = clientAt(api.url)
  try {
    await call(client, route, options)
    const sent = JSON.parse(sentRequest(api, 1).body) as Record<string, unknown>
    // A random idempotency key differs per call; the rest must match.
    delete sent.idempotency_key
    return sent
  } finally {
    await client.close()
    await api.close()
  }
}

describe.each(Object.keys(OMITTED) as Route[])('%s', (route) => {
  it.each(OMITTED[route])('reads %s: null as omitted, as Python reads None', async (key) => {
    expect(await body(route, { [key]: null })).toEqual(await body(route, {}))
  })

  it('refuses waitSeconds: null, as Python refuses None', async () => {
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    try {
      await expect(call(client, route, { waitSeconds: null })).rejects.toBeInstanceOf(BadRequestError)
      expect(api.requests).toEqual([])
    } finally {
      await client.close()
      await api.close()
    }
  })
})

it.each(['create', 'createMacos'] as const)('%s sends networkPolicy: null as an explicit null policy, as Python sends None', async (route) => {
  expect(await body(route, { networkPolicy: null })).toMatchObject({ network_policy: null })
})

it('reads fork name and memory: null as omitted and refuses waitSeconds: null', async () => {
  const fork = { id: 'f', status: 'pending', forked_from: 'src', toolbox_proxy_url: 'https://proxy.example/sandboxes' }
  const api = await startFakeApi([{ status: 200, body: fork }])
  try {
    const source = createSandbox({ id: 'src', class: 'linux', status: 'stopped' }, createHttpClient(api.url, 'key'))
    await source.fork({ name: null as never, memory: null as never, waitSeconds: 0 })
    expect(JSON.parse(sentRequest(api, 1).body)).toEqual({})
    await expect(source.fork({ waitSeconds: null as never })).rejects.toMatchObject({ name: 'BadRequestError', message: 'waitSeconds must be a non-negative finite number of seconds' })
    await expect(source.fork({ name: null as never, memory: null as never, waitSeconds: null as never })).rejects.toMatchObject({ name: 'BadRequestError', message: 'waitSeconds must be a non-negative finite number of seconds' })
    expect(api.requests).toHaveLength(1)
  } finally {
    await api.close()
  }
})

// The fields of nested option objects follow their Python dataclass fields.
describe('nested option fields', () => {
  it.each([
    ['create', 'resources.cpu', { resources: { cpu: 2, cpuMax: null } }, { resources: { cpu: 2 } }],
    ['create', 'resources.memory', { resources: { memory: null, diskMib: 10240 } }, { resources: { diskMib: 10240 } }],
    ['create', 'resources (all null)', { resources: { cpu: null, cpuMax: null, memory: null, memoryMax: null, disk: null, diskMax: null, memoryMib: null, memoryMaxMib: null, diskMib: null, diskMaxMib: null } }, {}],
    ['create', 'resources.memoryMib', { resources: { memoryMib: null, diskMib: 10240 } }, { resources: { diskMib: 10240 } }],
    ['create', 'resources.memoryMaxMib', { resources: { memoryMaxMib: null, memoryMib: 1024 } }, { resources: { memoryMib: 1024 } }],
    ['create', 'resources.diskMib', { resources: { diskMib: null, memoryMib: 1024 } }, { resources: { memoryMib: 1024 } }],
    ['create', 'resources.diskMaxMib', { resources: { diskMaxMib: null, diskMib: 1024 } }, { resources: { diskMib: 1024 } }],
    ['createMacos', 'resources.memoryMib', { resources: { memoryMib: null, diskMib: 81920 } }, { resources: { diskMib: 81920 } }],
    ['createMacos', 'resources.diskMib', { resources: { diskMib: null, memoryMib: 4096 } }, { resources: { memoryMib: 4096 } }],
    ['create', 'volumes[].subpath and readOnly', { volumes: [{ volumeId: 'v', mountPath: '/m', subpath: null, readOnly: null }] }, { volumes: [{ volumeId: 'v', mountPath: '/m' }] }],
    ['createMacos', 'resources.cpu', { resources: { cpu: null, memoryMib: 8192 } }, { resources: { memoryMib: 8192 } }],
    ['create', 'lifecyclePolicy.timeoutSeconds', { lifecyclePolicy: { timeoutSeconds: null } }, {}],
    ['create', 'networkPolicy.blockAll', { networkPolicy: { blockAll: null, allowDomains: ['a.example'] } }, { networkPolicy: { allowDomains: ['a.example'] } }],
  ] as const)('%s reads %s: null as omitted, as Python reads None', async (route, _field, withNull, without) => {
    expect(await body(route, withNull)).toEqual(await body(route, without))
  })

  it.each([
    ['ports[].port', { ports: [{ port: null }] }],
    ['ports[].proto', { ports: [{ port: 3000, proto: null }] }],
    ['volumes[].volumeId', { volumes: [{ volumeId: null, mountPath: '/m' }] }],
    ['networkPolicy.allowCidrs', { networkPolicy: { allowCidrs: null } }],
  ] as const)('refuses %s: null, as Python refuses None', async (_field, options) => {
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    try {
      await expect(call(client, 'create', options)).rejects.toBeInstanceOf(BadRequestError)
      expect(api.requests).toEqual([])
    } finally {
      await client.close()
      await api.close()
    }
  })
})

// Options given as a class instance: its accessors live on the prototype and
// are not enumerable, so a copy built from the enumerable keys loses them.
describe('class-instance options', () => {
  let linuxReads = 0
  class LinuxOptions {
    public readonly name = null
    public readonly waitSeconds = 0
    get persistent(): boolean { linuxReads++; return true }
    get user(): string { return 'dev' }
    get labels(): Record<string, string> { return { team: 'sdk' } }
    get resources(): Resources { return new Resources() }
  }
  class Resources {
    public readonly memory = null
    get cpu(): number { return 2 }
  }
  class MacosOptions {
    public readonly name = null
    public readonly waitSeconds = 0
    get persistent(): boolean { return true }
    get reservation(): string { return 'new' }
    get autoRenew(): boolean { return true }
  }
  class SnapshotOptions {
    public readonly name = null
    public readonly waitSeconds = 0
    get region(): string { return 'us' }
    get labels(): Record<string, string> { return { team: 'sdk' } }
  }

  async function sent(send: (client: Daytona) => Promise<unknown>): Promise<Record<string, unknown>> {
    const api = await startFakeApi([{ status: 200, body: { id: 'sbx', status: 'running' } }])
    const client = clientAt(api.url)
    try {
      await send(client)
      const request = JSON.parse(sentRequest(api, 1).body) as Record<string, unknown>
      delete request.idempotency_key
      return request
    } finally {
      await client.close()
      await api.close()
    }
  }

  it('create reads getter options, each once, beside a null name', async () => {
    linuxReads = 0
    const request = await sent((client) => client.v2.create('img_1', new LinuxOptions() as never))
    expect(linuxReads).toBe(1)
    expect(request).toEqual(await sent((client) => client.v2.create('img_1', { waitSeconds: 0, persistent: true, user: 'dev', labels: { team: 'sdk' }, resources: { cpu: 2 } })))
    expect(request).toMatchObject({ persistent: true, user: 'dev', cpu: 2 })
  })

  it('createMacos reads getter options beside a null name', async () => {
    const request = await sent((client) => client.v2.createMacos('sonoma', new MacosOptions() as never))
    expect(request).toEqual(await sent((client) => client.v2.createMacos('sonoma', { waitSeconds: 0, persistent: true, reservation: 'new', autoRenew: true })))
    expect(request).toMatchObject({ persistent: true, reservation: 'new', auto_renew: true })
  })

  it('createFromSnapshot reads getter options beside a null name', async () => {
    const request = await sent((client) => client.v2.createFromSnapshot('snap_1', new SnapshotOptions() as never))
    expect(request).toEqual(await sent((client) => client.v2.createFromSnapshot('snap_1', { waitSeconds: 0, region: 'us', labels: { team: 'sdk' } })))
    expect(request).toMatchObject({ region_id: 'us' })
  })

  it('reads a volume mount given as a class instance beside a null subpath', async () => {
    class Mount {
      public readonly subpath = null
      get volumeId(): string { return 'vol' }
      get mountPath(): string { return '/data' }
      get readOnly(): boolean { return true }
    }
    const request = await sent((client) => client.v2.create('img_1', { waitSeconds: 0, volumes: [new Mount() as never] }))
    expect(request).toMatchObject({ volumes: [{ volume: 'vol', mount_path: '/data', read_only: true }] })
  })

  // With no null option at all: the policy is sent whether it is a getter or
  // inherited from a prototype, never dropped (it can block all egress).
  describe.each([
    ['a class getter', (): object => new (class { public readonly waitSeconds = 0; get networkPolicy(): object { return { blockAll: true } } })()],
    ['an inherited key', (): object => Object.assign(Object.create({ networkPolicy: { blockAll: true } }) as object, { waitSeconds: 0 })],
  ])('networkPolicy as %s', (_kind, options) => {
    it.each([
      ['create', (client: Daytona) => client.v2.create('img_1', options() as never)],
      ['createMacos', (client: Daytona) => client.v2.createMacos('sonoma', options() as never)],
    ] as const)('%s sends it', async (_route, send) => {
      expect(await sent(send)).toMatchObject({ network_policy: { block_all: true } })
    })
  })

  it('reads ports and a lifecycle policy given as class instances, each field once', async () => {
    let reads = 0
    class Port {
      get port(): number { reads++; return 8080 }
    }
    class Policy {
      get wakeOnRequest(): boolean { reads++; return true }
      get timeoutSeconds(): number { reads++; return 600 }
      get onTimeout(): string { reads++; return 'delete' }
    }
    const request = await sent((client) => client.v2.create('img_1', { waitSeconds: 0, persistent: true, ports: [new Port() as never], lifecyclePolicy: new Policy() as never }))
    expect(request).toMatchObject({ ports: [{ port: 8080, proto: 'tcp' }], lifecycle_policy: { wake_on_request: true, timeout_seconds: 600, on_timeout: 'delete' } })
    expect(reads).toBe(4)
  })

  it('fork reads getter options, each once, beside a null name', async () => {
    let reads = 0
    class ForkOptions {
      public readonly name = null
      get memory(): boolean { reads++; return false }
      get waitSeconds(): number { reads++; return 0 }
    }
    const fork = { id: 'f', status: 'pending', forked_from: 'src', toolbox_proxy_url: 'https://proxy.example/sandboxes' }
    const api = await startFakeApi([{ status: 200, body: fork }])
    try {
      const source = createSandbox({ id: 'src', class: 'linux', status: 'stopped' }, createHttpClient(api.url, 'key'))
      await source.fork(new ForkOptions() as never)
      expect(JSON.parse(sentRequest(api, 1).body)).toEqual({ memory: false })
      expect(reads).toBe(2)
    } finally {
      await api.close()
    }
  })
})
