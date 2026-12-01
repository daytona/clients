/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Bucket volumes and the registries service, shared with the Python SDK's
// tests/test_registries_and_bucket_volumes.py and Go's registry_test.go /
// volume_bucket_test.go.

import axios from 'axios'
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
    [{ sizeGib: 10, type: 'bucket' }, noSize],
    [{ bucket: { name: 'b', accessKeySecret: ' ', secretKeySecret: 'S' } }, 'bucket.accessKeySecret must be a non-empty string'],
    [{ bucket: { name: 'b', roleArn: 'arn', secretKeySecret: ' ' } }, 'bucket.secretKeySecret must be a non-empty string'],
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

  // The API replaces the whole credential, and a deployment may not serve
  // GET /registries/{host} yet: set() never reads first, so nothing it did
  // not state is silently reset or kept.
  it.each([
    ['basic', { kind: 'basic', password: 'pw' }, { username: 'octo', kind: 'basic', password: 'pw' }],
    ['with description', { kind: 'ghcr', password: 'pw', description: 'team' }, { username: 'octo', kind: 'ghcr', password: 'pw', description: 'team' }],
    ['ecr role, no password', { kind: 'ecr_role' }, { username: 'octo', kind: 'ecr_role' }],
    ['empty description', { kind: 'gcr', password: 'pw', description: '' }, { username: 'octo', kind: 'gcr', password: 'pw', description: '' }],
    ['null is omitted', { kind: 'basic', password: 'pw', description: null }, { username: 'octo', kind: 'basic', password: 'pw' }],
  ] as const)('set sends one PUT with what the caller states: %s', async (_name, options, sent) => {
    // Given
    const { http, seen } = recordingHttp(() => registryWire)
    // When
    const result = await new RegistriesService(INTERNAL, http).set('ghcr.io', { username: 'octo', ...options } as never)
    // Then
    expect(seen).toEqual([{ method: 'PUT', url: '/registries/ghcr.io', params: undefined, body: sent }])
    expect(result).not.toHaveProperty('password')
  })

  const kinds = 'kind must be one of basic, ghcr, gcr, ecr, ecr_role'
  it.each([
    [{ username: '', kind: 'basic', password: 'pw' }, 'username must be a non-empty string'],
    [{ username: 'u', password: 'pw' }, kinds],
    [{ username: 'u', kind: null, password: 'pw' }, kinds],
    [{ username: 'u', kind: 'harbor', password: 'pw' }, kinds],
    [{ username: 'u', kind: 'basic', password: '' }, 'password must be a non-empty string'],
    [{ username: 'u', kind: 'basic', password: 5 }, 'password must be a non-empty string'],
    [{ username: 'u', kind: 'basic', password: 'pw', description: 5 }, 'description must be a string'],
    [{ username: 'u', kind: 'ghcr' }, 'password is required unless kind is ecr_role'],
    [{ username: 'u', kind: 'basic', password: 'pw', token: 'x' }, 'SetRegistryOptions has no option `token`'],
  ] as const)('set refuses %j before any request', async (options, message) => {
    // Given
    const { http, seen } = recordingHttp(() => registryWire)
    // When
    const result = new RegistriesService(INTERNAL, http).set('ghcr.io', options as never)
    // Then
    await expect(result).rejects.toMatchObject({ message, statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect(seen).toEqual([])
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
