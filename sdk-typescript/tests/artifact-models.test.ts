/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Image, Snapshot } from '../src/v2/Image.js'
import { ImagesService } from '../src/v2/Images.js'
import { SnapshotsService } from '../src/v2/Snapshots.js'
import { artifactApi, imageWire, snapshotWire } from './artifactFixtures.js'
import { INTERNAL } from '../src/v2/internal'

it('maps image metadata and nested sources without exposing wire fields', async () => {
  // Given a typed response with open vocabularies and an extra server field.
  const wire = {
    ...imageWire({ class: 'future-class', retention: 'archival', origin: 'future-origin', status: 'future-status',
      bytes: 1024, layer_count: 7, disk_mib: 81920,
      source: { type: 'dockerfile', context_object: 'context-one', dockerfile: 'Dockerfile' } }),
    future_field: 'ignored',
  }
  const { http } = artifactApi(wire)
  // When reading the image through the service boundary.
  const image = await new ImagesService(INTERNAL, http).get('img-one')
  // Then the SDK exposes normalized camelCase fields and preserves open vocabularies.
  expect(image).toBeInstanceOf(Image)
  expect(image).toMatchObject({
    sandboxClass: 'future-class', retention: 'unknown', rawRetention: 'archival',
    origin: 'future-origin', status: 'future-status', bytes: 1024, layerCount: 7, diskMib: 81920,
    availableIn: ['region-a', 'region-b'], region: 'region-a',
    createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-02T00:00:00Z',
  })
  expect(image.source).toEqual({ type: 'dockerfile', dockerfile: 'Dockerfile' })
  expect(image.source).not.toHaveProperty('contextObject')
  for (const key of ['class', 'layer_count', 'cursor', 'future_field', 'rawSandboxClass']) {
    expect(image).not.toHaveProperty(key)
  }
})

it.each([
  ['no build', null],
  ['a known build', { status: 'failed', cause: 'platform', charge_status: 'not_billable', billable: false, ended_at: '2026-01-01T00:03:12Z', error: 'builder lost' }],
  // A status, cause or charge status a later API adds is no malformed response (as Python).
  ['later vocabularies', { status: 'queued', cause: 'quota', charge_status: 'refunded', billable: null, ended_at: null, error: null }],
])('maps an image whose last_build reports %s', async (_label, build) => {
  const lastBuild = build === null ? null : {
    id: '6f1c2d9e-8b3a-4f57-9c1e-2a7d5b4e0c13', image_id: 'img-one', cpu: 1, memory_mib: 4096, region_id: 'region-a',
    started_at: '2026-01-01T00:00:00Z', duration_seconds: 192,
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:03:12Z', ...build,
  }
  const { http } = artifactApi(imageWire({ last_build: lastBuild }))
  const image = await new ImagesService(INTERNAL, http).get('img-one')
  expect(image).toMatchObject({ id: 'img-one', status: 'ready' })
  expect(image).not.toHaveProperty('last_build')
  if (lastBuild === null) expect(image.lastBuild).toBeUndefined()
  else expect(image.lastBuild).toMatchObject({ rawStatus: lastBuild.status, rawChargeStatus: lastBuild.charge_status })
})

it.each([
  ['no base image', null],
  ['a base image', 'python:3.12-slim'],
])('maps an image whose base_image reports %s', async (_label, baseImage) => {
  const detail = await new ImagesService(INTERNAL, artifactApi(imageWire({ base_image: baseImage })).http).get('img-one')
  const page = await new ImagesService(INTERNAL, artifactApi({ images: [imageWire({ base_image: baseImage })], next_cursor: null }).http).list()
  for (const image of [detail, page.items[0]]) {
    expect(image).toMatchObject({ id: 'img-one', status: 'ready' })
    // Neither the wire spelling nor a camelCase field reaches the public model yet.
    expect(image).not.toHaveProperty('base_image')
    expect(image).not.toHaveProperty('baseImage')
  }
})

it('normalizes absent image metadata to undefined, name and disk size included', () => {
  // Given optional fields explicitly null on the wire.
  const wire = imageWire({ name: null, source: null, bytes: null, layer_count: null, error: null, expires_at: null, disk_mib: null })
  // When converting the response into an SDK model.
  const image = new Image(INTERNAL, wire)
  // Then absent optional values use undefined consistently.
  expect(image).toMatchObject({ name: undefined, diskMib: undefined, source: undefined, bytes: undefined,
    layerCount: undefined, error: undefined, expiresAt: undefined })
})

it('maps a source kind this release does not know to unknown, keeping the wire type', () => {
  // A later API's source kind is no malformed response (as Python).
  const image = new Image(INTERNAL, imageWire({ source: { type: 'oci_layout', uri: 'oci://example' } as never }))
  expect(image.source).toEqual({ type: 'unknown', rawType: 'oci_layout' })
  expect(Object.isFrozen(image.source)).toBe(true)
})

it.each([
  [{ type: 'registry' }, 'image source'],
  [{ type: 7 }, 'source.type'],
  [{ type: '' }, 'source.type'],
  [{ ref: 'alpine' }, 'source.type'],
])('refuses a malformed source %j', (source, field) => {
  // A known kind keeps every check; a type that is not a non-empty string is malformed.
  expect(() => new Image(INTERNAL, imageWire({ source: source as never }))).toThrow(expect.objectContaining({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining(field) }))
})

it.each(['linux', 'future-class'])('normalizes snapshot class %s and keeps the raw value', async (sandboxClass) => {
  // Given a snapshot with a known or future class and future kind.
  const { http } = artifactApi(snapshotWire({ class: sandboxClass, kind: 'future-kind', bytes: 2048,
    memory_bytes: 1024, sandbox_id: 'sbx-one' }))
  // When reading the snapshot through the service boundary.
  const snapshot = await new SnapshotsService(INTERNAL, http).get('snap-one')
  // Then enum fallbacks preserve raw values and sizes remain distinct.
  expect(snapshot).toBeInstanceOf(Snapshot)
  expect(snapshot).toMatchObject({ sandboxClass: sandboxClass === 'linux' ? 'linux' : 'unknown',
    rawSandboxClass: sandboxClass, kind: 'unknown', rawKind: 'future-kind',
    bytes: 2048, memoryBytes: 1024, sandboxId: 'sbx-one' })
  expect(snapshot).not.toHaveProperty('class')
})

it('normalizes absent snapshot sizes and source sandbox', () => {
  // Given a snapshot captured without size or source information.
  const wire = snapshotWire({ bytes: null, memory_bytes: null, sandbox_id: null, error: null })
  // When converting the response into an SDK model.
  const snapshot = new Snapshot(INTERNAL, wire)
  // Then optional values are absent, while the known kind remains usable.
  expect(snapshot).toMatchObject({ bytes: undefined, memoryBytes: undefined, sandboxId: undefined,
    error: undefined, kind: 'full', rawKind: 'full' })
})

it.each([
  { name: 'image', create: () => { const wire = imageWire(); return { wire, artifact: new Image(INTERNAL, wire) } } },
  { name: 'snapshot', create: () => { const wire = snapshotWire(); return { wire, artifact: new Snapshot(INTERNAL, wire) } } },
])('keeps $name availability independent of the response array', ({ create }) => {
  // Given an already-created artifact model.
  const { wire, artifact } = create()
  // When the transport's response array is subsequently changed.
  wire.region_ids?.push('region-c')
  // Then observed metadata remains the response-time snapshot.
  expect(artifact.availableIn).toEqual(['region-a', 'region-b'])
})
