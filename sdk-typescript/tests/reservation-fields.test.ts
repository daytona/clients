/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import axios from 'axios'
import type * as api from '../src/v2/gen/api-types.js'
import { ReservationsService } from '../src/v2/Reservations.js'
import { INTERNAL } from '../src/v2/internal'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'
import type { MacReservation } from '../src/v2/macTypes.js'
import { MacReservationFeature } from '../src/v2/gen/api-enums.js'

// Full API response fixture, including optional lifecycle and billing fields.
const wire = {
  id: 'region-a:reservation-1',
  org_id: '00000000-0000-0000-0000-000000000001',
  project_id: '00000000-0000-0000-0000-000000000002',
  region_id: 'region-a',
  status: 'released',
  origin: 'auto',
  auto_renew: false,
  auto_renew_when_empty: true,
  slots_used: 2,
  model: 'm4-10c-16g',
  capacity: { cores: 10, memory_mib: 16384, disk_mib: 235520 },
  resources_used: { cores: 5, memory_mib: 8192, disk_mib: 117760 },
  period_n: 3,
  period_seconds: 86400,
  created_at: '2026-10-20T00:00:00Z',
  pending_mac_started_at: '2026-10-20T00:01:00Z',
  activated_at: '2026-10-20T00:02:00Z',
  period_started_at: '2026-10-22T00:02:00Z',
  period_end: '2026-10-23T00:02:00Z',
  reissued_at: '2026-10-21T00:00:00Z',
  ended_at: '2026-10-23T00:02:01Z',
  end_reason: 'expired',
  renewal_pending: true,
  renewal_error: 'budget held',
  term_days: 30,
  software: {
    version: '2.0.0',
    build_sha: '0123456789abcdef0123456789abcdef01234567',
    built_at: '2026-10-19T00:00:00Z',
    features: [...MacReservationFeature],
  },
} satisfies Required<api.MacReservation>

const listRow = { ...wire, cursor: 'row-cursor' } satisfies Required<api.MacReservationListItem>

const expected = {
  id: wire.id, orgId: wire.org_id, projectId: wire.project_id, region: wire.region_id,
  status: 'released', rawStatus: 'released', origin: 'auto', rawOrigin: 'auto',
  autoRenew: false, autoRenewWhenEmpty: true, slotsUsed: 2, model: wire.model,
  capacity: { cores: 10, memoryMib: 16384, diskMib: 235520 },
  resourcesUsed: { cores: 5, memoryMib: 8192, diskMib: 117760 },
  periodN: 3, periodSeconds: 86400, createdAt: wire.created_at,
  pendingMacStartedAt: wire.pending_mac_started_at, activatedAt: wire.activated_at,
  periodStartedAt: wire.period_started_at, periodEnd: wire.period_end,
  reissuedAt: wire.reissued_at, endedAt: wire.ended_at,
  endReason: 'expired', rawEndReason: 'expired', renewalPending: true, renewalError: 'budget held',
  termDays: 30,
  software: {
    version: '2.0.0', buildSha: wire.software.build_sha, builtAt: '2026-10-19T00:00:00Z',
    features: [...MacReservationFeature], rawFeatures: [...MacReservationFeature],
  },
} satisfies MacReservation

const operations = [
  ['get', (service: ReservationsService) => service.get(wire.id)],
  ['create', (service: ReservationsService) => service.create({ region: wire.region_id })],
  ['renew', (service: ReservationsService) => service.renew(wire.id)],
  ['update', (service: ReservationsService) => service.update(wire.id, { autoRenew: false })],
  ['list', async (service: ReservationsService) => (await service.list()).items[0]],
  ['createBulk', async (service: ReservationsService) => (await service.createBulk({ region: wire.region_id, count: 1 })).reservations[0]],
] as const

describe('reservation wire-to-public fields', () => {
  it('maps nested resources when the API returns physical capacity and usage', async () => {
    // Given
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {}, data: wire,
    }) })
    // When
    const result = await new ReservationsService(INTERNAL, http).get(wire.id)
    // Then: exact shapes also exclude the renamed snake_case keys.
    expect(result.capacity).toEqual({ cores: 10, memoryMib: 16384, diskMib: 235520 })
    expect(result.resourcesUsed).toEqual({ cores: 5, memoryMib: 8192, diskMib: 117760 })
  })

  it('ignores unknown top-level fields when the API adds reservation metadata', async () => {
    // Given: future fields include a nested object and snake_case names.
    const futureFields = { future_metadata: { revision: 2 }, futureFlag: true }
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {}, data: { ...wire, ...futureFields },
    }) })
    // When
    const result = await new ReservationsService(INTERNAL, http).get(wire.id)
    // Then: only the SDK-owned model is returned.
    expect(result).toEqual(expected)
  })

  it.each(operations)('maps every API field when %s returns a reservation', async (_name, operation) => {
    // Given: actual wire names, with envelopes for the two collection routes.
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {},
      data: config.url === '/reservations/bulk'
        ? { requested: 1, reserved: 1, reservations: [wire] }
        : config.method === 'get' && config.url === '/reservations'
          ? { reservations: [listRow], next_cursor: null } : wire,
    }) })
    // When
    const result = await operation(new ReservationsService(INTERNAL, http))
    // Then: known renamed snake_case fields are absent from the public object.
    expect(result).toEqual(expected)
  })

  it('exposes only SDK batch fields when a bulk purchase includes future metadata', async () => {
    // Given
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {},
      data: { requested: 2, reserved: 1, reservations: [wire], future_metadata: true },
    }) })
    // When
    const result = await new ReservationsService(INTERNAL, http).createBulk({ region: wire.region_id, count: 2, minCount: 1 })
    // Then
    expect(result).toEqual({ requested: 2, reserved: 1, reservations: [expected] })
  })

  it('omits unset purchase fields and sends selected periods and renewal settings', async () => {
    const requests: unknown[] = []
    const http = axios.create({ adapter: async (config) => {
      requests.push({ body: config.data === undefined ? undefined : JSON.parse(config.data), key: config.headers.get('Idempotency-Key') })
      const data = config.url === '/reservations/bulk' ? { requested: 2, reserved: 1, reservations: [wire] } : wire
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    } })
    const service = new ReservationsService(INTERNAL, http)
    await service.create({ region: wire.region_id, idempotencyKey: 'one' })
    await service.create({ region: wire.region_id, periods: 3, autoRenewWhenEmpty: false, idempotencyKey: 'multi' })
    await service.createBulk({ region: wire.region_id, count: 2, idempotencyKey: 'bulk-default' })
    await service.createBulk({ region: wire.region_id, count: 2, periods: 30, autoRenewWhenEmpty: true, idempotencyKey: 'bulk' })
    await service.renew(wire.id, { idempotencyKey: 'renew-default' })
    for (let i = 0; i < 2; i++) await service.renew(wire.id, { periods: 2, idempotencyKey: 'renew' })
    await service.update(wire.id, { autoRenew: false })
    await service.update(wire.id, { autoRenewWhenEmpty: false })
    await service.update(wire.id, { autoRenew: true, autoRenewWhenEmpty: false })
    expect(requests).toEqual([
      { body: { region_id: wire.region_id }, key: 'one' },
      { body: { region_id: wire.region_id, periods: 3, auto_renew_when_empty: false }, key: 'multi' },
      { body: { region_id: wire.region_id, count: 2 }, key: 'bulk-default' },
      { body: { region_id: wire.region_id, count: 2, periods: 30, auto_renew_when_empty: true }, key: 'bulk' },
      { body: undefined, key: 'renew-default' },
      { body: { periods: 2 }, key: 'renew' },
      { body: { periods: 2 }, key: 'renew' },
      { body: { auto_renew: false }, key: undefined },
      { body: { auto_renew_when_empty: false }, key: undefined },
      { body: { auto_renew: true, auto_renew_when_empty: false }, key: undefined },
    ])
  })

  it('validates and sends the same period count from an options getter', async () => {
    // An accessor's value can change between reads. Send the value validated for purchase.
    let reads = 0
    const http = axios.create({ adapter: async (config) => {
      expect(JSON.parse(config.data)).toEqual({ region_id: wire.region_id, periods: 2 })
      return { config, status: 200, statusText: 'OK', headers: {}, data: wire }
    } })
    const service = new ReservationsService(INTERNAL, http)
    await service.create({
      region: wire.region_id,
      get periods() { return reads++ === 0 ? 2 : 3 },
    })
  })

  it('preserves raw values when reservation enums are unknown', async () => {
    // Given
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {},
      data: { ...wire, status: 'future_status', origin: 'future_origin', end_reason: 'future_reason' },
    }) })
    // When
    const result = await new ReservationsService(INTERNAL, http).get(wire.id)
    // Then
    expect(result).toEqual({ ...expected, status: 'unknown', rawStatus: 'future_status',
      origin: 'unknown', rawOrigin: 'future_origin', endReason: 'unknown', rawEndReason: 'future_reason' })
  })

  it.each([null, undefined])('normalizes optional fields when the wire value is %s', async (value) => {
    // Given: a reservation that has not acquired a Mac or started its period.
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {},
      data: JSON.stringify({ ...wire, auto_renew: true, auto_renew_when_empty: value, slots_used: 0,
        activated_at: value, capacity: value, model: value, end_reason: value,
        ended_at: value, pending_mac_started_at: value, period_end: value,
        period_started_at: value, reissued_at: value, renewal_error: value, term_days: value, software: value }),
    }) })
    // When
    const result = await new ReservationsService(INTERNAL, http).get(wire.id)
    // Then
    expect(result).toEqual({ ...expected, autoRenew: true, autoRenewWhenEmpty: undefined, slotsUsed: 0,
      activatedAt: undefined, capacity: undefined, model: undefined, endReason: undefined, rawEndReason: undefined,
      endedAt: undefined, pendingMacStartedAt: undefined, periodEnd: undefined,
      periodStartedAt: undefined, reissuedAt: undefined, renewalError: undefined, termDays: undefined, software: undefined })
  })

  const getWithSoftware = (software: unknown) => new ReservationsService(INTERNAL, axios.create({ adapter: async (config) => ({
    config, status: 200, statusText: 'OK', headers: {}, data: { ...wire, software },
  }) })).get(wire.id)

  it('keeps the name and position of a Mac feature this release does not know', async () => {
    const rawFeatures = ['future_option', 'outbound_proxy_transparent_tcp', 'ca_certificates', 'desktop_resolution']
    const { software } = await getWithSoftware({ features: rawFeatures })
    // version, build_sha and built_at are omitted: each reads undefined.
    expect(software).toEqual({
      features: ['unknown', 'outbound_proxy_transparent_tcp', 'ca_certificates', 'desktop_resolution'],
      rawFeatures,
    })
  })

  it('reads null software details and no features, frozen', async () => {
    const { software } = await getWithSoftware({ version: null, build_sha: null, built_at: null, features: [] })
    expect(software).toEqual({ version: undefined, buildSha: undefined, builtAt: undefined, features: [], rawFeatures: [] })
    expect(Object.isFrozen(software?.features)).toBe(true)
  })

  it.each([
    [[], 'software'], [{}, 'software.features'], [{ features: null }, 'software.features'],
    [{ features: 'network_policy' }, 'software.features'], [{ features: [1] }, 'software.features[0]'],
    [{ features: [], version: 2 }, 'software.version'], [{ features: [], build_sha: 2 }, 'software.build_sha'],
    [{ features: [], built_at: '2026-10-19' }, 'software.built_at'],
  ])('refuses malformed Mac software %j naming %s', async (software, field) => {
    await expect(getWithSoftware(software)).rejects.toMatchObject({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining(field),
    })
  })

  it('sends termDays on a purchase and a bulk purchase', async () => {
    const bodies: unknown[] = []
    const http = axios.create({ adapter: async (config) => {
      bodies.push(JSON.parse(config.data))
      const data = config.url === '/reservations/bulk' ? { requested: 2, reserved: 2, reservations: [wire, wire] } : wire
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    } })
    const service = new ReservationsService(INTERNAL, http)
    const created = await service.create({ region: wire.region_id, termDays: 30, autoRenew: true })
    const bulk = await service.createBulk({ region: wire.region_id, count: 2, termDays: 1 })
    expect(bodies).toEqual([
      { region_id: wire.region_id, auto_renew: true, term_days: 30 },
      { region_id: wire.region_id, count: 2, term_days: 1 },
    ])
    expect(created.termDays).toBe(30)
    expect(bulk.reservations.map((item) => item.termDays)).toEqual([30, 30])
  })

  // null is refused, as for periods (AGENTS.md "TypeScript null in options");
  // Python's term_days=None omits the option.
  it.each([0, -1, 2, 7, 31, 2 ** 31, 1.5, '30', true, null])('refuses termDays %j before any request', async (termDays) => {
    const http = axios.create({ adapter: async () => { throw new Error('no request expected') } })
    const service = new ReservationsService(INTERNAL, http)
    // SAFETY: values outside the type reach the runtime check, as from untyped callers.
    const invalid = termDays as unknown as 1 | 30
    for (const call of [
      () => service.create({ region: wire.region_id, termDays: invalid }),
      () => service.createBulk({ region: wire.region_id, count: 2, termDays: invalid }),
    ]) {
      await expect(call()).rejects.toMatchObject({ name: 'BadRequestError', message: 'termDays must be 1 or 30', statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    }
  })

  it.each([['not an integer', '30'], ['outside int32', 2 ** 31]])('refuses a term_days that is %s as a malformed response', async (_name, value) => {
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {}, data: { ...wire, term_days: value },
    }) })
    const error = await new ReservationsService(INTERNAL, http).get(wire.id).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(BadRequestError)
    expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining('term_days') })
  })
})

// The contract's date-time fields are RFC 3339 timestamps; a date, or one
// without an offset, is refused naming the field (as in Python).
describe.each([
  'created_at', 'activated_at', 'pending_mac_started_at', 'period_started_at', 'period_end', 'reissued_at', 'ended_at',
])('a reservation %s', (field) => {
  it.each(['nope', '2026-10-20', '2026-10-20T00:00:00'])('that is %j is refused', async (stamp) => {
    const http = axios.create({ adapter: async (config) => ({
      config, status: 200, statusText: 'OK', headers: {}, data: { ...wire, [field]: stamp },
    }) })
    await expect(new ReservationsService(INTERNAL, http).get(wire.id)).rejects.toMatchObject({
      statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining(`has a ${field} that is not an RFC 3339 timestamp`),
    })
  })
})
