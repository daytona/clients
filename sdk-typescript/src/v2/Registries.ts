/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/*
 * Daytona SDK — RegistriesService.
 *
 * Project container-registry credentials, which image pulls and builds use to
 * reach private registries. Passwords are write-only: the API never returns
 * them, and the SDK keeps no copy of one it sends.
 *
 * Uses the `/registries` routes, scoped to the API key's project.
 */

import { NotFoundError } from './errors/DaytonaError.js'
import { pageParams } from './pageParams.js'
import { pathSegment } from './pathSegment.js'
import { deepFrozen, frozenPage } from './frozen.js'
import { listPage } from './listPage.js'
import type { AxiosInstance } from 'axios'
import { credentialSafeDiagnostics } from '../diagnostics.js'
import { assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import type * as api from './gen/api-types.js'
import { RegistryKind as REGISTRY_KINDS } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import type { ListResult } from './types.js'
import { isBlank } from './pyText.js'
import { assertKnownOptions, assertOptionsObject, badRequest, optionKeys, snapshotOptions } from './options.js'
import { checkResponse } from './responseFields.js'
import type { ResponseFields } from './responseFields.js'
import { iterPages } from './pages.js'

/** How a registry credential authenticates; `unknown` for a kind this release does not know (see `rawKind`). */
export type RegistryKind = (typeof REGISTRY_KINDS)[number] | 'unknown'

/** A project registry credential's metadata; the password is write-only and never returned. */
export interface Registry {
  /** The normalized registry host (Docker Hub aliases read `index.docker.io`). */
  readonly host: string
  readonly kind: RegistryKind
  readonly rawKind: string
  readonly username: string
  readonly description?: string
  readonly createdAt: string
  readonly updatedAt: string
}

/** Options for creating or replacing a registry credential. */
export interface SetRegistryOptions {
  readonly username: string
  /** Write-only, never returned. Required for every kind but `ecr_role`. */
  readonly password?: string
  /**
   * For `ecr_role`, `username` is the IAM role ARN the platform assumes, and
   * no password is needed. Omitted keeps the stored kind of an existing
   * credential (see `description`); a new credential defaults to `basic`.
   */
  readonly kind?: Exclude<RegistryKind, 'unknown'>
  /**
   * Omitted keeps the stored description of an existing credential. An
   * omitted `kind` or `description` is read first with `get()` (one more
   * request, not atomic with the write; an error from it other than
   * not-found fails the call). `''` clears it.
   */
  readonly description?: string
}

export interface ListRegistriesOptions {
  readonly cursor?: string
  readonly limit?: number
}

const SET_REGISTRY_KEYS = optionKeys<SetRegistryOptions>()({ username: true, password: true, kind: true, description: true })
const LIST_REGISTRIES_KEYS = optionKeys<ListRegistriesOptions>()({ cursor: true, limit: true })

const REGISTRY: ResponseFields = { host: 'string', kind: 'string', username: 'string', created_at: 'timestamp', updated_at: 'timestamp', description: 'string?' }

const PASSWORD_REQUIRED = 'password is required unless kind is ecr_role'

function mapRegistry(value: unknown): Registry {
  const registry = checkResponse<api.Registry>(value, REGISTRY, 'registry')
  return deepFrozen({
    host: registry.host,
    kind: knownOrUnknown(registry.kind, REGISTRY_KINDS),
    rawKind: registry.kind,
    username: registry.username,
    description: registry.description ?? undefined,
    createdAt: registry.created_at,
    updatedAt: registry.updated_at,
  })
}

/** Service for managing the project's container-registry credentials. */
export class RegistriesService {
  /** @internal */
  constructor(token: Internal, api: AxiosInstance)
  /** Built by the SDK: get it from the client. */
  constructor(token: Internal, init: never)
  constructor(token: Internal, private readonly api: AxiosInstance) {
    assertInternal(token, 'RegistriesService')
    credentialSafeDiagnostics(this, () => ({ type: 'RegistriesService' }))
  }

  /** Lists one page of registry credential metadata (never passwords). */
  public async list(options: ListRegistriesOptions = {}): Promise<ListResult<Registry>> {
    options = snapshotOptions('ListRegistriesOptions', options, LIST_REGISTRIES_KEYS) ?? {}
    const params = pageParams(options.cursor, options.limit)
    const { data } = await this.api.get<api.RegistryPage>('/registries', { params })
    const page = listPage<api.Registry>(data, 'registries', 'registry list')
    return frozenPage({ items: page.items.map(mapRegistry), nextCursor: page.nextCursor })
  }

  public async *iter(options: ListRegistriesOptions = {}): AsyncIterable<Registry> {
    options = snapshotOptions('ListRegistriesOptions', options, LIST_REGISTRIES_KEYS) ?? {}
    yield* iterPages((cursor) => this.list({ ...options, cursor }), options.cursor)
  }

  /** Gets one registry credential's metadata (never its password). */
  public async get(host: string): Promise<Registry> {
    const { data } = await this.api.get<api.Registry>(`/registries/${pathSegment(host, 'host')}`)
    return mapRegistry(data)
  }

  /** Creates or replaces the credential for `host` and returns its metadata. */
  public async set(host: string, options: SetRegistryOptions): Promise<Registry> {
    const path = `/registries/${pathSegment(host, 'host')}`
    // The options are required: an omitted value is refused like any non-object.
    assertOptionsObject('SetRegistryOptions', options)
    assertKnownOptions('SetRegistryOptions', options, SET_REGISTRY_KEYS)
    // Each read once: a getter cannot answer the check and the request differently.
    // `null` is omitted, as Python reads `None`.
    const username: unknown = options.username
    const password: unknown = options.password ?? undefined
    const kind: unknown = options.kind ?? undefined
    let description: unknown = options.description ?? undefined
    if (typeof username !== 'string' || isBlank(username)) throw badRequest('username must be a non-empty string')
    if (kind !== undefined && !(REGISTRY_KINDS as readonly unknown[]).includes(kind)) {
      throw badRequest(`kind must be one of ${REGISTRY_KINDS.join(', ')}`)
    }
    if (password !== undefined && (typeof password !== 'string' || password === '')) throw badRequest('password must be a non-empty string')
    if (description !== undefined && typeof description !== 'string') throw badRequest('description must be a string')
    if (password === undefined && kind !== undefined && kind !== 'ecr_role') throw badRequest(PASSWORD_REQUIRED)
    // SAFETY: `kind` was checked above to be undefined or one of the known kinds.
    let wireKind = kind as string | undefined
    if (wireKind === undefined || description === undefined) {
      // The API replaces the whole credential: keep what the caller did not restate.
      const stored = await this.stored(host)
      if (stored !== undefined) {
        wireKind ??= stored.rawKind
        description ??= stored.description
      }
    }
    if (password === undefined && wireKind !== 'ecr_role') throw badRequest(PASSWORD_REQUIRED)
    const body: Partial<api.SetRegistryRequest> & { username: string } = { username }
    if (wireKind !== undefined) body.kind = wireKind
    if (typeof password === 'string') body.password = password
    if (typeof description === 'string') body.description = description
    const { data } = await this.api.put<api.Registry>(path, body)
    return mapRegistry(data)
  }

  private async stored(host: string): Promise<Registry | undefined> {
    try {
      return await this.get(host)
    } catch (error) {
      if (error instanceof NotFoundError) return undefined
      throw error
    }
  }

  /** Deletes the credential for `host`. */
  public async delete(host: string): Promise<void> {
    await this.api.delete(`/registries/${pathSegment(host, 'host')}`)
  }
}
