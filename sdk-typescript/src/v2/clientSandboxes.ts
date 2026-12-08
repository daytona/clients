/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { pathSegment } from './pathSegment.js'
import { pageParams, queryText } from './pageParams.js'
import { frozenPage } from './frozen.js'
import { listPage } from './listPage.js'
import { SearchProbe, searchOrList } from './searchFirst.js'
import type { AxiosInstance } from 'axios'
import type { Sandbox, SandboxConnectOptionsFromCreate } from './Sandbox.js'
import { assertToolboxOverrideUrl } from './toolboxUrl.js'
import type * as api from './gen/api-types.js'
import { SearchTotalRelation as SEARCH_TOTAL_RELATIONS } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { strictUriEncode } from './http.js'
import { assertKnownOptions, badRequest, headerText, snapshotOptions } from './options.js'
import { CONNECT_KEYS, FIND_KEYS, LIST_KEYS, SEARCH_KEYS } from './clientOptionKeys.js'
import { createRegion, hasText, rejectV0Target } from './clientCreateOptions.js'
import { labelsWithName } from './clientCreateNames.js'
import { regionFilter, SEARCH_PATH, searchPageSandboxes, searchQueryParams } from './clientSearch.js'
import type { SearchQueryParams } from './clientSearch.js'
import { iterPages } from './pages.js'
import { DaytonaError } from './errors/DaytonaError.js'
import { assertSandboxResponse } from './sandboxMetadata.js'
import type { SearchPageDto } from './clientSearch.js'
import type { FindByNameOptions, ListResult, ListSandboxesOptions, SandboxConnectOptions, SandboxDto, SandboxInfo, SearchResult, SearchSandboxesOptions } from './types.js'
import { isBlank } from './pyText.js'

/** @internal */
export interface SandboxClientContext {
  readonly api: AxiosInstance
  readonly buildSandbox: (source: SandboxDto | SandboxInfo | string, options?: SandboxConnectOptionsFromCreate) => Sandbox
  /** The client's memory of a deployment without sandbox search (list()); a fresh probe when absent. */
  readonly searchProbe?: SearchProbe
}

const DETAIL_FALLBACK_CONCURRENCY = 8

async function resolveSandboxToolboxSource<T extends SandboxDto>(context: SandboxClientContext, sandbox: T): Promise<T | api.Sandbox> {
  if (hasText(sandbox.toolbox_proxy_url) || hasText(sandbox.toolboxProxyUrl)) return sandbox
  // One unreadable item must not fail the page: the handle keeps no toolbox
  // and says so with the explicit error on first toolbox use.
  // A detail that breaks the contract is unreadable too: the list item stands, as in Python.
  return context.api.get<api.Sandbox>(`/sandboxes/${strictUriEncode(sandbox.id)}`, undefined).then((response) => {
    assertSandboxResponse(response.data)
    // A detail that omits the desktop the item reported keeps the item's.
    const omitted = response.data.desktop === undefined || response.data.desktop === null
    return omitted && sandbox.desktop !== undefined && sandbox.desktop !== null ? { ...response.data, desktop: sandbox.desktop } : response.data
  }).catch((error: unknown) => {
    if (error instanceof DaytonaError) return sandbox
    throw error
  })
}

async function sandboxFromDto(context: SandboxClientContext, sandbox: SandboxDto, options: SandboxConnectOptions = {}): Promise<Sandbox> {
  const source = await resolveSandboxToolboxSource(context, sandbox)
  return context.buildSandbox(source, options)
}

/** Items lacking a toolbox URL each need a detail read: bounded concurrency. */
async function sandboxesFromDtos(context: SandboxClientContext, items: readonly SandboxDto[]): Promise<Sandbox[]> {
  const out: Sandbox[] = new Array(items.length)
  let next = 0
  const worker = async (): Promise<void> => {
    for (let i = next++; i < items.length; i = next++) out[i] = await sandboxFromDto(context, items[i])
  }
  await Promise.all(Array.from({ length: Math.min(DETAIL_FALLBACK_CONCURRENCY, items.length) }, worker))
  return out
}

/** @internal */
export async function getSandbox(context: SandboxClientContext, id: string, options: SandboxConnectOptions): Promise<Sandbox> {
  options = snapshotOptions('SandboxConnectOptions', options, CONNECT_KEYS) ?? {}
  if (options.autoDelete !== undefined && typeof options.autoDelete !== 'boolean') throw badRequest('autoDelete must be a boolean')
  // A blank id would read the sandbox list: refused before any request, as in Python.
  const segment = pathSegment(id, 'sandboxId')
  const connect = connectOptions(options)
  const sandbox = await context.api.get<api.Sandbox>(`/sandboxes/${segment}`, undefined).then((response) => response.data)
  assertSandboxResponse(sandbox)
  return context.buildSandbox(sandbox, connect)
}

/**
 * `get()`'s connect options, checked before any request as in Python: `null`
 * is omitted; a toolbox URL is a non-blank, absolute http(s) URL with a host
 * and no query or fragment; an access token follows
 * the header rule (it is sent as a bearer credential), never stripped.
 */
function connectOptions(options: SandboxConnectOptions): SandboxConnectOptions {
  const toolboxUrl: unknown = options.toolboxUrl
  const accessToken: unknown = options.accessToken
  if (toolboxUrl != null && (typeof toolboxUrl !== 'string' || isBlank(toolboxUrl))) throw badRequest('toolboxUrl must be a non-empty string')
  if (typeof toolboxUrl === 'string') assertToolboxOverrideUrl(toolboxUrl, 'toolboxUrl')
  if (accessToken != null && typeof accessToken !== 'string') throw badRequest('accessToken must be a string')
  return {
    ...(options.autoDelete === undefined ? {} : { autoDelete: options.autoDelete }),
    ...(typeof toolboxUrl === 'string' ? { toolboxUrl } : {}),
    ...(typeof accessToken === 'string' ? { accessToken: headerText(accessToken, 'accessToken') } : {}),
  }
}

/** @internal */
export async function listSandboxes(context: SandboxClientContext, options: ListSandboxesOptions): Promise<ListResult<Sandbox>> {
  options = snapshotOptions('ListSandboxesOptions', options, LIST_KEYS) ?? {}
  // Search first, the plain list where search is not served (searchFirst.ts).
  const params = pageParams(options.cursor, options.limit)
  const listResponse = await searchOrList(
    () => context.api.get<api.ListSandboxesResponse>(SEARCH_PATH, { params }).then((response) => response.data),
    () => context.api.get<api.ListSandboxesResponse>('/sandboxes', { params }).then((response) => response.data),
    context.searchProbe ?? new SearchProbe(),
  )
  const page = listPage<api.Sandbox>(listResponse, 'sandboxes', 'sandbox list')
  // Both spellings get the same check, as in Python: a mistyped cursor would end pagination silently.
  const camel: unknown = Reflect.get(listResponse, 'nextCursor')
  if (camel !== undefined && camel !== null && typeof camel !== 'string') throw badRequest('sandbox list response has a nextCursor that is not a string')
  const nextCursor = page.nextCursor ?? (typeof camel === 'string' ? camel : undefined)
  page.items.forEach(assertSandboxResponse)
  return frozenPage({ items: await sandboxesFromDtos(context, page.items), nextCursor })
}

/** @internal */
export async function searchSandboxes(context: SandboxClientContext, options: SearchSandboxesOptions): Promise<SearchResult<Sandbox>> {
  options = snapshotOptions('SearchSandboxesOptions', options, SEARCH_KEYS) ?? {}
  return searchPage(context, searchQueryParams(options))
}

/**
 * Every sandbox a search matches, page by page through `iterPages` (retries,
 * the failed page's cursor, the cycle guard). The options are checked and
 * encoded once, before the first request.
 * @internal
 */
export async function* searchSandboxesIter(context: SandboxClientContext, options: SearchSandboxesOptions): AsyncIterable<Sandbox> {
  options = snapshotOptions('SearchSandboxesOptions', options, SEARCH_KEYS) ?? {}
  const { cursor, ...filters } = options
  const base = searchQueryParams(filters)
  pageParams(cursor, undefined)
  yield* iterPages((pageCursor) => searchPage(context, pageCursor === undefined ? base : { ...base, cursor: pageCursor }), cursor ?? undefined)
}

async function searchPage(context: SandboxClientContext, params: SearchQueryParams): Promise<SearchResult<Sandbox>> {
  const data = await context.api.get<SearchPageDto>(SEARCH_PATH, { params }).then((response) => response.data)
  // The checked page: its total, relation and cursor are read from it, never defaulted.
  const page = searchPageSandboxes(data)
  const sandboxes = await sandboxesFromDtos(context, page.sandboxes)
  return frozenPage({
    items: sandboxes,
    nextCursor: page.nextCursor,
    total: page.total,
    totalRelation: knownOrUnknown(page.totalRelation, SEARCH_TOTAL_RELATIONS),
    rawTotalRelation: page.totalRelation,
  })
}

/** @internal */
export async function findSandboxesByName(context: SandboxClientContext, name: string, options: FindByNameOptions): Promise<readonly Sandbox[]> {
  rejectV0Target(options)
  options = snapshotOptions('FindByNameOptions', options, FIND_KEYS) ?? {}
  if (typeof name !== 'string' || isBlank(name)) throw badRequest('name must be a non-blank string')
  queryText(name, 'name')
  const region = createRegion(options)
  // A named region filters the search; the default region searches every region.
  const regionIds = region === undefined ? {} : { region_ids: regionFilter(region) }
  const labels = JSON.stringify(labelsWithName(name, undefined))
  const fetchPage = async (cursor: string | undefined): Promise<ListResult<Sandbox>> => {
    const page = await context.api.get<SearchPageDto>(SEARCH_PATH, {
      params: { labels, limit: 100, ...regionIds, ...(cursor ? { cursor } : {}) },
      ...(region ? { headers: { 'x-daytona-region': region } } : {}),
    }).then((response) => response.data)
    // Every page is checked as search() checks it, total and relation included.
    const checked = searchPageSandboxes(page)
    const live = checked.sandboxes.filter((sandbox) => sandbox.status !== 'deleted' && sandbox.status !== 'deleting')
    return { items: await sandboxesFromDtos(context, live), nextCursor: checked.nextCursor }
  }
  // Each page read gets iter()'s retry of a transient failure.
  const found: Sandbox[] = []
  for await (const sandbox of iterPages(fetchPage, undefined)) found.push(sandbox)
  return Object.freeze(found)
}
