/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { BadRequestError, DaytonaError, InternalServerError } from '../src/v2/index'
import { pageRetryTimer } from '../src/v2/pages'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { PlannedResponse } from './networkPolicyTestServer'
import type { SandboxHandleJSON, SearchSandboxesOptions } from '../src/v2/types'

// Sandbox listing and handle metadata: the search iterator, findByName's page
// retry, and the created / updated / started / stopped timestamps on the handle
// and its JSON. Python's twin is tests/test_listing_handles.py.

const TIMESTAMPS = {
  created_at: '2026-01-02T03:04:05.123456789Z',
  updated_at: '2026-01-02T04:00:00+01:00',
  started_at: '2026-01-02T03:05:00Z',
  stopped_at: '2026-01-01T23:59:59.5Z',
}

const sandboxItem = (id: string, status = 'running', extra: Record<string, unknown> = {}) => ({
  id, class: 'linux', name: id, status, toolbox_proxy_url: 'https://proxy.example/sandbox-api',
  cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: 'r1', port_map: [], ...extra,
})
const page = (items: readonly Record<string, unknown>[], nextCursor: string | null = null): PlannedResponse => ({
  status: 200,
  body: { sandboxes: items.map((item) => ({ ...item, cursor: `c-${String(item.id)}` })), next_cursor: nextCursor, total: 9, total_relation: 'eq' },
})
const gateway = (status = 502): PlannedResponse => ({ status, body: '<html>bad gateway</html>', headers: { 'content-type': 'text/html' } })
const query = (path: string) => new URL(path, 'http://x').searchParams

let sleeps: number[]
beforeEach(() => {
  sleeps = []
  jest.spyOn(pageRetryTimer, 'sleep').mockImplementation(async (ms) => {
    sleeps.push(ms)
  })
})
afterEach(() => jest.restoreAllMocks())

async function withApi(responses: PlannedResponse[], run: (client: ReturnType<typeof clientAt>, api: Awaited<ReturnType<typeof startFakeApi>>) => Promise<void>): Promise<void> {
  const api = await startFakeApi(responses)
  const client = clientAt(api.url)
  try {
    await run(client, api)
  } finally {
    await client.close()
    await api.close()
  }
}

async function failure(run: () => Promise<unknown>): Promise<unknown> {
  return run().then(() => undefined, (caught: unknown) => caught)
}

describe('searchIter', () => {
  it('walks every page with one request per page and the same filters', async () => {
    await withApi([page([sandboxItem('a'), sandboxItem('b')], 'p2'), page([sandboxItem('c')], 'p3'), page([sandboxItem('d')])], async (client, api) => {
      const labels: Record<string, string> = { team: 'sdk' }
      const ids: string[] = []
      for await (const sandbox of client.v2.searchIter({ labels, states: 'started', sort: 'name', order: 'asc', limit: 2 })) {
        ids.push(sandbox.id)
        // Changing the caller's object mid-walk does not change the filter.
        labels.team = 'other'
      }
      expect(ids).toEqual(['a', 'b', 'c', 'd'])
      expect(api.requests).toHaveLength(3)
      expect(api.requests.map((request) => query(request.path).get('cursor'))).toEqual([null, 'p2', 'p3'])
      for (const request of api.requests) {
        const params = query(request.path)
        expect(JSON.parse(params.get('labels') ?? '')).toEqual({ team: 'sdk' })
        expect([params.get('sort'), params.get('order'), params.get('limit')]).toEqual(['name', 'asc', '2'])
      }
      expect(sleeps).toEqual([])
    })
  })

  it('reads only the pages the caller iterates', async () => {
    await withApi([page([sandboxItem('a')], 'p2'), page([sandboxItem('b')])], async (client, api) => {
      for await (const sandbox of client.v2.searchIter({ q: 'a' })) {
        expect(sandbox.id).toBe('a')
        break
      }
      expect(api.requests).toHaveLength(1)
    })
  })

  it('retries a transient page failure and resumes from pageCursor', async () => {
    await withApi([
      page([sandboxItem('a')], 'p2'), gateway(503), page([sandboxItem('b')], 'p3'),
      gateway(), gateway(), gateway(), page([sandboxItem('c')]),
    ], async (client, api) => {
      const seen: string[] = []
      const options: SearchSandboxesOptions = { q: 'x' }
      const error = await failure(async () => {
        for await (const sandbox of client.v2.searchIter(options)) seen.push(sandbox.id)
      })
      expect(error).toBeInstanceOf(InternalServerError)
      const pageCursor = (error as DaytonaError).pageCursor
      expect(pageCursor).toBe('p3')
      for await (const sandbox of client.v2.searchIter({ ...options, cursor: pageCursor })) seen.push(sandbox.id)
      expect(seen).toEqual(['a', 'b', 'c'])
      expect(api.requests.map((request) => query(request.path).get('cursor'))).toEqual([null, 'p2', 'p2', 'p3', 'p3', 'p3', 'p3'])
      expect(api.requests.every((request) => query(request.path).get('q') === 'x')).toBe(true)
      expect(sleeps).toHaveLength(3)
    })
  })

  it('ends on a repeated cursor', async () => {
    await withApi([page([sandboxItem('a')], 'p2'), page([sandboxItem('b')], 'p2')], async (client, api) => {
      const ids: string[] = []
      for await (const sandbox of client.v2.searchIter()) ids.push(sandbox.id)
      expect(ids).toEqual(['a', 'b'])
      expect(api.requests).toHaveLength(2)
    })
  })

  it('refuses invalid options before any request', async () => {
    await withApi([], async (client, api) => {
      const drain = async (options: unknown) => {
        // SAFETY: deliberately invalid options, checked at run time.
        for await (const _ of client.v2.searchIter(options as SearchSandboxesOptions)) { /* nothing */ }
      }
      for (const [options, message] of [
        [{ limit: 0 }, 'limit'], [{ sort: 'nope' }, 'sort'], [{ cursor: 5 }, 'cursor'], [{ nope: true }, 'nope'],
      ] as const) {
        const error = await failure(() => drain(options))
        expect(error).toBeInstanceOf(BadRequestError)
        expect((error as Error).message).toContain(message)
      }
      expect(api.requests).toHaveLength(0)
    })
  })
})

describe('findByName page retry', () => {
  it('retries a transient page failure', async () => {
    await withApi([page([sandboxItem('a'), sandboxItem('gone', 'deleted')], 'p2'), gateway(502), page([sandboxItem('b')])], async (client, api) => {
      const found = await client.v2.findByName('dup')
      expect(found.map((sandbox) => sandbox.id)).toEqual(['a', 'b'])
      expect(Object.isFrozen(found)).toBe(true)
      expect(api.requests.map((request) => query(request.path).get('cursor'))).toEqual([null, 'p2', 'p2'])
      expect(api.requests.every((request) => JSON.parse(query(request.path).get('labels') ?? '').name === 'dup')).toBe(true)
      expect(sleeps).toHaveLength(1)
    })
  })

  it('makes one request per page on success', async () => {
    await withApi([page([sandboxItem('a')], 'p2'), page([sandboxItem('b')])], async (client, api) => {
      expect((await client.v2.findByName('dup')).map((sandbox) => sandbox.id)).toEqual(['a', 'b'])
      expect(api.requests).toHaveLength(2)
      expect(sleeps).toEqual([])
    })
  })

  it('raises the last failure after three reads', async () => {
    await withApi([gateway(504), gateway(504), gateway(504)], async (client, api) => {
      const error = await failure(() => client.v2.findByName('dup'))
      expect(error).toBeInstanceOf(DaytonaError)
      expect(error).toMatchObject({ statusCode: 504, pageCursor: undefined })
      expect(api.requests).toHaveLength(3)
      expect(sleeps).toHaveLength(2)
    })
  })
})

describe('handle timestamps', () => {
  const expectedJson = {
    createdAt: TIMESTAMPS.created_at, updatedAt: TIMESTAMPS.updated_at, startedAt: TIMESTAMPS.started_at, stoppedAt: TIMESTAMPS.stopped_at,
  }
  const pick = (json: SandboxHandleJSON) => Object.fromEntries(Object.entries(json).filter(([key]) => key in expectedJson))

  it('a read handle exposes its timestamps verbatim, with no further request', async () => {
    await withApi([{ status: 200, body: sandboxItem('sbx', 'running', TIMESTAMPS) }], async (client, api) => {
      const sandbox = await client.v2.get('sbx')
      expect([sandbox.createdAt, sandbox.updatedAt, sandbox.startedAt, sandbox.stoppedAt]).toEqual([
        TIMESTAMPS.created_at, TIMESTAMPS.updated_at, TIMESTAMPS.started_at, TIMESTAMPS.stopped_at,
      ])
      expect(pick(sandbox.toJSON())).toEqual(expectedJson)
      expect(api.requests).toHaveLength(1)
    })
  })

  it('leaves absent or null timestamps undefined and out of the JSON', async () => {
    await withApi([{ status: 200, body: sandboxItem('sbx', 'running', { created_at: '2026-01-02T03:04:05Z', stopped_at: null }) }], async (client) => {
      const sandbox = await client.v2.get('sbx')
      expect([sandbox.updatedAt, sandbox.startedAt, sandbox.stoppedAt]).toEqual([undefined, undefined, undefined])
      expect(pick(sandbox.toJSON())).toEqual({ createdAt: '2026-01-02T03:04:05Z' })
    })
  })

  it('refuses a malformed timestamp as a contract break', async () => {
    await withApi([{ status: 200, body: sandboxItem('sbx', 'running', { started_at: 'yesterday' }) }], async (client) => {
      await expect(client.v2.get('sbx')).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    })
  })

  it('a create handle has none until a read', async () => {
    await withApi([
      { status: 200, body: { id: 'sbx', status: 'pending', name: 'n', toolbox_proxy_url: 'https://proxy.example/sandbox-api' } },
      { status: 200, body: sandboxItem('sbx', 'running', TIMESTAMPS) },
    ], async (client) => {
      const sandbox = await client.v2.create('img_1', { waitSeconds: 0 })
      expect(sandbox.createdAt).toBeUndefined()
      expect('createdAt' in sandbox.toJSON()).toBe(false)
      await sandbox.refreshData()
      expect(sandbox.toJSON().createdAt).toBe(TIMESTAMPS.created_at)
    })
  })

  it('list and search pages carry them', async () => {
    await withApi([page([sandboxItem('a', 'running', TIMESTAMPS)]), page([sandboxItem('b', 'running', TIMESTAMPS)])], async (client) => {
      const listed = (await client.v2.list()).items[0]
      const found = (await client.v2.search({ q: 'b' })).items[0]
      for (const sandbox of [listed, found]) {
        expect(sandbox?.startedAt).toBe(TIMESTAMPS.started_at)
        expect(sandbox?.toJSON().updatedAt).toBe(TIMESTAMPS.updated_at)
      }
    })
  })

  it('a refresh replaces them', async () => {
    await withApi([
      { status: 200, body: sandboxItem('sbx', 'stopped', TIMESTAMPS) },
      { status: 200, body: sandboxItem('sbx', 'running', { ...TIMESTAMPS, started_at: '2026-02-01T00:00:00Z', stopped_at: null }) },
    ], async (client) => {
      const sandbox = await client.v2.get('sbx')
      await sandbox.refreshData()
      expect(sandbox.startedAt).toBe('2026-02-01T00:00:00Z')
      expect(sandbox.stoppedAt).toBeUndefined()
      expect('stoppedAt' in sandbox.toJSON()).toBe(false)
    })
  })

  it('a lifecycle echo keeps them', async () => {
    await withApi([
      { status: 200, body: sandboxItem('sbx', 'running', { ...TIMESTAMPS, lifecycle_policy: { idle_expiry_seconds: 60, last_activity_at: '2026-01-02T03:04:05Z', wake_on_request: false } }) },
      { status: 200, body: { id: 'sbx', lifecycle_policy: { idle_expiry_seconds: 60, last_activity_at: '2026-01-02T03:10:00.25Z', wake_on_request: false } } },
    ], async (client) => {
      const sandbox = await client.v2.get('sbx')
      await sandbox.resetIdleTimer()
      expect(pick(sandbox.toJSON())).toEqual(expectedJson)
      expect(sandbox.toJSON().lifecyclePolicy?.lastActivityAt).toBe('2026-01-02T03:10:00.25Z')
    })
  })
})
