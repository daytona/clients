/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { DaytonaError, createDaytonaError } from './errors/DaytonaError.js'

/**
 * Whether an error from a search route means the deployment does not serve
 * search: 501 `SEARCH_NOT_CONFIGURED`, or 404 from an API that predates the
 * route. A 503 `SEARCH_UNAVAILABLE` (search configured but down) is not.
 * @internal
 */
export function searchNotServed(error: unknown): boolean {
  if (!(error instanceof DaytonaError)) return false
  if (error.statusCode === 404) return true
  return error.statusCode === 501 && error.code === 'SEARCH_NOT_CONFIGURED'
}

/**
 * Remembers, for one client and one kind (sandboxes, images, snapshots), that
 * the deployment does not serve search, so later pages and calls go straight
 * to the list route instead of sending a search request that fails first.
 * Same as Python's `_SearchProbe` and the CLI's `searchProbe`.
 * @internal
 */
export class SearchProbe {
  notServed = false
}

/**
 * One page from the search route (`search`), or from the list route (`list`,
 * the same query) where search is not served. A deployment with search serves
 * its lists from the search route (its list route answers 410 `GONE`); one
 * without it answers the search route with 501 `SEARCH_NOT_CONFIGURED` (an
 * older API with 404). Only those fall back, and `probe` remembers it: the
 * client's later calls for that kind skip the search request. A remembered
 * fallback that answers 410 `GONE` forgets the probe and tries search once
 * (the deployment switched to serving lists from search). Every other
 * error, a 503 `SEARCH_UNAVAILABLE` included, is thrown. Same as Python's
 * `_search_or_list`.
 * @internal
 */
export async function searchOrList<T>(search: () => Promise<T>, list: () => Promise<T>, probe: SearchProbe, pageField?: string): Promise<T> {
  const remembered = probe.notServed
  if (!remembered) {
    try {
      const result = await search()
      if (pageField === undefined || isPage(result, pageField)) return result
      probe.notServed = true
    } catch (error) {
      if (!searchNotServed(error)) throw error
      probe.notServed = true
    }
  }
  try {
    return await list()
  } catch (error) {
    // A remembered fallback answering 410 `GONE`: the deployment serves this
    // list from search now. Forget the probe and try search once, so a
    // long-lived client recovers on its first call after the switch.
    if (!(remembered && listRetired(error))) throw error
  }
  probe.notServed = false
  return search()
}

/**
 * One page from the search route (`search`), with no fallback to the list
 * route (for filters only the search route accepts). Always calls `search()`,
 * even when `probe` remembered a deployment without search: a 200 clears the
 * probe, a `searchNotServed` error (501 `SEARCH_NOT_CONFIGURED` or 404) marks
 * it and rethrows, and every other error is rethrown without changing `probe`.
 * @internal
 */
export async function searchOnly<T>(search: () => Promise<T>, probe: SearchProbe): Promise<T> {
  try {
    const result = await search()
    probe.notServed = false
    return result
  } catch (error) {
    if (searchNotServed(error)) probe.notServed = true
    throw error
  }
}

function isPage(value: unknown, field: string): boolean {
  return isJsonObject(value) && Array.isArray(value[field])
}

function isJsonObject(value: unknown): value is Readonly<Record<string, unknown>> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/**
 * Whether an error from a list route means the deployment serves that list
 * from search now (410 `GONE`).
 * @internal
 */
export function listRetired(error: unknown): boolean {
  return error instanceof DaytonaError && error.statusCode === 410 && error.code === 'GONE'
}

/**
 * Refuses `'search'` as an image or snapshot reference: `GET /images/search`
 * and `GET /snapshots/search` are the search routes, so that name cannot be
 * read by name (a get of it would reach the search route). Same as Python's
 * `_refuse_search_name`.
 * @internal
 */
export function refuseSearchName(ref: string, kind: 'image' | 'snapshot'): void {
  if (ref === 'search') {
    throw createDaytonaError(`'search' cannot be looked up by name; it is reserved for the search route — use the ${kind} ID`, 400, 'BAD_REQUEST', 'SDK')
  }
}

export function refuseResourceSearchName(ref: string, kind: 'secret' | 'volume'): void {
  if (ref === 'search') throw createDaytonaError(`'search' cannot be used as a ${kind} name; it is reserved for the search route`, 400, 'BAD_REQUEST', 'SDK')
}
