/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { optionalQueryText, pageParams } from './pageParams.js'
import { pathSegment } from './pathSegment.js'
import { frozenPage } from './frozen.js'
import { listPage } from './listPage.js'
import { regionIdsParam } from './clientSearch.js'
import { SearchProbe, refuseSearchName, searchOnly, searchOrList } from './searchFirst.js'
import type { AxiosInstance } from 'axios'
import { credentialSafeDiagnostics } from '../diagnostics.js'
import { Snapshot } from './Image.js'
import type * as api from './gen/api-types.js'
import type { ListResult } from './types.js'
import { assertKnownOptions, optionKeys, snapshotOptions } from './options.js'
import { getArtifact } from './artifactOptions.js'
import { retrySandboxTransition } from './sandboxTransitionRetry.js'
import { closedSignalOf, ensureOpenOf } from './http.js'
import type { GetArtifactOptions } from './artifactOptions.js'
import { INTERNAL, assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import { iterPages } from './pages.js'

export type { GetArtifactOptions } from './artifactOptions.js'

export interface ListSnapshotsOptions {
  readonly cursor?: string
  readonly limit?: number
  readonly name?: string
  readonly sandboxId?: string
  /**
   * Filter snapshots by home region (`regionId`). Accepts a single region ID
   * or a list of region IDs (any-of). Broader regions (such as `us` or
   * `earth`) expand server-side to all regions inside them. Requires search
   * (`GET /snapshots/search`); never falls back to `GET /snapshots`.
   */
  readonly region?: string | readonly string[]
}

const LIST_SNAPSHOTS_OPTION_KEYS = optionKeys<ListSnapshotsOptions>()({ cursor: true, limit: true, name: true, sandboxId: true, region: true })

export class SnapshotsService {
  private readonly searchProbe = new SearchProbe()

  /** @internal */
  constructor(token: Internal, http: AxiosInstance)
  /** Built by the SDK: get it from the client or a sandbox. */
  constructor(token: Internal, init: never)
  constructor(token: Internal, private readonly http: AxiosInstance) {
    assertInternal(token, 'SnapshotsService')
    credentialSafeDiagnostics(this, () => ({ type: 'SnapshotsService' }))
  }

  /**
   * List snapshots, one page. Reads `GET /snapshots/search` (every region,
   * eventually consistent: a snapshot you just captured may be missing until
   * the index catches up; `get()` reads it at once) and, on a deployment without
   * search, `GET /snapshots` (unless `region` is set, which requires search).
   */
  public async list(options: ListSnapshotsOptions = {}): Promise<ListResult<Snapshot>> {
    options = snapshotOptions('ListSnapshotsOptions', options, LIST_SNAPSHOTS_OPTION_KEYS) ?? {}
    const pageQuery = pageParams(options.cursor, options.limit)
    const name = optionalQueryText(options.name, 'name')
    const sandboxId = optionalQueryText(options.sandboxId, 'sandboxId')
    const regionIds = regionIdsParam(options.region)
    const params = regionIds === undefined
      ? { ...pageQuery, name, sandbox_id: sandboxId }
      : { ...pageQuery, name, sandbox_id: sandboxId, region_ids: regionIds }
    const search = () => this.http.get<api.SnapshotSearchPage>('/snapshots/search', { params }).then((response) => response.data)
    const data = regionIds !== undefined
      ? await searchOnly(search, this.searchProbe)
      : await searchOrList<api.SnapshotSearchPage | api.ListSnapshotsResponse>(
          search,
          () => this.http.get<api.ListSnapshotsResponse>('/snapshots', { params }).then((response) => response.data),
          this.searchProbe,
        )
    const page = listPage<api.Snapshot>(data, 'snapshots', 'snapshot list')
    return frozenPage({ items: page.items.map((snapshot) => new Snapshot(INTERNAL, snapshot)), nextCursor: page.nextCursor })
  }

  public async *iter(options: ListSnapshotsOptions = {}): AsyncIterable<Snapshot> {
    options = snapshotOptions('ListSnapshotsOptions', options, LIST_SNAPSHOTS_OPTION_KEYS) ?? {}
    const base = Array.isArray(options.region) ? { ...options, region: [...options.region] } : options
    yield* iterPages((cursor) => this.list({ ...base, cursor }), options.cursor ?? undefined)
  }

  /**
   * Fetch a snapshot by ID or name. `'search'` cannot be looked up by name
   * (`GET /snapshots/search` is the search route): it throws a
   * `BadRequestError` before any request; read such a snapshot by its ID.
   */
  public async get(snapshotId: string, options: GetArtifactOptions = {}): Promise<Snapshot> {
    refuseSearchName(snapshotId, 'snapshot')
    return getArtifact(this.http, `/snapshots/${pathSegment(snapshotId, 'snapshotId')}`, options,
      // SAFETY: the Snapshot constructor checks the response against the contract.
      (data) => new Snapshot(INTERNAL, data as api.Snapshot))
  }

  /**
   * Delete a snapshot by id or name. While the only sandboxes still referencing it
   * are being deleted, the API refuses with 409 `SANDBOX_TRANSITION_IN_PROGRESS`,
   * which this method retries for up to 30 seconds (honouring its retry hint),
   * or, on an API that does not send that code for deletes yet, a plain
   * `CONFLICT`. A plain `CONFLICT`, which is also the answer while a live
   * sandbox still references the snapshot, throws `ConflictError` at once; right after
   * deleting a sandbox, retry it after a moment.
   */
  public async delete(snapshotId: string): Promise<void> {
    const path = `/snapshots/${pathSegment(snapshotId, 'snapshotId')}`
    await retrySandboxTransition(() => this.http.delete(path), { ensureOpen: ensureOpenOf(this.http), closed: closedSignalOf(this.http) })
  }
}
