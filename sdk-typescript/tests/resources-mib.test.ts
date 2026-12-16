/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ImageBuilder } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { sentRequest, startFakeApi } from './networkPolicyTestServer'
import { linuxCreateRequest, gpuCreateRequest, macosCreateRequest } from '../src/v2/clientCreateRequests'
import { resetResourcesDeprecationWarningForTests } from '../src/v2/resourceSizing'
import { imageWire } from './artifactFixtures'

const LINUX_MIB = { memoryMib: 1537, memoryMaxMib: 3073, diskMib: 81921, diskMaxMib: 163841 }
const LINUX_WIRE = { memory_mib: 1537, memory_max_mib: 3073, disk_mib: 81921, disk_max_mib: 163841 }
const AXES = ['memory', 'memoryMax', 'disk', 'diskMax'] as const

describe('MiB create resources', () => {
  it.each(['linux', 'gpu', 'macos', 'build'] as const)('sends exact MiB on the %s create path', async (route) => {
    // Given an API accepting a create (and, for build, a ready image).
    const api = await startFakeApi([
      ...(route === 'build' ? [
        { status: 202, body: { id: 'img_ready' } },
        { status: 200, body: imageWire({ id: 'img_ready', status: 'ready' }) },
      ] : []),
      { status: 200, body: { id: 'sbx', status: 'running' } },
    ])
    const client = clientAt(api.url)
    const options = { waitSeconds: 0, resources: LINUX_MIB }
    try {
      // When creating through the public method.
      switch (route) {
        case 'linux': await client.v2.create('img', options); break
        case 'gpu': await client.v2.createGpu('img', options); break
        case 'macos': await client.v2.createMacos('img', { waitSeconds: 0, resources: { memoryMib: 4097, diskMib: 81921 } }); break
        case 'build': await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), options); break
        default: route satisfies never
      }
      // Then the wire values are unchanged, including non-GiB-aligned sizes.
      const request = sentRequest(api, route === 'build' ? 3 : 1, route === 'build' ? 2 : 0)
      expect(JSON.parse(request.body)).toMatchObject(route === 'macos' ? { memory_mib: 4097, disk_mib: 81921 } : LINUX_WIRE)
      // And no deprecated input is reported.
      expect(request.headers['x-daytona-deprecated']).toBeUndefined()
    } finally {
      await client.close()
      await api.close()
    }
  })

  describe.each(AXES)('%sMib', (axis) => {
    it.each([0, -1, 1.5, true, '1024', NaN, Infinity, 2147483648, Number.MAX_SAFE_INTEGER + 1])('refuses %s before a request can be prepared', (value) => {
      // Given a plain-JS caller supplying an invalid MiB field.
      const resources = { [`${axis}Mib`]: value }
      // When preparing a Linux request.
      const create = () => linuxCreateRequest({ resources }, undefined)
      // Then the error names the caller's field and has the SDK error shape.
      expect(create).toThrow(expect.objectContaining({
        statusCode: 400, code: 'BAD_REQUEST', source: 'SDK',
        message: `resources.${axis}Mib must be an integer number of MiB between 1 and 2147483647`,
      }))
    })

    it.each([1, 2147483647])('accepts boundary %d unchanged', (value) => {
      // Given a valid MiB endpoint for this axis.
      const resources = { [`${axis}Mib`]: value }
      // When preparing a request.
      const request = linuxCreateRequest({ resources }, undefined)
      // Then the exact integer survives.
      const wireKey = { memory: 'memory_mib', memoryMax: 'memory_max_mib', disk: 'disk_mib', diskMax: 'disk_max_mib' }[axis]
      expect(request.body).toHaveProperty(wireKey, value)
    })

    it('accepts matching GiB and MiB values', () => {
      // Given matching units, including a fractional GiB.
      const resources = { [axis]: 1537 / 1024, [`${axis}Mib`]: 1537 }
      // When preparing a create.
      const request = linuxCreateRequest({ resources }, undefined)
      // Then sizing is the same as a MiB-only create.
      expect(request.body).toEqual(linuxCreateRequest({ resources: { [`${axis}Mib`]: 1537 } }, undefined).body)
    })

    it('refuses disagreeing units', () => {
      // Given two different sizes for one axis.
      const resources = { [axis]: 2, [`${axis}Mib`]: 1537 }
      // When preparing a create.
      const create = () => linuxCreateRequest({ resources }, undefined)
      // Then both names and the preferred field are reported.
      expect(create).toThrow(`resources.${axis} and resources.${axis}Mib disagree; set only resources.${axis}Mib`)
    })

    it('validates the legacy GiB value even when MiB is valid', () => {
      // Given invalid GiB plus valid MiB.
      const resources = { [axis]: 1.0001, [`${axis}Mib`]: 1024 }
      // When preparing a create.
      const create = () => linuxCreateRequest({ resources }, undefined)
      // Then the original GiB error still wins.
      expect(create).toThrow(`resources.${axis} must be a GiB value that converts to a whole number of MiB`)
    })
  })

  it('allows independent units per axis', () => {
    // Given MiB memory and legacy GiB disk.
    const resources = { memoryMib: 513, disk: 1.5 }
    // When preparing a GPU request.
    const request = gpuCreateRequest('img', { resources })
    // Then each axis uses its own unit.
    expect(request.body).toMatchObject({ memory_mib: 513, disk_mib: 1536 })
  })

  it.each(['linux', 'gpu', 'macos', 'build'] as const)('rejects invalid MiB before any %s request, including a build', async (route) => {
    // Given an API with no expected traffic.
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    const options = { resources: { memoryMib: 0 } }
    try {
      // When submitting an invalid size.
      const create = () => {
        switch (route) {
          case 'linux': return client.v2.create(options)
          case 'gpu': return client.v2.createGpu('img', options)
          case 'macos': return client.v2.createMacos('img', options)
          case 'build': return client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), options)
          default: return route satisfies never
        }
      }
      // Then no request (or billed build) occurs.
      await expect(create()).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
      expect(api.requests).toEqual([])
    } finally {
      await client.close()
      await api.close()
    }
  })

  describe.each([['memory', 4096], ['disk', 81920]] as const)('macOS %sMib', (axis, floor) => {
    it.each([0, -1, true, '81920', 81920.5, NaN, Infinity, 2147483648])('refuses invalid %s', (value) => {
      // Given an invalid plain-JS MiB size.
      const resources = { [`${axis}Mib`]: value }
      // When preparing a macOS create.
      const create = () => macosCreateRequest('img', { resources })
      // Then the field and macOS bounds are reported.
      expect(create).toThrow(`resources.${axis}Mib must be an integer number of MiB between ${floor} and 2147483647`)
    })

    it('refuses one MiB below the floor', () => {
      // Given a size below the platform minimum.
      const resources = { [`${axis}Mib`]: floor - 1 }
      // When preparing a macOS create.
      const create = () => macosCreateRequest('img', { resources })
      // Then it cannot reach the server.
      expect(create).toThrow(`resources.${axis}Mib must be an integer number of MiB between ${floor} and 2147483647`)
    })

    it.each(['floor', 'max'] as const)('accepts the %s boundary', (bound) => {
      // Given an endpoint of the supported range.
      const value = bound === 'floor' ? floor : 2147483647
      // When preparing a macOS create.
      const request = macosCreateRequest('img', { resources: { [`${axis}Mib`]: value } })
      // Then no rounding or conversion occurs.
      expect(request.body).toHaveProperty(`${axis}_mib`, value)
    })

    it('accepts agreeing units', () => {
      // Given matching sizes above the floor.
      const resources = { [axis]: (floor + 1) / 1024, [`${axis}Mib`]: floor + 1 }
      // When preparing a macOS create.
      const request = macosCreateRequest('img', { resources })
      // Then the exact MiB size is used.
      expect(request.body).toHaveProperty(`${axis}_mib`, floor + 1)
    })

    it('refuses disagreeing units', () => {
      // Given different sizes above the floor.
      const resources = { [axis]: floor / 1024, [`${axis}Mib`]: floor + 1 }
      // When preparing a macOS create.
      const create = () => macosCreateRequest('img', { resources })
      // Then both names are reported.
      expect(create).toThrow(`resources.${axis} and resources.${axis}Mib disagree; set only resources.${axis}Mib`)
    })
  })
})

describe('GiB use reported to the API', () => {
  beforeEach(() => jest.spyOn(process, 'emitWarning').mockImplementation(() => undefined))
  afterEach(() => jest.restoreAllMocks())

  it.each(['linux', 'gpu', 'macos', 'build'] as const)('names a GiB-only size in X-Daytona-Deprecated on the %s create path', async (route) => {
    // Given an API accepting a create (and, for build, a ready image).
    const api = await startFakeApi([
      ...(route === 'build' ? [
        { status: 202, body: { id: 'img_ready' } },
        { status: 200, body: imageWire({ id: 'img_ready', status: 'ready' }) },
      ] : []),
      { status: 200, body: { id: 'sbx', status: 'running' } },
    ])
    const client = clientAt(api.url)
    const options = { waitSeconds: 0, resources: { memoryMib: 2048, disk: 10 } }
    try {
      // When one axis is sized in GiB alone.
      switch (route) {
        case 'linux': await client.v2.create('img', options); break
        case 'gpu': await client.v2.createGpu('img', options); break
        case 'macos': await client.v2.createMacos('img', { waitSeconds: 0, resources: { memoryMib: 4096, disk: 80 } }); break
        case 'build': await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), options); break
        default: route satisfies never
      }
      // Then the create names the deprecated input for the API to count.
      const request = sentRequest(api, route === 'build' ? 3 : 1, route === 'build' ? 2 : 0)
      expect(request.headers['x-daytona-deprecated']).toBe('resources-gib')
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(AXES)('does not report %s given in both units', (axis) => {
    // Given a GiB size with its MiB twin, as a size read back from a sandbox carries.
    const resources = { [axis]: 2, [`${axis}Mib`]: 2048 }
    // When preparing the create.
    const request = linuxCreateRequest({ resources }, undefined)
    // Then nothing deprecated is reported: the code keeps working once GiB is removed.
    expect(request.metadata.deprecated).toBeUndefined()
  })
})

describe('GiB create deprecation', () => {
  beforeEach(() => resetResourcesDeprecationWarningForTests())
  afterEach(() => jest.restoreAllMocks())

  it.each(['linux', 'macos'] as const)('warns only once per process when %s uses GiB', (route) => {
    // Given a fresh warning latch and a caller using GiB.
    const emit = jest.spyOn(process, 'emitWarning').mockImplementation(() => undefined)
    // When preparing legacy creates across both platforms.
    if (route === 'macos') macosCreateRequest('img', { resources: { memory: 4 } })
    linuxCreateRequest({ resources: { memory: 1, diskMax: 2 } }, undefined)
    macosCreateRequest('img', { resources: { disk: 80 } })
    // Then only the first emits, with its platform's names.
    expect(emit).toHaveBeenCalledTimes(1)
    expect(emit).toHaveBeenCalledWith(
      route === 'macos'
        ? 'MacosResources memory and disk are GiB and deprecated; use memoryMib and diskMib (MiB). The GiB fields are removed in 3.0.'
        : 'Resources memory, memoryMax, disk and diskMax are GiB and deprecated; use memoryMib, memoryMaxMib, diskMib and diskMaxMib (MiB). The GiB fields are removed in 3.0.',
      { type: 'DeprecationWarning', code: 'DAYTONA_RESOURCES_GIB' },
    )
  })

  it('keeps MiB-only creates warning-free', () => {
    // Given a fresh latch.
    const emit = jest.spyOn(process, 'emitWarning').mockImplementation(() => undefined)
    // When creating using only the new fields.
    linuxCreateRequest({ resources: LINUX_MIB }, undefined)
    gpuCreateRequest('img', { resources: LINUX_MIB })
    macosCreateRequest('img', { resources: { memoryMib: 4096, diskMib: 81920 } })
    // Then there is no deprecation.
    expect(emit).not.toHaveBeenCalled()
  })

  it('supports runtimes without emitWarning', () => {
    // Given a runtime where the optional warning API is absent.
    const emit = process.emitWarning
    Object.defineProperty(process, 'emitWarning', { value: undefined, configurable: true, writable: true })
    try {
      // When a legacy caller creates a sandbox.
      const create = () => linuxCreateRequest({ resources: { memory: 1 } }, undefined)
      // Then deprecation never makes the create fail.
      expect(create).not.toThrow()
    } finally {
      Object.defineProperty(process, 'emitWarning', { value: emit, configurable: true, writable: true })
    }
  })
})
