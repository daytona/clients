/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import axios, { AxiosHeaders } from 'axios'
import type { AxiosInstance } from 'axios'
import { createRegion } from '../src/v2/clientCreateOptions.js'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'
import { ImageBuilder } from '../src/v2/Image.js'
import type { Image } from '../src/v2/Image.js'
import { resetImageRegionDeprecationWarningForTests } from '../src/v2/imageRegion.js'
import { ImagesService } from '../src/v2/Images.js'
import { INTERNAL } from '../src/v2/internal'
import { SnapshotsService } from '../src/v2/Snapshots.js'
import type { BuildImageOptions } from '../src/v2/types.js'
import { buildSandboxImage } from '../src/v2/clientCreate.js'
import { artifactApi, imageWire, snapshotWire } from './artifactFixtures.js'

const ABSENT = { region_id: undefined, region_ids: undefined }
// A null reads as an absent field, as in Python and Go.
const NULL = { region_id: null, region_ids: null } as unknown as typeof ABSENT

/** What a JSON response decodes to: an undefined field is not there at all. */
function decoded<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T
}

interface Sent { readonly path?: string; readonly body: Record<string, unknown>; readonly deprecated: unknown; readonly selector: unknown }

/** An API that reuses every build context and records what it is sent. */
function buildApi(): { readonly http: AxiosInstance; readonly images: ImagesService; readonly sent: Sent[] } {
  const sent: Sent[] = []
  const http = axios.create({ adapter: async (config) => {
    let data: unknown = decoded(imageWire({ id: 'img', ...ABSENT }))
    if (config.method === 'post') {
      const body = JSON.parse(String(config.data)) as Record<string, unknown>
      sent.push({ path: config.url, body, deprecated: config.headers.get('X-Daytona-Deprecated') ?? undefined, selector: config.headers.get('x-daytona-region') ?? undefined })
      data = config.url === '/build-contexts'
        ? { region_id: (body.builder_sandbox as { region_id: string } | undefined)?.region_id ?? 'default-region', id: 'ctx', state: 'ready', parts: [] }
        : { id: 'img', status: 'pending' }
    }
    return { data, status: 200, statusText: 'OK', headers: new AxiosHeaders(), config }
  } })
  return { http, images: new ImagesService(INTERNAL, http), sent }
}

const CALLS: Readonly<Record<string, (images: ImagesService, options: BuildImageOptions) => Promise<Image>>> = {
  pull: (images, options) => images.pull('alpine', options),
  build: (images, options) => images.build(ImageBuilder.fromRegistry('alpine').runCommands('true'), options),
  'build with local files': (images, options) => images.build(ImageBuilder.fromRegistry('alpine').addLocalFile(__filename, '/test.ts'), options),
  buildFromContext: (images, options) => images.buildFromContext(new TextEncoder().encode('archive bytes'), options),
  'buildFromContext with a directory': async (images, options) => {
    const directory = mkdtempSync(join(tmpdir(), 'image-region-'))
    writeFileSync(join(directory, 'Dockerfile'), 'FROM alpine')
    try { return await images.buildFromContext(directory, options) } finally { rmSync(directory, { recursive: true }) }
  },
}

let emit: jest.SpyInstance
beforeEach(() => {
  resetImageRegionDeprecationWarningForTests()
  emit = jest.spyOn(process, 'emitWarning').mockImplementation(() => undefined)
})
afterEach(() => jest.restoreAllMocks())

describe('image and snapshot regions', () => {
  it.each([['absent', ABSENT], ['null', NULL]])('reads details and lists whose regions are %s', async (_label, regions) => {
    // Given an API that no longer returns the region fields.
    const image = decoded(imageWire(regions)), snapshot = decoded(snapshotWire(regions))
    // When reading details and lists.
    const found = [
      await new ImagesService(INTERNAL, artifactApi(image).http).get('img-one'),
      await new SnapshotsService(INTERNAL, artifactApi(snapshot).http).get('snap-one'),
      ...(await new ImagesService(INTERNAL, artifactApi({ images: [image], next_cursor: null }).http).list()).items,
      ...(await new SnapshotsService(INTERNAL, artifactApi({ snapshots: [snapshot], next_cursor: null } as never).http).list()).items,
    ]
    // Then each keeps its properties, empty and frozen.
    expect(found.map((item) => item.id)).toEqual(['img-one', 'snap-one', 'img-one', 'snap-one'])
    for (const item of found) {
      expect(item.region).toBe('')
      expect(item.availableIn).toEqual([])
      expect(Object.isFrozen(item.availableIn)).toBe(true)
      // A create or a restore given the empty region sends none.
      expect(createRegion({ region: item.region })).toBeUndefined()
    }
  })
})

describe.each(Object.entries(CALLS))('the builder region of %s', (_name, call) => {
  function expectRegion(sent: readonly Sent[], region: string | undefined, deprecated: string): void {
    expect(sent[sent.length - 1]?.path).toBe('/images')
    for (const { path, body, deprecated: declared, selector } of sent) {
      // An uploaded build names the region its context was uploaded in.
      const expected = region ?? (path === '/images' && 'context_upload_id' in body ? 'default-region' : undefined)
      expect(body.builder_sandbox).toEqual(expected === undefined ? undefined : { region_id: expected })
      expect(body).not.toHaveProperty('region_id')
      // An image's region travels in the body only, never as create's header.
      expect(selector).toBeUndefined()
      // Only the submission says whether the deprecated option was used.
      expect(declared).toBe(path === '/images' ? deprecated : undefined)
    }
  }

  it('is selected by builderSandbox without a warning', async () => {
    const { images, sent } = buildApi()
    await call(images, { builderSandbox: { region: 'eu' } })
    expectRegion(sent, 'eu', 'none')
    expect(emit).not.toHaveBeenCalled()
  })

  it.each([[{ region: 'eu' }], [{ region: 'eu', builderSandbox: { region: 'eu' } }]])('is selected by the deprecated %j, which warns once per process', async (options) => {
    const { images, sent } = buildApi()
    await call(images, options)
    await call(images, options)
    expectRegion(sent, 'eu', 'image-region')
    expect(emit).toHaveBeenCalledTimes(1)
    expect(emit).toHaveBeenCalledWith(
      'The region option of images.build(), images.buildFromContext() and images.pull() is deprecated; use builderSandbox: { region: \'<region>\' }.',
      { type: 'DeprecationWarning', code: 'DAYTONA_IMAGE_REGION' },
    )
  })

  it.each<[unknown, RegExp]>([
    [{ region: 'us', builderSandbox: { region: 'eu' } }, /name different regions/],
    [{ region: 'local', builderSandbox: { region: 'eu' } }, /name different regions/],
    [{ region: 'us', builderSandbox: { region: '' } }, /name different regions/],
    [{ builderSandbox: { region: ' eu' } }, /^builderSandbox\.region must have no leading/],
    [{ builderSandbox: { region: 5 } }, /^builderSandbox\.region must be a string/],
    [{ builderSandbox: { regionId: 'eu' } }, /no option `regionId` \(did you mean `region`\?\); pass builderSandbox: \{ region: '<region>' \}$/],
    [{ builderSandbox: { region_id: 'eu', region: 'eu' } }, /no option `region_id` \(did you mean `region`\?\)/],
    [{ builderSandbox: { cpu: 2 } }, /^BuilderSandboxOptions has no option `cpu`$/],
    [{ builderSandbox: 'eu' }, /BuilderSandboxOptions/],
  ])('refuses %j before any request', async (options, message) => {
    const { images, sent } = buildApi()
    const error: unknown = await call(images, options as BuildImageOptions).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(BadRequestError)
    expect(error).toMatchObject({ code: 'BAD_REQUEST', source: 'SDK', message: expect.stringMatching(message) })
    expect(sent).toEqual([])
    expect(emit).not.toHaveBeenCalled()
  })

  it.each<BuildImageOptions>([{}, { builderSandbox: {} }, ...['', '   ', ' local ', ' LOCAL '].map((region) => ({ builderSandbox: { region } })), { builderSandbox: null as never }])('is not sent for %j', async (options) => {
    const { images, sent } = buildApi()
    await call(images, options)
    expectRegion(sent, undefined, 'none')
  })

  it.each(['', '   ', ' local ', ' LOCAL '])('is not sent for the deprecated default %j, whose use is still declared', async (region) => {
    const { images, sent } = buildApi()
    await call(images, { region })
    expectRegion(sent, undefined, 'image-region')
  })
})

describe('a build whose options change after the call', () => {
  let directory: string
  beforeEach(async () => {
    directory = await mkdtemp(join(tmpdir(), 'image-region-'))
    await writeFile(join(directory, 'Dockerfile'), 'FROM alpine')
    await writeFile(join(directory, 'context.tar'), 'archive bytes')
  })
  afterEach(() => rm(directory, { recursive: true, force: true }))

  const builds: Readonly<Record<string, (images: ImagesService, options: BuildImageOptions) => Promise<Image>>> = {
    'bytes': (images, options) => images.buildFromContext(new TextEncoder().encode('archive bytes'), options),
    'a tar path': (images, options) => images.buildFromContext(join(directory, 'context.tar'), options),
    'a directory': (images, options) => images.buildFromContext(directory, options),
    'a builder with local files': (images, options) => images.build(ImageBuilder.fromRegistry('alpine').addLocalFile(__filename, '/test.ts'), options),
  }
  it.each(Object.keys(builds).flatMap((context) => ['region', 'builderSandbox'].map((option) => [context, option] as const)))('keeps the first values for %s and %s', async (context, option) => {
    const { images, sent } = buildApi()
    // Given a build started with one options object.
    const target: { region?: string } = { region: 'eu' }
    const options = option === 'region' ? Object.assign(target, { name: 'first' }) : { name: 'first', builderSandbox: target }
    const building = builds[context]!(images, options)
    // When the caller reuses that object, nested ones included, for the next build.
    options.name = 'second'
    target.region = 'us'
    await building
    // Then the first build is declared and submitted with what it was given.
    expect(sent.map(({ path }) => path)).toEqual(['/build-contexts', '/images'])
    expect(sent.map(({ body }) => body.builder_sandbox)).toEqual([{ region_id: 'eu' }, { region_id: 'eu' }])
    expect(sent[1]?.deprecated).toBe(option === 'region' ? 'image-region' : 'none')
    expect(sent[1]?.body.name).toBe('first')
  })

  it.each(Object.keys(builds))('keeps options that are getters of a class for %s', async (context) => {
    class Options {
      get name(): string { return 'first' }
      get cpuArch(): 'arm64' { return 'arm64' }
      get builderSandbox(): { region: string } { return { region: 'eu' } }
    }
    const { images, sent } = buildApi()
    await builds[context]!(images, new Options())
    expect(sent.map(({ body }) => body.builder_sandbox)).toEqual([{ region_id: 'eu' }, { region_id: 'eu' }])
    expect(sent[1]?.body).toMatchObject({ name: 'first', cpu_arch: 'arm64' })
  })
})

it.each([
  ['a registry builder', ImageBuilder.fromRegistry('alpine')],
  ['a Dockerfile builder', ImageBuilder.fromDockerfile('FROM alpine')],
])('createFromBuild passes its region to %s without a warning', async (_label, builder) => {
  const { images, sent } = buildApi()
  const { image } = await buildSandboxImage(images, builder, { region: 'eu' })
  expect(image.id).toBe('img')
  expect(sent.map(({ body }) => body.builder_sandbox)).toEqual([{ region_id: 'eu' }])
  expect(sent[0]?.body).not.toHaveProperty('region_id')
  // The caller named a sandbox region, not the deprecated image option.
  expect(sent[0]?.deprecated).toBe('none')
  expect(emit).not.toHaveBeenCalled()
})
