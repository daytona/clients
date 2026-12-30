/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { FeatureNotEnabledError, ImageBuilder } from '../src/v2/index'
import type { ComputerUseResolution, CreateFromBuildOptions, CreateSandboxOptions, DesktopConfig, DesktopEnvironment } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { imageWire } from './artifactFixtures'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

const configs: readonly DesktopConfig[] = [
  {}, { environment: 'xfce' }, { environment: 'gnome' },
  { resolution: { width: 1024, height: 768 } },
  { environment: 'xfce', resolution: { width: 1280, height: 720 } },
  { environment: 'gnome', resolution: { width: 1920, height: 1080 } },
]

describe.each(['image', 'default'] as const)('desktop %s create', (source) => {
  it.each(configs)('sends %j unchanged when opted in', async (desktop) => {
    // Given an accepted create and caller-specified desktop configuration.
    const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
    const client = clientAt(api.url)
    try {
      // When the image/default create is submitted.
      await client.v2.create(source === 'image' ? 'img_base' : undefined, { desktop, waitSeconds: 0 })
      // Then defaults are server-owned, including the empty-object opt-in.
      const request = sentRequest(api, 1)
      expect([request.method, request.path]).toEqual(['POST', '/sandboxes'])
      expect(jsonBody(request)).toHaveProperty('desktop', desktop)
      if (source === 'default') expect(jsonBody(request)).not.toHaveProperty('image')
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('omits desktop when it was not requested', async () => {
    // Given no desktop option.
    const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
    const client = clientAt(api.url)
    try {
      // When creating an ordinary sandbox.
      await client.v2.create(source === 'image' ? 'img_base' : undefined, { waitSeconds: 0 })
      // Then no desktop opt-in reaches the server.
      expect(jsonBody(sentRequest(api, 1))).not.toHaveProperty('desktop')
    } finally {
      await client.close()
      await api.close()
    }
  })
})

it('delegates desktop unchanged when creating from a built image', async () => {
  // Given a ready build followed by an accepted sandbox create.
  const desktop = { environment: 'gnome', resolution: { width: 1920, height: 1080 } } satisfies DesktopConfig
  const api = await startFakeApi([
    { status: 202, body: { id: 'img_built' } },
    { status: 200, body: imageWire({ id: 'img_built', status: 'ready' }) },
    { status: 202, body: { id: 'sandbox', status: 'running' } },
  ])
  const client = clientAt(api.url)
  try {
    // When the builder delegates to the image create path.
    await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), { desktop, waitSeconds: 0 })
    // Then only the sandbox request carries desktop.
    expect(jsonBody(sentRequest(api, 3, 0))).not.toHaveProperty('desktop')
    const request = sentRequest(api, 3, 2)
    expect([request.method, request.path]).toEqual(['POST', '/sandboxes'])
    expect(jsonBody(request)).toMatchObject({ image: 'img_built', desktop })
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([
  { desktop: { enviroment: 'xfce' } },
  { desktop: { resolution: { width: 1280, height: 720, depth: 24 } } },
  { desktop: 'xfce' },
  { desktop: [] },
  { desktop: { environment: 1 } },
  { desktop: { resolution: [1280, 720] } },
  { desktop: { resolution: { width: '1280', height: 720 } } },
  { desktop: { resolution: { width: 1280, height: 720.5 } } },
  { desktop: { resolution: { width: 1280, height: true } } },
  { desktop: { resolution: { width: 1280 } } },
  { desktop: { resolution: { width: 1280, height: null } } },
  { desktop: { environment: '\ud800' } },
  { desktop: { environment: '' } },
  { desktop: { environment: ' \t' } },
  { desktop: { resolution: { width: -1, height: 720 } } },
  { desktop: { resolution: { width: 1280, height: 2147483648 } } },
])('refuses a malformed desktop before a build: %j', async (options) => {
  // Given a plain-JavaScript options object with unknown keys or wrong types.
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  try {
    // When validating the public input boundary, before any build or create.
    const pending = client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), Object.assign<CreateSandboxOptions, object>({}, options))
    // Then it is refused without I/O.
    await expect(pending).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
    expect(api.requests).toEqual([])
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([
  [null, undefined],
  [{ environment: null }, {}],
  [{ resolution: null }, {}],
  [{ environment: null, resolution: { width: 1920, height: 1080 } }, { resolution: { width: 1920, height: 1080 } }],
])('omits null in %j, as Python omits None', async (desktop, sent) => {
  // Given a desktop whose null members mean "omitted".
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  const options: CreateSandboxOptions = { waitSeconds: 0 }
  Reflect.set(options, 'desktop', desktop)
  try {
    // When creating.
    await client.v2.create(options)
    // Then the nulls are not sent.
    const body = jsonBody(sentRequest(api, 1))
    if (sent === undefined) expect(body).not.toHaveProperty('desktop')
    else expect(body).toHaveProperty('desktop', sent)
  } finally {
    await client.close()
    await api.close()
  }
})

it('reads each desktop member once, so what is checked is what is sent', async () => {
  // Given a desktop whose environment getter answers differently on each read.
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  let reads = 0
  const desktop = Object.defineProperty({}, 'environment', {
    enumerable: true, get: () => (++reads === 1 ? 'gnome' : 42),
  }) as DesktopConfig
  try {
    // When creating.
    await client.v2.create({ desktop, waitSeconds: 0 })
    // Then the one value read is the one sent.
    expect(reads).toBe(1)
    expect(jsonBody(sentRequest(api, 1))).toHaveProperty('desktop', { environment: 'gnome' })
  } finally {
    await client.close()
    await api.close()
  }
})

it('reads each desktop member once on createFromBuild, so what is checked before the build is what is sent', async () => {
  // Given a desktop whose environment getter answers differently on each read.
  const api = await startFakeApi([
    { status: 202, body: { id: 'img_built' } },
    { status: 200, body: imageWire({ id: 'img_built', status: 'ready' }) },
    { status: 202, body: { id: 'sandbox', status: 'running' } },
  ])
  const client = clientAt(api.url)
  let reads = 0
  const desktop = Object.defineProperty({}, 'environment', {
    enumerable: true, get: () => (++reads === 1 ? 'gnome' : 42),
  }) as DesktopConfig
  try {
    // When building and creating.
    await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), { desktop, waitSeconds: 0 })
    // Then the value checked before the build is the one the create sends.
    expect(reads).toBe(1)
    expect(jsonBody(sentRequest(api, 3, 2))).toHaveProperty('desktop', { environment: 'gnome' })
  } finally {
    await client.close()
    await api.close()
  }
})

it('sends an environment the SDK does not list as given on createFromBuild', async () => {
  // Given a ready build and an environment outside the public type.
  const api = await startFakeApi([
    { status: 202, body: { id: 'img_built' } },
    { status: 200, body: imageWire({ id: 'img_built', status: 'ready' }) },
    { status: 202, body: { id: 'sandbox', status: 'running' } },
  ])
  const client = clientAt(api.url)
  const options: CreateFromBuildOptions = { waitSeconds: 0 }
  Reflect.set(options, 'desktop', { environment: 'kde' })
  try {
    // When building and creating.
    await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), options)
    // Then the server, not the SDK, decides whether it is supported.
    expect(jsonBody(sentRequest(api, 3, 2))).toHaveProperty('desktop', { environment: 'kde' })
  } finally {
    await client.close()
    await api.close()
  }
})

it('reads the desktop option once on create, so what is checked is what is sent', async () => {
  // Given options whose desktop getter answers differently on each read.
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  let reads = 0
  const options = Object.defineProperty({ waitSeconds: 0 }, 'desktop', {
    enumerable: true, get: () => (++reads === 1 ? { environment: 'gnome' } : undefined),
  }) as CreateSandboxOptions
  try {
    // When creating.
    await client.v2.create(options)
    // Then the first value read is the one sent.
    expect(reads).toBe(1)
    expect(jsonBody(sentRequest(api, 1))).toHaveProperty('desktop', { environment: 'gnome' })
  } finally {
    await client.close()
    await api.close()
  }
})

it('reads the desktop option once on create when another option is null', async () => {
  // Given options with a null name beside a desktop getter that answers differently on each read.
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  let reads = 0
  const options = Object.defineProperty({ waitSeconds: 0, name: null as string | null }, 'desktop', {
    enumerable: true, get: () => (++reads === 1 ? { environment: 'gnome' } : undefined),
  }) as CreateSandboxOptions
  try {
    // When creating.
    await client.v2.create(options)
    // Then the desktop is read once and that value is sent.
    expect(reads).toBe(1)
    expect(jsonBody(sentRequest(api, 1))).toHaveProperty('desktop', { environment: 'gnome' })
  } finally {
    await client.close()
    await api.close()
  }
})

it('takes a computer-use resolution as the desktop resolution', async () => {
  // Given a resolution typed with the computer-use vocabulary.
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  const resolution: ComputerUseResolution = { width: 1920, height: 1080 }
  try {
    // When creating with it.
    await client.v2.create({ desktop: { resolution }, waitSeconds: 0 })
    // Then it is sent as the desktop resolution.
    expect(jsonBody(sentRequest(api, 1))).toHaveProperty('desktop', { resolution: { width: 1920, height: 1080 } })
  } finally {
    await client.close()
    await api.close()
  }
})

it('types null members as omitted, as Python types None', async () => {
  // Given a desktop whose members are null, typed under strict mode.
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  const desktop: DesktopConfig = { environment: null, resolution: null }
  try {
    // When creating.
    await client.v2.create({ desktop, waitSeconds: 0 })
    // Then both are omitted.
    expect(jsonBody(sentRequest(api, 1))).toHaveProperty('desktop', {})
  } finally {
    await client.close()
    await api.close()
  }
})

it('surfaces a disabled desktop as FeatureNotEnabledError', async () => {
  // Given a deployment where desktop creates are not enabled.
  const api = await startFakeApi([{
    status: 403,
    body: { code: 'FEATURE_NOT_ENABLED', source: 'DAYTONA_API', message: "feature 'desktop' is not enabled for this organization", feature: 'desktop' },
  }])
  const client = clientAt(api.url)
  try {
    // When a desktop create is sent.
    const pending = client.v2.create({ desktop: {}, waitSeconds: 0 })
    // Then the refusal names the feature.
    await expect(pending).rejects.toBeInstanceOf(FeatureNotEnabledError)
    await expect(pending).rejects.toMatchObject({
      statusCode: 403, code: 'FEATURE_NOT_ENABLED', feature: 'desktop',
      message: "feature 'desktop' is not enabled for this organization",
    })
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([{}, { resolution: { width: 1600, height: 900 } }])('sends the macOS desktop %j without Linux settings', async (desktop) => {
  const api = await startFakeApi([{ status: 202, body: { id: 'sandbox', status: 'running' } }])
  const client = clientAt(api.url)
  try {
    await client.v2.createMacos('base-macos', { desktop, waitSeconds: 0 })
    const request = sentRequest(api, 1)
    expect(request.path).toBe('/sandboxes/macos')
    expect(jsonBody(request)).toHaveProperty('desktop', desktop)
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([
  { environment: 'xfce' },
  { resolution: { width: 1600 } },
  { resolution: { width: 0, height: 900 } },
])('refuses an invalid macOS desktop before create: %j', async (desktop) => {
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  try {
    const options = Object.assign<{ waitSeconds: number }, object>({ waitSeconds: 0 }, { desktop })
    await expect(client.v2.createMacos('base-macos', options)).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
    expect(api.requests).toEqual([])
  } finally {
    await client.close()
    await api.close()
  }
})

it.each(['snapshot', 'fork'] as const)('refuses desktop on %s through its option-key check', async (source) => {
  // Given a desktop option supplied to a route that does not support it.
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  const options = { desktop: {}, waitSeconds: 0 }
  try {
    // When validating unsupported create/fork options.
    const pending = source === 'snapshot' ? client.v2.createFromSnapshot('snap_base', options)
      : createSandbox('sandbox').fork(options)
    // Then the option cannot be silently dropped.
    await expect(pending).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining('desktop') })
    expect(api.requests).toEqual([])
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([
  { environment: 'invalid' },
  { resolution: { width: 800, height: 600 } },
])('leaves desktop value validation to the server for %j', async (desktop) => {
  // Given a plain-JavaScript value outside the typed supported configurations.
  const api = await startFakeApi([{ status: 400, body: { code: 'BAD_REQUEST', message: 'invalid desktop' } }])
  const client = clientAt(api.url)
  const options: CreateSandboxOptions = { waitSeconds: 0 }
  Reflect.set(options, 'desktop', desktop)
  try {
    // When the request reaches server-owned value validation.
    const pending = client.v2.create(options)
    // Then the server error is surfaced and the supplied value was not rewritten.
    await expect(pending).rejects.toMatchObject({ code: 'BAD_REQUEST', statusCode: 400 })
    expect(jsonBody(sentRequest(api, 1))).toHaveProperty('desktop', desktop)
  } finally {
    await client.close()
    await api.close()
  }
})

it('types the environment as the contract\'s values, with unknown only on read', () => {
  // Given the public types.
  const known: readonly DesktopEnvironment[] = ['xfce', 'gnome', 'unknown']
  // @ts-expect-error a create cannot ask for an unknown environment
  const refused: DesktopConfig = { environment: 'unknown' }
  // Then reads may report unknown, creates may not ask for it.
  expect(known).toHaveLength(3)
  expect(refused.environment).toBe('unknown')
})
