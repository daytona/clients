/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { pageParams } from './pageParams.js'
import { pathSegment } from './pathSegment.js'
import { deepFrozen, frozenPage } from './frozen.js'
import { listPage } from './listPage.js'
import type { AxiosInstance } from 'axios'
import { credentialSafeDiagnostics } from '../diagnostics.js'
import { assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import type { CreateReservationOptions, CreateReservationsBulkOptions, ListReservationsOptions, MacReservation, MacReservationBatch, MacReservationSoftware, RenewReservationOptions, UpdateReservationOptions } from './macTypes.js'
import type { ListResult } from './types.js'
import type * as api from './gen/api-types.js'
import { randomIdempotencyKey } from './http.js'
import { MacReservationEndReason as END_REASONS, MacReservationFeature as FEATURES, MacReservationOrigin as ORIGINS, MacReservationStatus as STATUSES } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { mapMacResources } from './macMappers.js'
import { assertKnownOptions, assertOptionsObject, badRequest, idempotencyKeyText, optionKeys, snapshotOptions } from './options.js'
import { arrayOf, checkResponse, MAC_RESERVATION, nested } from './responseFields.js'
import { iterPages } from './pages.js'

const CREATE_RESERVATION_KEYS = optionKeys<CreateReservationOptions>()({ region: true, model: true, autoRenew: true, autoRenewWhenEmpty: true, periods: true, termDays: true, idempotencyKey: true })
const CREATE_RESERVATIONS_BULK_KEYS = optionKeys<CreateReservationsBulkOptions>()({ ...CREATE_RESERVATION_KEYS, count: true, minCount: true })
const LIST_RESERVATIONS_KEYS = optionKeys<ListReservationsOptions>()({ cursor: true, limit: true })
const RENEW_RESERVATION_KEYS = optionKeys<RenewReservationOptions>()({ idempotencyKey: true, periods: true })
const UPDATE_RESERVATION_KEYS = optionKeys<UpdateReservationOptions>()({ autoRenew: true, autoRenewWhenEmpty: true })

function setReservationPurchaseFields(
  body: api.CreateReservationRequest,
  { model, autoRenew, autoRenewWhenEmpty, periods, termDays }: CreateReservationOptions,
): void {
  // A blank region names no region; a blank model uses the region's default.
  if (typeof body.region_id !== 'string') throw badRequest('region must be a string')
  if (model !== undefined && typeof model !== 'string') throw badRequest('model must be a string')
  checkReservationBool('autoRenew', autoRenew)
  checkReservationBool('autoRenewWhenEmpty', autoRenewWhenEmpty)
  checkReservationPeriods(periods)
  checkReservationTermDays(termDays)
  if (model !== undefined) body.model = model
  if (autoRenew !== undefined) body.auto_renew = autoRenew
  if (autoRenewWhenEmpty !== undefined) body.auto_renew_when_empty = autoRenewWhenEmpty
  if (periods !== undefined) body.periods = periods
  if (termDays === 1 || termDays === 30) body.term_days = termDays
}

function checkReservationBool(name: string, value: boolean | undefined): void {
  if (value !== undefined && typeof value !== 'boolean') throw badRequest(`${name} must be a boolean`)
}

// The contract's terms (1 or 30 days); the API decides which a model sells
// and refuses termDays sent with periods. `null` is refused, as for periods.
function checkReservationTermDays(termDays: number | undefined): void {
  if (termDays !== undefined && termDays !== 1 && termDays !== 30) {
    throw badRequest('termDays must be 1 or 30')
  }
}

function checkReservationPeriods(periods: number | undefined): void {
  if (periods !== undefined && (!Number.isInteger(periods) || periods < 1 || periods > 30)) {
    throw badRequest('periods must be an integer from 1 to 30')
  }
}

function reservation(wire: api.MacReservation): MacReservation {
  const value = checkResponse<api.MacReservation>(wire, MAC_RESERVATION, 'reservation')
  return deepFrozen({
    id: value.id,
    region: value.region_id,
    orgId: value.org_id,
    projectId: value.project_id,
    autoRenew: value.auto_renew,
    autoRenewWhenEmpty: value.auto_renew_when_empty ?? undefined,
    slotsUsed: value.slots_used,
    model: value.model ?? undefined,
    capacity: value.capacity == null ? undefined : mapMacResources(value.capacity),
    resourcesUsed: mapMacResources(value.resources_used),
    periodN: value.period_n,
    periodSeconds: value.period_seconds,
    createdAt: value.created_at,
    activatedAt: value.activated_at ?? undefined,
    pendingMacStartedAt: value.pending_mac_started_at ?? undefined,
    periodStartedAt: value.period_started_at ?? undefined,
    periodEnd: value.period_end ?? undefined,
    reissuedAt: value.reissued_at ?? undefined,
    endedAt: value.ended_at ?? undefined,
    renewalPending: value.renewal_pending,
    renewalError: value.renewal_error ?? undefined,
    status: knownOrUnknown(value.status, STATUSES),
    rawStatus: value.status,
    endReason: value.end_reason == null ? undefined : knownOrUnknown(value.end_reason, END_REASONS),
    rawEndReason: value.end_reason ?? undefined,
    origin: knownOrUnknown(value.origin, ORIGINS),
    rawOrigin: value.origin,
    termDays: value.term_days ?? undefined,
    software: value.software == null ? undefined : reservationSoftware(value.software),
  })
}

function reservationSoftware(value: api.MacReservationSoftware): MacReservationSoftware {
  return {
    version: value.version ?? undefined,
    buildSha: value.build_sha ?? undefined,
    builtAt: value.built_at ?? undefined,
    features: value.features.map((feature) => knownOrUnknown(feature, FEATURES)),
    rawFeatures: [...value.features],
  }
}

/**
 * Dedicated-Mac reservations. A macOS sandbox runs on a Mac the organization
 * has reserved: reserve one here, or let a macOS create buy one
 * (`reservation: 'new'`, or the organization's auto-reserve). A reservation
 * lasts 24-hour periods, each charged when it starts. Reserving, renewing and
 * turning auto-renew on need macOS access enabled for the organization
 * (otherwise `403` `FEATURE_NOT_ENABLED`, thrown as
 * `FeatureNotEnabledError`); listing, reading and turning auto-renew off do not.
 */
export class ReservationsService {
  /** @internal */
  constructor(token: Internal, http: AxiosInstance)
  /** Built by the SDK: get it from the client or a sandbox. */
  constructor(token: Internal, init: never)
  constructor(token: Internal, private readonly http: AxiosInstance) {
    assertInternal(token, 'ReservationsService')
    credentialSafeDiagnostics(this, () => ({ type: 'ReservationsService' }))
  }

  /**
   * Reserve a Mac of `model` in `region`. Mac model slug from GET /mac-models. Omitted uses the region's default model. An unavailable model is never upgraded.
   * The request always carries an `Idempotency-Key`:
   * `idempotencyKey` when given, otherwise a random key the SDK generates for
   * this call. Pass your own key if you may retry, so a retry after a lost
   * response returns the same reservation instead of reserving a second Mac.
   * Fails with `ConflictError` `code === 'NO_MAC_AVAILABLE'` when no Mac of
   * that model is free in the region, and throws `LimitExceededError` (a `RateLimitError`) with `limit === 'max_mac_reservations'` when the organization holds its Mac reservation limit.
   */
  public async create(options: CreateReservationOptions): Promise<MacReservation> {
    assertOptionsObject('CreateReservationOptions', options)
    assertKnownOptions('CreateReservationOptions', options, CREATE_RESERVATION_KEYS)
    const body: api.CreateReservationRequest = { region_id: options.region }
    setReservationPurchaseFields(body, options)
    const { data } = await this.http.post<api.MacReservation>('/reservations', body, idempotencyHeaders(options.idempotencyKey))
    return reservation(data)
  }

  /**
   * Reserve count Macs of one model in region in one request. minCount (default count) is the fewest to accept: with fewer Macs free or fewer left under the organization's Mac reservation limit, the request reserves as many as are free and fit, or none, throwing LimitExceededError (a RateLimitError) limit === 'max_mac_reservations' when fewer than minCount fit under the limit (checked first), or ConflictError code === 'NO_MAC_AVAILABLE' when fewer than minCount are free. The request always carries an Idempotency-Key: idempotencyKey when given, otherwise a random key the SDK generates for this call. Pass your own key if you may retry, so a retry after a lost response returns the same reservations instead of reserving more Macs.
   */
  public async createBulk(options: CreateReservationsBulkOptions): Promise<MacReservationBatch> {
    assertOptionsObject('CreateReservationsBulkOptions', options)
    assertKnownOptions('CreateReservationsBulkOptions', options, CREATE_RESERVATIONS_BULK_KEYS)
    const { count, minCount } = options
    const body: api.CreateReservationsBulkRequest = { region_id: options.region, count }
    setReservationPurchaseFields(body, options)
    if (typeof count !== 'number' || !Number.isInteger(count) || count < 1 || count > 100) throw badRequest('count must be an integer from 1 to 100')
    // MinCount cannot accept more Macs than the purchase requests.
    if (minCount !== undefined && (typeof minCount !== 'number' || !Number.isInteger(minCount) || minCount < 1 || minCount > count)) {
      throw badRequest('minCount must be an integer from 1 to count')
    }
    if (minCount !== undefined) body.min_count = minCount
    const { data } = await this.http.post<api.MacReservationBatch>('/reservations/bulk', body, idempotencyHeaders(options.idempotencyKey))
    const batch = checkResponse<api.MacReservationBatch>(data, { requested: 'integer', reserved: 'integer', reservations: arrayOf(nested(MAC_RESERVATION)) }, 'reservation batch')
    return deepFrozen({ requested: batch.requested, reserved: batch.reserved, reservations: batch.reservations.map(reservation) })
  }

  /** One page of the organization's reservations. */
  public async list(options: ListReservationsOptions = {}): Promise<ListResult<MacReservation>> {
    options = snapshotOptions('ListReservationsOptions', options, LIST_RESERVATIONS_KEYS) ?? {}
    const { data } = await this.http.get<api.ListReservationsResponse>('/reservations', { params: pageParams(options.cursor, options.limit) })
    const page = listPage<api.MacReservationListItem>(data, 'reservations', 'reservation list')
    return frozenPage({ items: page.items.map(reservation), nextCursor: page.nextCursor })
  }

  public async *iter(options: ListReservationsOptions = {}): AsyncIterable<MacReservation> {
    options = snapshotOptions('ListReservationsOptions', options, LIST_RESERVATIONS_KEYS) ?? {}
    yield* iterPages((cursor) => this.list({ ...options, cursor }), options.cursor)
  }

  /**
   * Fetch one Mac reservation of the organization by its id. A reservation
   * that does not exist, or belongs to another organization, throws
   * `NotFoundError`.
   */
  public async get(reservationId: string): Promise<MacReservation> {
    const { data } = await this.http.get<api.MacReservation>(`/reservations/${pathSegment(reservationId, 'reservationId')}`)
    return reservation(data)
  }

  /**
   * Add paid periods to a reservation, up to the region's limit in the Mac catalog. Retry with the same key and period count to avoid paying twice. Throws LimitExceededError (a RateLimitError) with limit === 'max_mac_reservations' when the renewal would keep the organization over its Mac reservation limit.
   */
  public async renew(reservationId: string, options: RenewReservationOptions = {}): Promise<MacReservation> {
    const path = `/reservations/${pathSegment(reservationId, 'reservationId')}/renew`
    assertKnownOptions('RenewReservationOptions', options, RENEW_RESERVATION_KEYS)
    const periods = options.periods
    checkReservationPeriods(periods)
    const body: api.CreateReservationRenewalRequest | undefined = periods === undefined ? undefined : { periods }
    const { data } = await this.http.post<api.MacReservation>(path, body, idempotencyHeaders(options.idempotencyKey))
    return reservation(data)
  }

  /**
   * Change one or both renewal settings. Omitted settings stay unchanged. Turning auto-renew on needs the
   * organization's macOS access enabled; turning it off works
   * without that access, so an organization can stop a reservation renewing. Fails with
   * `ConflictError` when the reservation is no longer live.
   */
  public async update(reservationId: string, options: UpdateReservationOptions): Promise<MacReservation> {
    const path = `/reservations/${pathSegment(reservationId, 'reservationId')}`
    assertOptionsObject('UpdateReservationOptions', options)
    assertKnownOptions('UpdateReservationOptions', options, UPDATE_RESERVATION_KEYS)
    const { autoRenew, autoRenewWhenEmpty } = options
    checkReservationBool('autoRenew', autoRenew)
    checkReservationBool('autoRenewWhenEmpty', autoRenewWhenEmpty)
    if (autoRenew === undefined && autoRenewWhenEmpty === undefined) throw badRequest('set autoRenew or autoRenewWhenEmpty')
    const body: api.UpdateReservationRequest = {}
    if (autoRenew !== undefined) body.auto_renew = autoRenew
    if (autoRenewWhenEmpty !== undefined) body.auto_renew_when_empty = autoRenewWhenEmpty
    const { data } = await this.http.patch<api.MacReservation>(path, body)
    return reservation(data)
  }
}

// Every purchase and renewal carries a key: the caller's, or a fresh one per call.
function idempotencyHeaders(idempotencyKey: string | undefined) {
  return { headers: { 'Idempotency-Key': idempotencyKey == null ? randomIdempotencyKey() : idempotencyKeyText(idempotencyKey) } }
}
