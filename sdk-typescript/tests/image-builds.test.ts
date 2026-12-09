/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Image build history: images.listBuilds() / iterBuilds() and an image's
// lastBuild. The Python twin is tests/test_image_builds.py; Go's is
// image_builds_test.go.

import axios, { AxiosHeaders } from 'axios'
import { Image } from '../src/v2/Image.js'
import { ImagesService } from '../src/v2/Images.js'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'
import type * as api from '../src/v2/gen/api-types.js'
import type { ImageModel } from '../src/v2/imageModel.js'
import { INTERNAL } from '../src/v2/internal.js'
import type { ImageBuild } from '../src/v2/types.js'
import { imageWire } from './artifactFixtures.js'

function buildWire(overrides: Record<string, unknown> = {}): api.ImageBuild {
  return {
    id: '6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13', image_id: 'img_1', status: 'failed', cause: 'build_command',
    charge_status: 'sent', billable: true, cpu: 2, memory_mib: 4096, region_id: 'region-a',
    started_at: '2026-01-01T00:00:00Z', ended_at: '2026-01-01T00:03:12Z', duration_seconds: 192,
    error: 'RUN make exited with code 2', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:03:12Z',
    ...overrides,
  } as api.ImageBuild
}

function runningWire(overrides: Record<string, unknown> = {}): api.ImageBuild {
  return buildWire({ status: 'running', cause: null, error: null, ended_at: null, billable: null, charge_status: 'pending', ...overrides })
}

const EXPECTED_FAILED: ImageBuild = {
  id: '6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13', imageId: 'img_1', status: 'failed', rawStatus: 'failed', cpu: 2,
  memoryMib: 4096, region: 'region-a', startedAt: '2026-01-01T00:00:00Z', durationSeconds: 192,
  chargeStatus: 'sent', rawChargeStatus: 'sent', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:03:12Z',
  cause: 'build_command', rawCause: 'build_command', error: 'RUN make exited with code 2',
  endedAt: '2026-01-01T00:03:12Z', billable: true,
}

interface Seen { readonly path?: string; readonly params: unknown }

function fakeApi(...pages: unknown[]) {
  const seen: Seen[] = []
  const http = axios.create({ baseURL: 'https://api.example', adapter: async (config) => {
    seen.push({ path: config.url, params: config.params })
    return { data: pages.shift(), status: 200, statusText: 'OK', headers: new AxiosHeaders(), config }
  } })
  return { images: new ImagesService(INTERNAL, http), seen }
}

it('lists one page of an image\'s builds by name, newest first', async () => {
  // Given a page with a running and a failed build.
  const { images, seen } = fakeApi({ image_builds: [runningWire({ id: 'b2' }), buildWire()], next_cursor: 'c2' })
  // When listing by the image's name.
  const page = await images.listBuilds('my image', { cursor: 'c1', limit: 2 })
  // Then one GET of the builds route, mapped to SDK models.
  expect(seen).toEqual([{ path: '/images/my%20image/builds', params: { cursor: 'c1', limit: 2 } }])
  expect(page.nextCursor).toBe('c2')
  expect(page.items[1]).toEqual(EXPECTED_FAILED)
  expect(page.items[0]).toMatchObject({ id: 'b2', status: 'running', chargeStatus: 'pending' })
  for (const key of ['cause', 'rawCause', 'error', 'endedAt', 'billable'] as const) expect(page.items[0][key]).toBeUndefined()
  expect(Object.isFrozen(page)).toBe(true)
  expect(Object.isFrozen(page.items)).toBe(true)
  expect(Object.isFrozen(page.items[0])).toBe(true)
  expect(page.items[0]).not.toHaveProperty('image_id')
})

it('reads an image without builds as an empty last page', async () => {
  const { images, seen } = fakeApi({ image_builds: [] })
  const page = await images.listBuilds('img_1')
  expect(page.items).toEqual([])
  expect(page.nextCursor).toBeUndefined()
  expect(seen[0]?.params).toEqual({})
})

it('iterates every build across pages', async () => {
  const { images, seen } = fakeApi(
    { image_builds: [buildWire({ id: 'b3' }), buildWire({ id: 'b2' })], next_cursor: 'c2' },
    { image_builds: [buildWire({ id: 'b1' })], next_cursor: null },
  )
  const ids: string[] = []
  for await (const build of images.iterBuilds('img_1', { limit: 2 })) ids.push(build.id)
  expect(ids).toEqual(['b3', 'b2', 'b1'])
  expect(seen.map((request) => request.params)).toEqual([{ limit: 2 }, { cursor: 'c2', limit: 2 }])
})

it.each([
  ['a later API\'s values', { status: 'queued', cause: 'quota', charge_status: 'refunded' }, ['unknown', 'queued', 'unknown', 'quota', 'unknown', 'refunded']],
  ['known values', { status: 'succeeded', cause: 'platform', charge_status: 'not_billable' }, ['succeeded', 'succeeded', 'platform', 'platform', 'not_billable', 'not_billable']],
])('closes the build vocabularies and keeps the wire value: %s', async (_label, changes, expected) => {
  const { images } = fakeApi({ image_builds: [buildWire(changes)] })
  const [build] = (await images.listBuilds('img_1')).items
  expect([build?.status, build?.rawStatus, build?.cause, build?.rawCause, build?.chargeStatus, build?.rawChargeStatus]).toEqual(expected)
})

it.each([
  ['no builds array', { next_cursor: null }, 'image_builds'],
  ['a build without an id', { image_builds: [buildWire({ id: null })] }, 'id'],
  ['a cpu that is not a number', { image_builds: [buildWire({ cpu: '2' })] }, 'cpu'],
  ['a memory_mib above int32', { image_builds: [buildWire({ memory_mib: 2 ** 31 })] }, 'memory_mib that is not a 32-bit integer'],
  ['a memory_mib below int32', { image_builds: [buildWire({ memory_mib: -(2 ** 31) - 1 })] }, 'memory_mib that is not a 32-bit integer'],
  ['a bad started_at', { image_builds: [buildWire({ started_at: 'yesterday' })] }, 'started_at'],
  ['no charge status', { image_builds: [buildWire({ charge_status: undefined })] }, 'charge_status'],
])('refuses a malformed build page (%s) with the malformed-response error', async (_label, payload, field) => {
  const { images } = fakeApi(payload)
  const error = await images.listBuilds('img_1').catch((caught: unknown) => caught)
  expect(error).toBeInstanceOf(BadRequestError)
  expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  expect((error as Error).message).toContain(field)
})

it.each([
  ['an empty image', '', {}, 'image'],
  ['a dot-dot image', '..', {}, 'image'],
  ['a cursor that is not a string', 'img_1', { cursor: 5 }, 'cursor must be a string'],
  ['a zero limit', 'img_1', { limit: 0 }, 'limit must be an integer from 1 to 200'],
  ['a limit above 200', 'img_1', { limit: 201 }, 'limit must be an integer from 1 to 200'],
  ['an unknown option', 'img_1', { timeout: 5 }, 'timeout'],
])('refuses %s before any request', async (_label, image, options, message) => {
  const { images, seen } = fakeApi()
  const error = await images.listBuilds(image, options as never).catch((caught: unknown) => caught)
  expect(error).toBeInstanceOf(BadRequestError)
  expect((error as Error).message).toContain(message)
  expect(seen).toEqual([])
})

it('reports an image\'s last build when it was built from a Dockerfile', () => {
  const image = new Image(INTERNAL, imageWire({ last_build: buildWire() } as Partial<api.ImageListItem>))
  expect(image.lastBuild).toEqual(EXPECTED_FAILED)
  expect(Object.isFrozen(image.lastBuild)).toBe(true)
  expect(image).not.toHaveProperty('last_build')
})

it('reports the last build through the SDK-owned image model', () => {
  const model: ImageModel = new Image(INTERNAL, imageWire({ last_build: buildWire() } as Partial<api.ImageListItem>))
  const lastBuild: ImageBuild | undefined = model.lastBuild
  expect(lastBuild).toEqual(EXPECTED_FAILED)
})

it.each([['null', { last_build: null }], ['absent', {}]])('has no last build when the API reports %s', (_label, changes) => {
  const image = new Image(INTERNAL, imageWire(changes as Partial<api.ImageListItem>))
  expect(image.lastBuild).toBeUndefined()
})

it('refuses an image whose last build is malformed, naming the field', () => {
  expect(() => new Image(INTERNAL, imageWire({ last_build: buildWire({ duration_seconds: 'long' }) } as Partial<api.ImageListItem>)))
    .toThrow(/last_build\.duration_seconds/)
})
