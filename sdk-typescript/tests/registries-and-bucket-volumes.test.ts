/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Bucket volumes and the registries service, shared with the Python SDK's
// tests/test_registries_and_bucket_volumes.py and Go's registry_test.go /
// volume_bucket_test.go.

import axios, { AxiosError } from 'axios'
import type { InternalAxiosRequestConfig } from 'axios'
import { createHttpClient } from '../src/v2/http.js'
import { RegistriesService } from '../src/v2/Registries.js'
import { VolumesService } from '../src/v2/Volume.js'
import type { BucketOptions, CreateVolumeOptions } from '../src/v2/Volume.js'
import { INTERNAL } from '../src/v2/internal'
import { Daytona } from '../src/Daytona'

const TIME = '2026-01-01T00:00:00Z'
const volumeWire = { id: 'vol_1', name: 'data', type: 'bucket', status: 'ready', created_at: TIME, updated_at: TIME, options: { bucket: { name: 'corp-data' } } }
const registryWire = { host: 'ghcr.io', kind: 'ghcr', username: 'octo', description: 'kept', created_at: TIME, updated_at: TIME, password: 'never-mapped' }

interface Seen { method?: string; url?: string; params?: unknown; body: unknown }

function recordingHttp(respond: (config: InternalAxiosRequestConfig) => unknown): { http: ReturnType<typeof createHttpClient>; seen: Seen[] } {
  const seen: Seen[] = []
  const http = createHttpClient('http://api.invalid', 'key')
  http.defaults.adapter = async (config) => {
    seen.push({ method: config.method?.toUpperCase(), url: config.url, params: config.params, body: config.data === undefined ? undefined : JSON.parse(config.data as string) })
    const data = respond(config)
    if (data === 404) {
      const response = { config, status: 404, statusText: 'Not Found', headers: { 'content-type': 'application/json' }, data: { code: 'NOT_FOUND', message: 'not found' } }
      throw new AxiosError('Request failed with status code 404', AxiosError.ERR_BAD_REQUEST, config, undefined, response)
    }
    if (data === 403) {
      const response = { config, status: 403, statusText: 'Forbidden', headers: { 'content-type': 'application/json' }, data: { code: 'FORBIDDEN', message: 'forbidden' } }
      throw new AxiosError('Request failed with status code 403', AxiosError.ERR_BAD_REQUEST, config, undefined, response)
    }
    return { config, status: 200, statusText: 'OK', headers: { 'content-type': 'application/json' }, data }
  }
  return { http, seen }
}

describe('volumes.create with bucket options', () => {
  it.each([
    ['secret names, type inferred', { accessKeySecret: 'AWS_KEY', secretKeySecret: 'AWS_SECRET' }, undefined,
      { name: 'corp-data', credentials: { access_key_secret: 'AWS_KEY', secret_key_secret: 'AWS_SECRET' } }],
    ['role ARN, every field', { endpoint: 'https://s3.example.com', region: 'eu-west-1', prefix: 'team/', pathStyle: true, roleArn: 'arn:aws:iam::123456789012:role/daytona-bucket' }, 'bucket',
      { name: 'corp-data', endpoint: 'https://s3.example.com', region: 'eu-west-1', prefix: 'team/', path_style: true, credentials: { role_arn: 'arn:aws:iam::123456789012:role/daytona-bucket' } }],
  ] as const)('sends the bucket: %s', async (_name, fields, type, wire) => {
    // Given
    const { http, seen } = recordingHttp(() => volumeWire)
    // When
    const volume = await new VolumesService(INTERNAL, http).create({ name: 'data', type, bucket: { name: 'corp-data', ...fields } })
    // Then
    expect(seen).toEqual([{ method: 'POST', url: '/volumes', params: undefined, body: { name: 'data', type: 'bucket', bucket: wire } }])
    expect(volume.type).toBe('bucket')
    expect(volume.options).toEqual({ bucket: { name: 'corp-data' } })
  })

  const both = 'bucket.roleArn replaces bucket.accessKeySecret and bucket.secretKeySecret; give one or the other'
  const noSize = 'sizeGib applies to disk volumes only; a bucket volume has no size'
  it.each([
    [{ bucket: { name: 'b', roleArn: 'arn', accessKeySecret: 'A', secretKeySecret: 'S' } }, both],
    [{ bucket: { name: 'b', roleArn: 'arn', secretKeySecret: 'S' } }, both],
    [{ bucket: { name: 'b' } }, 'bucket needs accessKeySecret and secretKeySecret (project secret names), or roleArn'],
    [{ bucket: { name: 'b', accessKeySecret: 'A' } }, 'bucket.accessKeySecret and bucket.secretKeySecret are required together'],
    [{ bucket: { name: 'b', roleArn: ' ' } }, 'bucket.roleArn must be a non-empty string'],
    [{ bucket: { name: 'b', roleArn: 5 } }, 'bucket.roleArn must be a non-empty string'],
    [{ bucket: { name: ' ', roleArn: 'arn' } }, 'bucket.name must be a non-empty string'],
    [{ bucket: { name: 'b', roleArn: 'arn', region: 5 } }, 'bucket.region must be a string'],
    [{ bucket: { name: 'b', roleArn: 'arn', pathStyle: 'yes' } }, 'bucket.pathStyle must be a boolean'],
    [{ bucket: { name: 'b', roleArn: 'arn', role_arn: 'arn' } }, 'BucketOptions has no option `role_arn`'],
    [{ bucket: 'b' }, 'BucketOptions must be an options object, got a string'],
    [{ type: 'disk', bucket: { name: 'b', roleArn: 'arn' } }, 'bucket options need type bucket'],
    [{ sizeGib: 10, bucket: { name: 'b', roleArn: 'arn' } }, noSize],
  ])('refuses %j before any request', async (options, message) => {
    // Given
    const adapter = jest.fn()
    const http = axios.create({ adapter })
    // When
    const result = new VolumesService(INTERNAL, http).create({ name: 'data', ...options } as unknown as CreateVolumeOptions)
    // Then
    await expect(result).rejects.toMatchObject({ message, statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect(adapter).not.toHaveBeenCalled()
  })

  it('reads null as omitted, as Python reads None', async () => {
    // Given
    const { http, seen } = recordingHttp(() => volumeWire)
    const service = new VolumesService(INTERNAL, http)
    // When
    await service.create({ name: 'data', bucket: null } as never)
    await service.create({ name: 'data', bucket: { name: 'b', roleArn: 'arn', endpoint: null, region: null, prefix: null, pathStyle: null, accessKeySecret: null, secretKeySecret: null } } as never)
    // Then
    expect(seen.map((request) => request.body)).toEqual([
      { name: 'data' },
      { name: 'data', type: 'bucket', bucket: { name: 'b', credentials: { role_arn: 'arn' } } },
    ])
  })

  it('reads each bucket field once', async () => {
    // Given
    const { http, seen } = recordingHttp(() => volumeWire)
    let reads = 0
    const bucket = { name: 'b', accessKeySecret: 'A', get secretKeySecret(): string { reads += 1; return reads === 1 ? 'S' : '' } }
    // When
    await new VolumesService(INTERNAL, http).create({ name: 'data', bucket: bucket as BucketOptions })
    // Then
    expect(reads).toBe(1)
    expect(seen[0]?.body).toMatchObject({ bucket: { credentials: { secret_key_secret: 'S' } } })
  })
})

describe('registries', () => {
  it('lists, gets and deletes, mapping only SDK fields', async () => {
    // Given
    const { http, seen } = recordingHttp((config) => config.url === '/registries'
      ? { registries: [registryWire, { ...registryWire, host: 'registry.example.com', kind: 'harbor' }], next_cursor: 'c2' }
      : config.method === 'delete' ? undefined : { ...registryWire, description: null })
    const service = new RegistriesService(INTERNAL, http)
    // When
    const page = await service.list({ cursor: 'c1', limit: 10 })
    const got = await service.get('localhost:5000/x')
    await service.delete('ghcr.io')
    // Then
    expect(page.nextCursor).toBe('c2')
    expect(page.items[0]).toStrictEqual({ host: 'ghcr.io', kind: 'ghcr', rawKind: 'ghcr', username: 'octo', description: 'kept', createdAt: TIME, updatedAt: TIME })
    expect([page.items[1]?.kind, page.items[1]?.rawKind]).toEqual(['unknown', 'harbor'])
    expect(got.description).toBeUndefined()
    expect(Object.isFrozen(got)).toBe(true)
    expect(seen.map(({ method, url, params }) => [method, url, params])).toEqual([
      ['GET', '/registries', { cursor: 'c1', limit: 10 }],
      ['GET', '/registries/localhost%3A5000%2Fx', undefined],
      ['DELETE', '/registries/ghcr.io', undefined],
    ])
  })

  it('iterates every page', async () => {
    // Given
    const { http, seen } = recordingHttp((config) => (config.params as { cursor?: string } | undefined)?.cursor === 'c2'
      ? { registries: [{ ...registryWire, host: 'b' }] }
      : { registries: [registryWire], next_cursor: 'c2' })
    // When
    const hosts: string[] = []
    for await (const registry of new RegistriesService(INTERNAL, http).iter()) hosts.push(registry.host)
    // Then
    expect(hosts).toEqual(['ghcr.io', 'b'])
    expect(seen.map((request) => request.params)).toEqual([{}, { cursor: 'c2' }])
  })

  it.each([
    ['new', undefined, { password: 'pw' }, ['GET', 'PUT'], { username: 'octo', password: 'pw' }],
    ['keep kind and description', registryWire, { password: 'pw' }, ['GET', 'PUT'], { username: 'octo', kind: 'ghcr', password: 'pw', description: 'kept' }],
    ['ecr role rotation', { ...registryWire, kind: 'ecr_role', description: null }, {}, ['GET', 'PUT'], { username: 'octo', kind: 'ecr_role' }],
    ['all given', registryWire, { password: 'pw', kind: 'basic', description: '' }, ['PUT'], { username: 'octo', kind: 'basic', password: 'pw', description: '' }],
    ['ecr role given', registryWire, { kind: 'ecr_role', description: 'role' }, ['PUT'], { username: 'octo', kind: 'ecr_role', description: 'role' }],
    ['keep description', registryWire, { password: 'pw', kind: 'gcr' }, ['GET', 'PUT'], { username: 'octo', kind: 'gcr', password: 'pw', description: 'kept' }],
    ['null is omitted', registryWire, { password: 'pw', kind: null, description: null }, ['GET', 'PUT'], { username: 'octo', kind: 'ghcr', password: 'pw', description: 'kept' }],
  ] as const)('set keeps what the caller did not restate: %s', async (_name, stored, options, methods, sent) => {
    // Given
    const { http, seen } = recordingHttp((config) => config.method === 'get' ? (stored ?? 404) : registryWire)
    // When
    const result = await new RegistriesService(INTERNAL, http).set('ghcr.io', { username: 'octo', ...options } as never)
    // Then
    expect(seen.map((request) => request.method)).toEqual(methods)
    expect(seen[seen.length - 1]).toMatchObject({ url: '/registries/ghcr.io', body: sent })
    expect(result).not.toHaveProperty('password')
  })

  const passwordRequired = 'password is required unless kind is ecr_role'
  it.each([
    [undefined, { username: '' }, 'username must be a non-empty string', 0],
    [undefined, { username: 'u', password: 'pw', kind: 'harbor' }, 'kind must be one of basic, ghcr, gcr, ecr, ecr_role', 0],
    [undefined, { username: 'u', password: '' }, 'password must be a non-empty string', 0],
    [undefined, { username: 'u', password: 5 }, 'password must be a non-empty string', 0],
    [undefined, { username: 'u', password: 'pw', description: 5 }, 'description must be a string', 0],
    [undefined, { username: 'u', kind: 'ghcr' }, passwordRequired, 0],
    [undefined, { username: 'u' }, passwordRequired, 1],
    [registryWire, { username: 'u' }, passwordRequired, 1],
    [undefined, { username: 'u', password: 'pw', token: 'x' }, 'SetRegistryOptions has no option `token`', 0],
  ] as const)('set refuses %#: %s before writing', async (stored, options, message, reads) => {
    // Given
    const { http, seen } = recordingHttp(() => stored ?? 404)
    // When
    const result = new RegistriesService(INTERNAL, http).set('ghcr.io', options as never)
    // Then
    await expect(result).rejects.toMatchObject({ message, statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect(seen.map((request) => request.method)).toEqual(Array(reads).fill('GET'))
  })

  it('set fails on a read error other than not-found', async () => {
    // Given
    const { http, seen } = recordingHttp(() => 403)
    // When
    const result = new RegistriesService(INTERNAL, http).set('ghcr.io', { username: 'u', password: 'pw' })
    // Then
    await expect(result).rejects.toMatchObject({ statusCode: 403 })
    expect(seen.map((request) => request.method)).toEqual(['GET'])
  })

  it('is on the client', async () => {
    const root = new Daytona({ apiKey: 'key' })
    try {
      expect(root.v2.registries).toBeInstanceOf(RegistriesService)
    } finally {
      await root.close()
    }
  })
})
