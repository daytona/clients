/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { BadRequestError, DaytonaError, NotFoundError, SearchNotConfiguredError, SearchUnavailableError } from '../src/v2/index'
import { SearchProbe, searchNotServed, searchOnly, searchOrList } from '../src/v2/searchFirst'
import { createDaytonaError } from '../src/v2/errors/DaytonaError'
import { imageWire, snapshotWire } from './artifactFixtures'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { Daytona } from '../src/Daytona'
import type { PlannedResponse } from './networkPolicyTestServer'

// Lists read the search route first and the plain list route only where the
// deployment does not serve search. Python's twin is tests/test_search_first_lists.py.

const sandboxItem = { id: 'sbx', class: 'linux', name: 'sbx', status: 'running', toolbox_proxy_url: 'https://proxy.example/sandbox-api', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: 'r1', port_map: [] }
const secretItem = { name: 'TOKEN', allowed_domains: ['example.com'], description: 'service token', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-02T00:00:00Z', cursor: 'secret-cursor' }
const volumeItem = { id: 'vol_1', name: 'data', type: 'disk', status: 'ready', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-02T00:00:00Z', cursor: 'volume-cursor' }

type Case = {
  readonly name: string
  readonly searchPath: string
  readonly listPath: string
  readonly field: string
  readonly item: unknown
  readonly call: (client: Daytona) => Promise<{ readonly items: readonly { readonly id?: string; readonly name?: string }[]; readonly nextCursor?: string }>
  readonly query: string
  readonly identity: string
}

const CASES: readonly Case[] = [
  { name: 'sandboxes', searchPath: '/sandboxes/search', listPath: '/sandboxes', field: 'sandboxes', item: sandboxItem, call: (client) => client.v2.list({ limit: 5, cursor: 'c1' }), query: '?cursor=c1&limit=5', identity: 'sbx' },
  { name: 'images', searchPath: '/images/search', listPath: '/images', field: 'images', item: imageWire({ id: 'img_1' }), call: (client) => client.v2.images.list({ name: 'base', limit: 5 }), query: '?limit=5&name=base', identity: 'img_1' },
  { name: 'snapshots', searchPath: '/snapshots/search', listPath: '/snapshots', field: 'snapshots', item: snapshotWire({ id: 'snap_1' }), call: (client) => client.v2.snapshots.list({ sandboxId: 'sbx', limit: 5 }), query: '?limit=5&sandbox_id=sbx', identity: 'snap_1' },
  { name: 'secrets', searchPath: '/secrets/search', listPath: '/secrets', field: 'secrets', item: secretItem, call: (client) => client.v2.secrets.list({ limit: 5, cursor: 'c1' }), query: '?cursor=c1&limit=5', identity: 'TOKEN' },
  { name: 'volumes', searchPath: '/volumes/search', listPath: '/volumes', field: 'volumes', item: volumeItem, call: (client) => client.v2.volumes.list({ limit: 5, cursor: 'c1' }), query: '?cursor=c1&limit=5', identity: 'vol_1' },
]

const errorBody = (code: string) => ({ code, message: code.toLowerCase(), source: 'DAYTONA_API' })

async function run(responses: PlannedResponse[], call: Case['call']) {
  const api = await startFakeApi(responses)
  const client = clientAt(api.url)
  try {
    type Page = Awaited<ReturnType<Case['call']>>
    let page: Page | undefined
    let error: unknown
    try {
      page = await call(client)
    } catch (caught) {
      error = caught
    }
    return { page, error, paths: api.requests.map((request) => request.path) }
  } finally {
    await client.close()
    await api.close()
  }
}

describe.each(CASES)('$name list', ({ searchPath, listPath, field, item, call, query, identity }) => {
  const page = (cursor: string | null) => ({ [field]: [item], next_cursor: cursor })

  it('reads the search route on a deployment with search', async () => {
    const result = await run([{ status: 200, body: { ...page('n1'), total: 1, total_relation: 'eq' } }], call)
    expect(result.paths).toEqual([`${searchPath}${query}`])
    expect(result.page?.items).toHaveLength(1)
    expect(result.page?.items.map((value) => value.id ?? value.name)).toEqual([identity])
    expect(result.page?.nextCursor).toBe('n1')
  })

  it('falls back to the list route, with the same query, on 501 SEARCH_NOT_CONFIGURED', async () => {
    const result = await run([{ status: 501, body: errorBody('SEARCH_NOT_CONFIGURED') }, { status: 200, body: page(null) }], call)
    expect(result.paths).toEqual([`${searchPath}${query}`, `${listPath}${query}`])
    expect(result.page?.items).toHaveLength(1)
    expect(result.page?.nextCursor).toBeUndefined()
  })

  it('falls back to the list route on 404 from an API without the search route', async () => {
    const result = await run([{ status: 404, body: errorBody('NOT_FOUND') }, { status: 200, body: page(null) }], call)
    expect(result.paths).toEqual([`${searchPath}${query}`, `${listPath}${query}`])
    expect(result.page?.items).toHaveLength(1)
  })

  it('raises 503 SEARCH_UNAVAILABLE without falling back', async () => {
    const result = await run([{ status: 503, body: errorBody('SEARCH_UNAVAILABLE') }], call)
    expect(result.paths).toEqual([`${searchPath}${query}`])
    expect(result.error).toBeInstanceOf(SearchUnavailableError)
    expect(result.error).toMatchObject({ statusCode: 503, code: 'SEARCH_UNAVAILABLE' })
  })

  it.each([[501, 'SEARCH_NOT_CONFIGURED'], [404, 'NOT_FOUND']])('remembers a deployment without search (%i): later calls go straight to the list route', async (status, code) => {
    const result = await run(
      [{ status, body: errorBody(code) }, { status: 200, body: page(null) }, { status: 200, body: page(null) }],
      async (client) => {
        await call(client)
        return call(client)
      },
    )
    expect(result.paths).toEqual([`${searchPath}${query}`, `${listPath}${query}`, `${listPath}${query}`])
    expect(result.page?.items).toHaveLength(1)
  })

  it('does not remember a 503: the next call reads search again', async () => {
    const result = await run(
      [{ status: 503, body: errorBody('SEARCH_UNAVAILABLE') }, { status: 200, body: { ...page(null), total: 1, total_relation: 'eq' } }],
      async (client) => {
        await expect(call(client)).rejects.toBeInstanceOf(SearchUnavailableError)
        return call(client)
      },
    )
    expect(result.paths).toEqual([`${searchPath}${query}`, `${searchPath}${query}`])
    expect(result.page?.items).toHaveLength(1)
  })

  it('raises a 501 with another code without falling back', async () => {
    const result = await run([{ status: 501, body: errorBody('NOT_IMPLEMENTED') }], call)
    expect(result.paths).toEqual([`${searchPath}${query}`])
    expect(result.error).toMatchObject({ statusCode: 501, code: 'NOT_IMPLEMENTED' })
  })
})

describe('secret and volume search', () => {
  it('sends every secret filter and returns search totals', async () => {
    const result = await run([{ status: 200, body: { secrets: [secretItem], next_cursor: 'next', total: 1, total_relation: 'eq' } }], (client) => client.v2.secrets.search({
      q: 'token', name: 'TOKEN', namePrefix: 'TOK', allowedDomain: 'example.com',
      createdStartAt: new Date('2026-01-01T00:00:00Z'), createdEndAt: '2026-02-01T00:00:00Z',
      updatedStartAt: '2026-01-02T00:00:00Z', updatedEndAt: '2026-02-02T00:00:00Z',
      sort: 'updated_at', order: 'desc', cursor: 'cursor', limit: 5,
    }))
    const request = new URL(result.paths[0] ?? '', 'https://api.example')
    expect(request.pathname).toBe('/secrets/search')
    expect(Object.fromEntries(request.searchParams)).toEqual({ q: 'token', name: 'TOKEN', name_prefix: 'TOK', allowed_domain: 'example.com', created_start_at: '2026-01-01T00:00:00.000Z', created_end_at: '2026-02-01T00:00:00Z', updated_start_at: '2026-01-02T00:00:00Z', updated_end_at: '2026-02-02T00:00:00Z', sort: 'updated_at', order: 'desc', cursor: 'cursor', limit: '5' })
    expect(result.page).toMatchObject({ nextCursor: 'next', total: 1, totalRelation: 'eq' })
  })

  it('sends every volume filter and returns search totals', async () => {
    const result = await run([{ status: 200, body: { volumes: [volumeItem], next_cursor: null, total: 1, total_relation: 'gte' } }], (client) => client.v2.volumes.search({
      q: 'data', name: 'data', namePrefix: 'da', types: ['disk', 'bucket'], statuses: ['ready', 'error'], imported: false,
      createdStartAt: '2026-01-01T00:00:00Z', createdEndAt: '2026-02-01T00:00:00Z',
      updatedStartAt: '2026-01-02T00:00:00Z', updatedEndAt: '2026-02-02T00:00:00Z',
      lastUsedStartAt: '2026-01-03T00:00:00Z', lastUsedEndAt: '2026-02-03T00:00:00Z',
      sort: 'used_bytes', order: 'asc', cursor: 'cursor', limit: 5,
    }))
    const request = new URL(result.paths[0] ?? '', 'https://api.example')
    expect(request.pathname).toBe('/volumes/search')
    expect(Object.fromEntries(request.searchParams)).toEqual({ q: 'data', name: 'data', name_prefix: 'da', type: 'disk,bucket', status: 'ready,error', imported: 'false', created_start_at: '2026-01-01T00:00:00Z', created_end_at: '2026-02-01T00:00:00Z', updated_start_at: '2026-01-02T00:00:00Z', updated_end_at: '2026-02-02T00:00:00Z', last_used_start_at: '2026-01-03T00:00:00Z', last_used_end_at: '2026-02-03T00:00:00Z', sort: 'used_bytes', order: 'asc', cursor: 'cursor', limit: '5' })
    expect(result.page).toMatchObject({ total: 1, totalRelation: 'gte' })
  })

  const nullSearchOptions = [
    ['secret q', (client: Daytona) => client.v2.secrets.search({ q: null })],
    ['secret name', (client: Daytona) => client.v2.secrets.search({ name: null })],
    ['secret namePrefix', (client: Daytona) => client.v2.secrets.search({ namePrefix: null })],
    ['secret allowedDomain', (client: Daytona) => client.v2.secrets.search({ allowedDomain: null })],
    ['secret createdStartAt', (client: Daytona) => client.v2.secrets.search({ createdStartAt: null })],
    ['secret createdEndAt', (client: Daytona) => client.v2.secrets.search({ createdEndAt: null })],
    ['secret updatedStartAt', (client: Daytona) => client.v2.secrets.search({ updatedStartAt: null })],
    ['secret updatedEndAt', (client: Daytona) => client.v2.secrets.search({ updatedEndAt: null })],
    ['secret sort', (client: Daytona) => client.v2.secrets.search({ sort: null })],
    ['secret order', (client: Daytona) => client.v2.secrets.search({ order: null })],
    ['secret cursor', (client: Daytona) => client.v2.secrets.search({ cursor: null })],
    ['secret limit', (client: Daytona) => client.v2.secrets.search({ limit: null })],
    ['volume q', (client: Daytona) => client.v2.volumes.search({ q: null })],
    ['volume name', (client: Daytona) => client.v2.volumes.search({ name: null })],
    ['volume namePrefix', (client: Daytona) => client.v2.volumes.search({ namePrefix: null })],
    ['volume types', (client: Daytona) => client.v2.volumes.search({ types: null })],
    ['volume statuses', (client: Daytona) => client.v2.volumes.search({ statuses: null })],
    ['volume imported', (client: Daytona) => client.v2.volumes.search({ imported: null })],
    ['volume createdStartAt', (client: Daytona) => client.v2.volumes.search({ createdStartAt: null })],
    ['volume createdEndAt', (client: Daytona) => client.v2.volumes.search({ createdEndAt: null })],
    ['volume updatedStartAt', (client: Daytona) => client.v2.volumes.search({ updatedStartAt: null })],
    ['volume updatedEndAt', (client: Daytona) => client.v2.volumes.search({ updatedEndAt: null })],
    ['volume lastUsedStartAt', (client: Daytona) => client.v2.volumes.search({ lastUsedStartAt: null })],
    ['volume lastUsedEndAt', (client: Daytona) => client.v2.volumes.search({ lastUsedEndAt: null })],
    ['volume sort', (client: Daytona) => client.v2.volumes.search({ sort: null })],
    ['volume order', (client: Daytona) => client.v2.volumes.search({ order: null })],
    ['volume cursor', (client: Daytona) => client.v2.volumes.search({ cursor: null })],
    ['volume limit', (client: Daytona) => client.v2.volumes.search({ limit: null })],
  ] as const

  it.each(nullSearchOptions)('%s is omitted', async (_name, call) => {
    const result = await run([{ status: 200, body: { secrets: [], volumes: [], next_cursor: null, total: 0, total_relation: 'eq' } }], async (client) => {
      await call(client)
      return { items: [] }
    })
    expect(result.paths).toHaveLength(1)
    expect(new URL(result.paths[0] ?? '', 'https://api.example').search).toBe('')
  })

  it('uses the shared SDK wording for an invalid volume type', async () => {
    const result = await run([], async (client) => {
      await client.v2.volumes.search({ types: ['disk', 'other' as never] })
      return { items: [] }
    })
    expect(result.paths).toEqual([])
    expect(result.error).toBeInstanceOf(BadRequestError)
    expect(result.error).toMatchObject({ message: 'types entries must be one of disk, bucket', statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  })
})

it.each([
  { field: 'secrets', item: secretItem, call: (client: Daytona) => client.v2.secrets.list({ cursor: 'c1', limit: 5 }) },
  { field: 'volumes', item: volumeItem, call: (client: Daytona) => client.v2.volumes.list({ cursor: 'c1', limit: 5 }) },
])('falls back when an older $field item route returns 200 instead of a page', async ({ field, item, call }) => {
  const result = await run([{ status: 200, body: item }, { status: 200, body: { [field]: [item], next_cursor: null } }], call)
  expect(result.paths).toEqual([`/${field}/search?cursor=c1&limit=5`, `/${field}?cursor=c1&limit=5`])
  expect(result.page?.items).toHaveLength(1)
})

describe('an iter() walk on a deployment without search', () => {
  it('probes search once, then reads every page from the list route', async () => {
    const result = await run(
      [
        { status: 501, body: errorBody('SEARCH_NOT_CONFIGURED') },
        { status: 200, body: { images: [imageWire({ id: 'img_1' })], next_cursor: 'p2' } },
        { status: 200, body: { images: [imageWire({ id: 'img_2' })], next_cursor: null } },
      ],
      async (client) => {
        const items: { id: string }[] = []
        for await (const image of client.v2.images.iter({ limit: 1 })) items.push(image)
        return { items }
      },
    )
    expect(result.page?.items.map((item) => item.id)).toEqual(['img_1', 'img_2'])
    expect(result.paths).toEqual(['/images/search?limit=1', '/images?limit=1', '/images?cursor=p2&limit=1'])
  })
})

describe("'search' is not a name", () => {
  it.each([['images', 'image'], ['snapshots', 'snapshot']] as const)('%s.get(\'search\') throws before any request', async (service, kind) => {
    const result = await run([], async (client) => ({ items: [await client.v2[service].get('search')] }))
    expect(result.paths).toEqual([])
    expect(result.error).toBeInstanceOf(BadRequestError)
    expect(result.error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect((result.error as Error).message).toBe(`'search' cannot be looked up by name; it is reserved for the search route — use the ${kind} ID`)
  })

  it.each([
    (client: Daytona) => client.v2.secrets.get('search'),
    (client: Daytona) => client.v2.secrets.set('search', 'value', { allowedDomains: ['example.com'] }),
    (client: Daytona) => client.v2.secrets.delete('search'),
    (client: Daytona) => client.v2.volumes.get('search'),
    (client: Daytona) => client.v2.volumes.create({ name: 'search' }),
    (client: Daytona) => client.v2.volumes.delete('search'),
  ])('refuses a secret or volume named search before any request', async (call) => {
    const result = await run([], async (client) => {
      await call(client)
      return { items: [] }
    })
    expect(result.paths).toEqual([])
    expect(result.error).toBeInstanceOf(BadRequestError)
    expect(result.error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect((result.error as Error).message).toContain('reserved for the search route')
  })
})

describe('name lookups read the item route', () => {
  it('images.get(name) reads GET /images/{name}; 404 is absent', async () => {
    const found = await run([{ status: 200, body: imageWire({ id: 'img_1', name: 'base' }) }], async (client) => ({ items: [await client.v2.images.get('base')] }))
    expect(found.paths).toEqual(['/images/base'])
    expect(found.page?.items[0]?.id).toBe('img_1')
    const absent = await run([{ status: 404, body: errorBody('IMAGE_NOT_FOUND') }], async (client) => ({ items: [await client.v2.images.get('missing')] }))
    expect(absent.paths).toEqual(['/images/missing'])
    expect(absent.error).toMatchObject({ statusCode: 404 })
  })

  it('snapshots.get(name) reads GET /snapshots/{name}; 404 is absent', async () => {
    const found = await run([{ status: 200, body: snapshotWire({ id: 'snap_1', name: 'after-setup' }) }], async (client) => ({ items: [await client.v2.snapshots.get('after-setup')] }))
    expect(found.paths).toEqual(['/snapshots/after-setup'])
    expect(found.page?.items[0]?.id).toBe('snap_1')
    const absent = await run([{ status: 404, body: errorBody('SNAPSHOT_NOT_FOUND') }], async (client) => ({ items: [await client.v2.snapshots.get('missing')] }))
    expect(absent.error).toMatchObject({ statusCode: 404 })
  })
})

describe('searchNotServed', () => {
  it('is true only for 501 SEARCH_NOT_CONFIGURED and 404', () => {
    expect(searchNotServed(new DaytonaError('x', { statusCode: 501, code: 'SEARCH_NOT_CONFIGURED' }))).toBe(true)
    expect(searchNotServed(new DaytonaError('x', { statusCode: 404, code: 'NOT_FOUND' }))).toBe(true)
    expect(searchNotServed(new DaytonaError('x', { statusCode: 503, code: 'SEARCH_UNAVAILABLE' }))).toBe(false)
    expect(searchNotServed(new DaytonaError('x', { statusCode: 410, code: 'GONE' }))).toBe(false)
    expect(searchNotServed(new Error('plain'))).toBe(false)
  })
})

describe('a remembered search-off deployment that switches to search', () => {
  it('a remembered fallback answering 410 GONE forgets the probe and retries search once', async () => {
    const calls: string[] = []
    const searchAnswers: Array<() => Promise<string>> = [
      () => Promise.reject(createDaytonaError('x', 501, 'SEARCH_NOT_CONFIGURED')),
      () => Promise.resolve('s1'),
      () => Promise.resolve('s2'),
    ]
    const listAnswers: Array<() => Promise<string>> = [
      () => Promise.resolve('l1'),
      () => Promise.reject(createDaytonaError('x', 410, 'GONE')),
    ]
    const search = () => {
      calls.push('search')
      return searchAnswers.shift()!()
    }
    const list = () => {
      calls.push('list')
      return listAnswers.shift()!()
    }
    const probe = new SearchProbe()
    expect(await searchOrList(search, list, probe)).toBe('l1')
    expect(probe.notServed).toBe(true)
    expect(await searchOrList(search, list, probe)).toBe('s1')
    expect(probe.notServed).toBe(false)
    expect(await searchOrList(search, list, probe)).toBe('s2')
    expect(calls).toEqual(['search', 'list', 'list', 'search', 'search'])
  })

  it('a 410 from the list right after a search miss in the same call is thrown', async () => {
    const calls: string[] = []
    const search = () => {
      calls.push('search')
      return Promise.reject(createDaytonaError('x', 501, 'SEARCH_NOT_CONFIGURED'))
    }
    const list = () => {
      calls.push('list')
      return Promise.reject(createDaytonaError('x', 410, 'GONE'))
    }
    await expect(searchOrList(search, list, new SearchProbe())).rejects.toMatchObject({ statusCode: 410 })
    expect(calls).toEqual(['search', 'list'])
  })
})

describe('snapshots.list region filter', () => {
  const snapPage = (items: readonly unknown[], cursor: string | null = null) => ({
    snapshots: items,
    next_cursor: cursor,
    total: items.length,
    total_relation: 'eq',
  })

  it('sends region_ids for a single region on GET /snapshots/search', async () => {
    const result = await run(
      [{ status: 200, body: snapPage([snapshotWire({ id: 'snap_us' })], 'n1') }],
      (client) => client.v2.snapshots.list({ region: 'us' }),
    )
    expect(result.paths).toEqual(['/snapshots/search?region_ids=us'])
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_us'])
    expect(result.page?.nextCursor).toBe('n1')
  })

  it('sends comma-joined region_ids combined with name, sandboxId, limit, and cursor', async () => {
    const result = await run(
      [{ status: 200, body: snapPage([snapshotWire({ id: 'snap_1' })]) }],
      (client) => client.v2.snapshots.list({ region: ['us', 'eu'], name: 'saved', sandboxId: 'sbx', limit: 5, cursor: 'c1' }),
    )
    expect(result.paths).toHaveLength(1)
    const request = new URL(result.paths[0] ?? '', 'https://api.example')
    expect(request.pathname).toBe('/snapshots/search')
    expect(Object.fromEntries(request.searchParams)).toEqual({
      cursor: 'c1',
      limit: '5',
      name: 'saved',
      sandbox_id: 'sbx',
      region_ids: 'us,eu',
    })
  })

  it('sends region "local" verbatim without rewriting or stripping', async () => {
    const result = await run(
      [{ status: 200, body: snapPage([snapshotWire({ id: 'snap_local' })]) }],
      (client) => client.v2.snapshots.list({ region: 'local' }),
    )
    expect(result.paths).toEqual(['/snapshots/search?region_ids=local'])
  })

  it.each([
    ['null', { region: null as never }],
    ['undefined', { region: undefined }],
  ] as const)('omits region_ids and preserves fallback when region is %s', async (_label, options) => {
    const result = await run(
      [
        { status: 501, body: errorBody('SEARCH_NOT_CONFIGURED') },
        { status: 200, body: { snapshots: [snapshotWire({ id: 'snap_1' })], next_cursor: null } },
      ],
      (client) => client.v2.snapshots.list(options),
    )
    expect(result.paths).toEqual(['/snapshots/search', '/snapshots'])
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_1'])
  })

  it('snapshots.iter sends region_ids on every page and ignores caller array mutations after page 1', async () => {
    const regions = ['us', 'eu']
    const result = await run(
      [
        { status: 200, body: snapPage([snapshotWire({ id: 'snap_1' })], 'p2') },
        { status: 200, body: snapPage([snapshotWire({ id: 'snap_2' })], null) },
      ],
      async (client) => {
        const items: { id: string }[] = []
        for await (const snap of client.v2.snapshots.iter({ region: regions, limit: 1 })) {
          items.push(snap)
          regions.splice(0, regions.length, 'ap')
        }
        return { items }
      },
    )
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_1', 'snap_2'])
    expect(result.paths).toHaveLength(2)
    const first = new URL(result.paths[0] ?? '', 'https://api.example')
    const second = new URL(result.paths[1] ?? '', 'https://api.example')
    expect(first.pathname).toBe('/snapshots/search')
    expect(Object.fromEntries(first.searchParams)).toEqual({ limit: '1', region_ids: 'us,eu' })
    expect(second.pathname).toBe('/snapshots/search')
    expect(Object.fromEntries(second.searchParams)).toEqual({ cursor: 'p2', limit: '1', region_ids: 'us,eu' })
  })

  it('rejects 501 SEARCH_NOT_CONFIGURED with SearchNotConfiguredError, no fallback, and marks probe', async () => {
    const result = await run(
      [
        { status: 501, body: errorBody('SEARCH_NOT_CONFIGURED') },
        { status: 200, body: { snapshots: [snapshotWire({ id: 'snap_1' })], next_cursor: null } },
      ],
      async (client) => {
        await expect(client.v2.snapshots.list({ region: 'us' })).rejects.toBeInstanceOf(SearchNotConfiguredError)
        // Probe was marked notServed, so a subsequent unfiltered list goes straight to /snapshots.
        return client.v2.snapshots.list()
      },
    )
    expect(result.paths).toEqual(['/snapshots/search?region_ids=us', '/snapshots'])
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_1'])
  })

  it('rejects 404 with NotFoundError, no fallback, and marks probe', async () => {
    const result = await run(
      [
        { status: 404, body: errorBody('NOT_FOUND') },
        { status: 200, body: { snapshots: [snapshotWire({ id: 'snap_1' })], next_cursor: null } },
      ],
      async (client) => {
        await expect(client.v2.snapshots.list({ region: 'us' })).rejects.toBeInstanceOf(NotFoundError)
        return client.v2.snapshots.list()
      },
    )
    expect(result.paths).toEqual(['/snapshots/search?region_ids=us', '/snapshots'])
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_1'])
  })

  it('rejects 503 SEARCH_UNAVAILABLE with SearchUnavailableError and leaves probe unchanged', async () => {
    const result = await run(
      [
        { status: 503, body: errorBody('SEARCH_UNAVAILABLE') },
        { status: 200, body: snapPage([snapshotWire({ id: 'snap_1' })]) },
      ],
      async (client) => {
        await expect(client.v2.snapshots.list({ region: 'us' })).rejects.toBeInstanceOf(SearchUnavailableError)
        // Probe was not marked notServed, so the next unfiltered list still reads /snapshots/search.
        return client.v2.snapshots.list()
      },
    )
    expect(result.paths).toEqual(['/snapshots/search?region_ids=us', '/snapshots/search'])
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_1'])
  })

  it('bypasses remembered probe.notServed, rejects on 501, and clears probe on 200', async () => {
    const result = await run(
      [
        // 1. Unfiltered list probes search (501) -> falls back to /snapshots, sets probe.notServed = true.
        { status: 501, body: errorBody('SEARCH_NOT_CONFIGURED') },
        { status: 200, body: { snapshots: [snapshotWire({ id: 'snap_1' })], next_cursor: null } },
        // 2. Filtered list still calls /snapshots/search -> rejects on 501, no fallback.
        { status: 501, body: errorBody('SEARCH_NOT_CONFIGURED') },
        // 3. Search comes back online: filtered list calls /snapshots/search -> 200, clears probe.notServed.
        { status: 200, body: snapPage([snapshotWire({ id: 'snap_2' })]) },
        // 4. Subsequent unfiltered list now reads /snapshots/search again.
        { status: 200, body: snapPage([snapshotWire({ id: 'snap_3' })]) },
      ],
      async (client) => {
        await client.v2.snapshots.list()
        await expect(client.v2.snapshots.list({ region: 'us' })).rejects.toBeInstanceOf(SearchNotConfiguredError)
        const filtered = await client.v2.snapshots.list({ region: 'us' })
        expect(filtered.items.map((item) => item.id)).toEqual(['snap_2'])
        return client.v2.snapshots.list()
      },
    )
    expect(result.paths).toEqual([
      '/snapshots/search',
      '/snapshots',
      '/snapshots/search?region_ids=us',
      '/snapshots/search?region_ids=us',
      '/snapshots/search',
    ])
    expect(result.page?.items.map((item) => item.id)).toEqual(['snap_3'])
  })
})

describe('searchOnly', () => {
  it('clears probe on success, marks probe on searchNotServed, and preserves probe on other errors', async () => {
    const probe = new SearchProbe()
    probe.notServed = true
    expect(await searchOnly(() => Promise.resolve('ok'), probe)).toBe('ok')
    expect(probe.notServed).toBe(false)

    await expect(searchOnly(() => Promise.reject(createDaytonaError('down', 503, 'SEARCH_UNAVAILABLE')), probe)).rejects.toMatchObject({ statusCode: 503 })
    expect(probe.notServed).toBe(false)

    await expect(searchOnly(() => Promise.reject(createDaytonaError('off', 501, 'SEARCH_NOT_CONFIGURED')), probe)).rejects.toMatchObject({ statusCode: 501 })
    expect(probe.notServed).toBe(true)

    await expect(searchOnly(() => Promise.reject(createDaytonaError('bad', 400, 'BAD_REQUEST')), probe)).rejects.toMatchObject({ statusCode: 400 })
    expect(probe.notServed).toBe(true)
  })
})
