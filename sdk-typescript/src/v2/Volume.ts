/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { isBlank } from './pyText.js'
import { pageParams } from './pageParams.js'
import { sleep } from './http.js'
import { ConflictError } from './errors/DaytonaError.js'
import { pathSegment } from './pathSegment.js'
import { deepFrozen, frozenPage } from './frozen.js'
import { listPage } from './listPage.js'
import type { AxiosInstance } from 'axios'
import { credentialSafeDiagnostics } from '../diagnostics.js'
import { assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import type * as api from './gen/api-types.js'
import type { JsonValue, ListResult, SearchOrder, SearchResult, SearchTimestamp, VolumeState, VolumeType } from './types.js'
import { VolumeStatus as VOLUME_STATUSES, VolumeType as VOLUME_TYPES } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { NotFoundError } from './errors/DaytonaError.js'
import { MAX_INT32, assertKnownOptions, assertOptionsObject, badRequest, optionKeys, snapshotOptions } from './options.js'
import { checkResponse } from './responseFields.js'
import type { ResponseFields } from './responseFields.js'
import { iterPages } from './pages.js'
import { searchTimestamp } from './clientSearch.js'
import { commaList, omitNullSearchOptions, resourceSearchParams, resourceSearchResult } from './resourceSearch.js'
import type { CommonResourceSearchOptions } from './resourceSearch.js'
import { SearchProbe, refuseResourceSearchName, searchOrList } from './searchFirst.js'

/** A volume that preserves files between sandboxes. */
export interface Volume {
  readonly id: string
  readonly name: string
  readonly type: VolumeType
  readonly rawType: string
  readonly sizeGib?: number
  readonly status: VolumeState
  readonly rawStatus: string
  readonly error?: string
  readonly createdAt: string
  readonly updatedAt: string
  readonly lastUsedAt?: string
  readonly options?: Readonly<Record<string, JsonValue>>
  readonly usedBytes?: number
  readonly usedBytesAt?: string
}

export interface GetVolumeOptions {
  readonly create?: boolean
  readonly idOnly?: boolean
}

export interface CreateVolumeOptions {
  readonly name: string
  /** Disk volumes only; omitted uses the server default. */
  readonly sizeGib?: number
  /** Omitted lets the server choose the volume's type (`bucket` when `bucket` is given). */
  readonly type?: Exclude<VolumeType, 'unknown'>
  /**
   * An existing S3-compatible bucket of yours to mount as a bucket volume;
   * without it, a bucket volume uses a platform-managed bucket.
   */
  readonly bucket?: BucketOptions
}

/**
 * An existing S3-compatible bucket for `volumes.create({ bucket })`.
 *
 * The platform reaches the bucket either with two project secret names,
 * `accessKeySecret` and `secretKeySecret` (the secrets holding the access key
 * and the secret key), or, for an AWS bucket, with `roleArn` alone: an IAM
 * role the platform assumes with your organization ID as its external ID.
 */
export interface BucketOptions {
  readonly name: string
  /** A non-AWS S3 endpoint (`http(s)://…`); omitted means AWS. */
  readonly endpoint?: string
  /** The bucket's S3 region (not a Daytona region); omitted uses the default bucket region. */
  readonly region?: string
  /** The key prefix the volume is scoped to. */
  readonly prefix?: string
  /** Path-style bucket addressing; `false` when omitted. */
  readonly pathStyle?: boolean
  readonly accessKeySecret?: string
  readonly secretKeySecret?: string
  readonly roleArn?: string
}

export interface DeleteVolumeOptions {
  readonly idOnly?: boolean
}

export interface ListVolumesOptions {
  readonly cursor?: string
  readonly limit?: number
}

export interface SearchVolumesOptions extends CommonResourceSearchOptions {
  readonly types?: Exclude<VolumeType, 'unknown'> | readonly Exclude<VolumeType, 'unknown'>[] | null
  readonly statuses?: 'ready' | 'deleting' | 'error' | readonly ('ready' | 'deleting' | 'error')[] | null
  readonly imported?: boolean | null
  readonly lastUsedStartAt?: SearchTimestamp | null
  readonly lastUsedEndAt?: SearchTimestamp | null
  readonly sort?: 'created_at' | 'updated_at' | 'name' | 'used_bytes' | 'last_used_at' | 'size_gib' | null
  readonly order?: SearchOrder | null
}

const GET_VOLUME_KEYS = optionKeys<GetVolumeOptions>()({ create: true, idOnly: true })
const CREATE_VOLUME_KEYS = optionKeys<CreateVolumeOptions>()({ name: true, sizeGib: true, type: true, bucket: true })
const BUCKET_OPTIONS_KEYS = optionKeys<BucketOptions>()({ name: true, endpoint: true, region: true, prefix: true, pathStyle: true, accessKeySecret: true, secretKeySecret: true, roleArn: true })
const DELETE_VOLUME_KEYS = optionKeys<DeleteVolumeOptions>()({ idOnly: true })
const LIST_VOLUMES_KEYS = optionKeys<ListVolumesOptions>()({ cursor: true, limit: true })
const SEARCH_VOLUMES_KEYS = optionKeys<SearchVolumesOptions>()({ q: true, name: true, namePrefix: true, types: true, statuses: true, imported: true, createdStartAt: true, createdEndAt: true, updatedStartAt: true, updatedEndAt: true, lastUsedStartAt: true, lastUsedEndAt: true, sort: true, order: true, cursor: true, limit: true })

function refConfig(options?: DeleteVolumeOptions): { readonly params: { readonly id_only: true } } | undefined {
  return options?.idOnly ? { params: { id_only: true } } : undefined
}

const VOLUME: ResponseFields = {
  id: 'string', name: 'string', type: 'string', status: 'string', created_at: 'timestamp', updated_at: 'timestamp',
  size_gib: 'integer?', error: 'string?', last_used_at: 'timestamp?', options: 'object?', used_bytes: 'integer?', used_bytes_at: 'timestamp?',
}

function mapVolume(value: unknown): Volume {
  const volume = checkResponse<api.Volume>(value, VOLUME, 'volume')
  return deepFrozen({
    id: volume.id,
    name: volume.name,
    type: knownOrUnknown(volume.type, VOLUME_TYPES),
    rawType: volume.type,
    status: knownOrUnknown(volume.status, VOLUME_STATUSES),
    rawStatus: volume.status,
    createdAt: volume.created_at,
    updatedAt: volume.updated_at,
    sizeGib: volume.size_gib ?? undefined,
    error: volume.error ?? undefined,
    lastUsedAt: volume.last_used_at ?? undefined,
    // The parsed response's own value (nothing else holds it), deep-frozen
    // with the model by an iterative walk: no recursive copy of deep JSON.
    options: volume.options ?? undefined,
    usedBytes: volume.used_bytes ?? undefined,
    usedBytesAt: volume.used_bytes_at ?? undefined,
  })
}

/** Manage named volumes and attach them with `create({ volumes })`. */
export class VolumesService {
  private readonly searchProbe = new SearchProbe()
  /** @internal */
  constructor(token: Internal, api: AxiosInstance)
  /** Built by the SDK: get it from the client or a sandbox. */
  constructor(token: Internal, init: never)
  constructor(token: Internal, private readonly api: AxiosInstance) {
    assertInternal(token, 'VolumesService')
    credentialSafeDiagnostics(this, () => ({ type: 'VolumesService' }))
  }

  private async listPage(options: ListVolumesOptions): Promise<ListResult<Volume>> {
    const params = pageParams(options.cursor, options.limit)
    const data = await searchOrList(
      async () => (await this.api.get<api.ListVolumesResponse>('/volumes/search', { params })).data,
      async () => (await this.api.get<api.ListVolumesResponse>('/volumes', { params })).data,
      this.searchProbe,
      'volumes',
    )
    const page = listPage<api.Volume>(data, 'volumes', 'volume list')
    return frozenPage({ items: page.items.map(mapVolume), nextCursor: page.nextCursor })
  }

  public async search(options: SearchVolumesOptions = {}): Promise<SearchResult<Volume>> {
    options = snapshotOptions('SearchVolumesOptions', options, SEARCH_VOLUMES_KEYS) ?? {}
    const normalized = omitNullSearchOptions(options)
    const params = resourceSearchParams(normalized, ['created_at', 'updated_at', 'name', 'used_bytes', 'last_used_at', 'size_gib'])
    if (normalized.types !== undefined) params.type = commaList('types', normalized.types, VOLUME_TYPES)
    if (normalized.statuses !== undefined) params.status = commaList('statuses', normalized.statuses, ['ready', 'deleting', 'error'])
    if (normalized.imported !== undefined) {
      if (typeof normalized.imported !== 'boolean') throw badRequest('imported must be a boolean')
      params.imported = normalized.imported ? 'true' : 'false'
    }
    if (normalized.lastUsedStartAt !== undefined) params.last_used_start_at = searchTimestamp(normalized.lastUsedStartAt)
    if (normalized.lastUsedEndAt !== undefined) params.last_used_end_at = searchTimestamp(normalized.lastUsedEndAt)
    const { data } = await this.api.get<api.ListVolumesResponse>('/volumes/search', { params })
    return resourceSearchResult(data, 'volumes', mapVolume)
  }

  public async list(options: ListVolumesOptions = {}): Promise<ListResult<Volume>> {
    options = snapshotOptions('ListVolumesOptions', options, LIST_VOLUMES_KEYS) ?? {}
    return this.listPage(options)
  }

  public async *iter(options: ListVolumesOptions = {}): AsyncIterable<Volume> {
    options = snapshotOptions('ListVolumesOptions', options, LIST_VOLUMES_KEYS) ?? {}
    yield* iterPages((cursor) => this.listPage({ ...options, cursor }), options.cursor)
  }

  /**
   * Get a volume by id or name; optionally create it when absent.
   *
   * `create: true` creates the volume named `nameOrId` when none is found.
   * When another caller creates that name first (the create answers 409
   * `CONFLICT`), the volume is read again by name, a few times over about a
   * second, and returned; the conflict is thrown if it never becomes
   * readable. Any other error is thrown as it is.
   */
  public async get(nameOrId: string, options: GetVolumeOptions = {}): Promise<Volume> {
    refuseResourceSearchName(nameOrId, 'volume')
    // The id first, then the options, as Python checks them.
    const path = `/volumes/${pathSegment(nameOrId, 'nameOrId')}`
    if (typeof options !== 'object' || options === null || Array.isArray(options)) {
      throw badRequest('volumes.get takes options; pass { create: true }')
    }
    assertKnownOptions('GetVolumeOptions', options, GET_VOLUME_KEYS)
    // A truthy string must never act as true (it would create a volume); null is
    // refused, as Python refuses None for its False defaults.
    for (const flag of ['create', 'idOnly'] as const) {
      const value: unknown = options[flag]
      if (value !== undefined && typeof value !== 'boolean') throw badRequest(`${flag} must be a boolean`)
    }
    try {
      const { data } = await this.api.get<api.Volume>(path, refConfig(options))
      return mapVolume(data)
    } catch (e) {
      if (!options.create || options.idOnly || !(e instanceof NotFoundError)) throw e
    }
    try {
      return await this.create({ name: nameOrId })
    } catch (conflict) {
      // Only the name conflict a racing create causes; any other 409 is thrown.
      if (!(conflict instanceof ConflictError) || conflict.statusCode !== 409 || conflict.code !== 'CONFLICT') throw conflict
      for (const delayMs of VOLUME_CONFLICT_REREAD_DELAYS_MS) {
        await sleep(delayMs)
        try {
          const { data } = await this.api.get<api.Volume>(path)
          return mapVolume(data)
        } catch (reread) {
          if (!(reread instanceof NotFoundError)) throw reread
        }
      }
      throw conflict
    }
  }

  /** Creates a volume; without `type` the server chooses its type. */
  public async create(options: CreateVolumeOptions): Promise<Volume> {
    // The options are required: an omitted value is refused like any non-object.
    assertOptionsObject('CreateVolumeOptions', options)
    assertKnownOptions('CreateVolumeOptions', options, CREATE_VOLUME_KEYS)
    if (typeof options.name !== 'string' || isBlank(options.name)) throw badRequest('name must be a non-empty string')
    refuseResourceSearchName(options.name, 'volume')
    // The type before the size, as Python checks them.
    if (options.type !== undefined && !(VOLUME_TYPES as readonly unknown[]).includes(options.type)) {
      throw badRequest(`type must be one of ${VOLUME_TYPES.join(', ')}`)
    }
    // The bucket, then the size, as Python checks them.
    // `null` omits the bucket and each of its optional fields, as Python's `None` does.
    const givenBucket = options.bucket ?? undefined
    const bucket = givenBucket === undefined ? undefined : bucketBody(givenBucket, options.type)
    const type = bucket === undefined ? options.type : 'bucket'
    if (options.sizeGib !== undefined && bucket !== undefined) throw badRequest('sizeGib applies to disk volumes only; a bucket volume has no size')
    // The contract's int32.
    if (options.sizeGib !== undefined && (!Number.isInteger(options.sizeGib) || options.sizeGib <= 0 || options.sizeGib > MAX_INT32)) {
      throw badRequest(`sizeGib must be a positive integer up to ${MAX_INT32}`)
    }
    const body: api.CreateVolumeRequest = { name: options.name, type, size_gib: options.sizeGib, bucket }
    const { data } = await this.api.post<api.Volume>('/volumes', body)
    const created = mapVolume(data)
    // A volume without a usable id cannot be mounted or deleted, as in Python.
    if (isBlank(created.id)) throw badRequest('volume response is missing its id')
    return created
  }

  /** Requests deletion and returns once the API accepts it. */
  public async delete(nameOrId: string, options: DeleteVolumeOptions = {}): Promise<void> {
    refuseResourceSearchName(nameOrId, 'volume')
    // The id first, then the options, as Python checks them.
    const path = `/volumes/${pathSegment(nameOrId, 'nameOrId')}`
    assertKnownOptions('DeleteVolumeOptions', options, DELETE_VOLUME_KEYS)
    if (options.idOnly !== undefined && typeof options.idOnly !== 'boolean') throw badRequest('idOnly must be a boolean')
    await this.api.delete(path, refConfig(options))
  }
}

/** The wire `bucket` of a volume create, refusing what the API would (as Python's `_bucket_body`). */
function bucketBody(given: BucketOptions, volumeType: string | undefined): api.BucketOptions {
  // SAFETY: `given` is defined, so the snapshot is too.
  const bucket = snapshotOptions('BucketOptions', given, BUCKET_OPTIONS_KEYS) as BucketOptions
  if (volumeType !== undefined && volumeType !== 'bucket') throw badRequest('bucket options need type bucket')
  const name: unknown = bucket.name
  if (typeof name !== 'string' || isBlank(name)) throw badRequest('bucket.name must be a non-empty string')
  const body: api.BucketOptions = { name }
  for (const field of ['endpoint', 'region', 'prefix'] as const) {
    const value: unknown = bucket[field]
    if (value === undefined || value === null) continue
    if (typeof value !== 'string') throw badRequest(`bucket.${field} must be a string`)
    body[field] = value
  }
  if (bucket.pathStyle !== undefined && bucket.pathStyle !== null) {
    if (typeof bucket.pathStyle !== 'boolean') throw badRequest('bucket.pathStyle must be a boolean')
    body.path_style = bucket.pathStyle
  }
  const credentials: { access_key_secret?: string; secret_key_secret?: string; role_arn?: string } = {}
  for (const [field, wire] of [['accessKeySecret', 'access_key_secret'], ['secretKeySecret', 'secret_key_secret'], ['roleArn', 'role_arn']] as const) {
    const value: unknown = bucket[field]
    if (value === undefined || value === null) continue
    if (typeof value !== 'string' || isBlank(value)) throw badRequest(`bucket.${field} must be a non-empty string`)
    credentials[wire] = value
  }
  const count = Object.keys(credentials).length
  if (credentials.role_arn !== undefined) {
    if (count > 1) throw badRequest('bucket.roleArn replaces bucket.accessKeySecret and bucket.secretKeySecret; give one or the other')
  } else if (count === 0) {
    throw badRequest('bucket needs accessKeySecret and secretKeySecret (project secret names), or roleArn')
  } else if (count === 1) {
    throw badRequest('bucket.accessKeySecret and bucket.secretKeySecret are required together')
  }
  body.credentials = credentials
  return body
}

// The pauses before each read of a volume another caller created first (as
// Python's _VOLUME_CONFLICT_REREAD_DELAYS, in milliseconds).
const VOLUME_CONFLICT_REREAD_DELAYS_MS: readonly number[] = [0, 50, 100, 200, 400]
