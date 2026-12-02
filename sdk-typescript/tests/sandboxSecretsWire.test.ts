/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Daytona } from '../src/v2/Daytona'
import { lazySandbox } from './lazySandbox'
import { ImageBuilder } from '../src/v2/index'
import type { SandboxSecretAttachment } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { imageWire } from './artifactFixtures'

import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

function withApiUrl<T>(apiUrl: string, callback: () => T): T {
  const previous = process.env.DAYTONA_V2_API_URL
  process.env.DAYTONA_V2_API_URL = apiUrl
  try {
    return callback()
  } finally {
    if (previous === undefined) delete process.env.DAYTONA_V2_API_URL
    else process.env.DAYTONA_V2_API_URL = previous
  }
}

describe('sandbox secret wire contract', () => {
  it('returns etag, revisions, and runtime secret state', async () => {
    const api = await startFakeApi([
      {
        status: 200,
        headers: { ETag: '"sv-7"' },
        body: {
          secrets: ['OPENAI_API_KEY', 'GITHUB_TOKEN'],
          desired_revision: 7,
          applied_revision: 6,
          status: 'pending',
          error: null,
          capture_status: null,
          capture_unresolved_count: null,
        },
      },
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      const info = await lazySandbox(client, 'sbx').getSecrets()
      expect(sentRequest(api, 1).path).toBe('/sandboxes/sbx/secrets')
      expect(info).toMatchObject({ etag: '"sv-7"', desiredRevision: 7, appliedRevision: 6, status: 'pending' })
      expect(info.secrets).toEqual(['OPENAI_API_KEY', 'GITHUB_TOKEN'])
    } finally {
      await api.close()
    }
  })

  it('sends exact replace wires and preserves actual 202 metadata', async () => {
    const api = await startFakeApi([
      {
        status: 202,
        headers: { ETag: '"sv-2"' },
        body: {
          secrets: ['OPENAI_API_KEY'],
          desired_revision: 2,
          applied_revision: null,
          status: 'pending',
          error: null,
          capture_status: null,
          capture_unresolved_count: null,
        },
      },
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      const updated = await lazySandbox(client, 'sbx').replaceSecrets(['OPENAI_API_KEY'], { ifMatch: '"sv-1"' })
      expect(updated).toMatchObject({ etag: '"sv-2"', desiredRevision: 2, status: 'pending' })
    } finally {
      await api.close()
    }

    const request = sentRequest(api, 1)
    expect(request.path).toBe('/sandboxes/sbx/secrets')
    expect(request.headers['if-match']).toBe('"sv-1"')
    expect(jsonBody(request)).toEqual({ secrets: ['OPENAI_API_KEY'] })
  })

  it('percent-encodes lazy sandbox ids on the sandbox secret path', async () => {
    const api = await startFakeApi([
      {
        status: 200,
        headers: { ETag: '"sv-1"' },
        body: {
          secrets: [],
          desired_revision: 1,
          applied_revision: null,
          status: null,
          error: null,
          capture_status: null,
          capture_unresolved_count: null,
        },
      },
      {
        status: 202,
        headers: { ETag: '"sv-2"' },
        body: {
          secrets: [],
          desired_revision: 2,
          applied_revision: null,
          status: 'pending',
          error: null,
          capture_status: null,
          capture_unresolved_count: null,
        },
      },
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    const sandbox = lazySandbox(client, 'seg/ment')
    try {
      await sandbox.getSecrets()
      await sandbox.replaceSecrets([], { ifMatch: '"sv-1"' })
    } finally {
      await api.close()
    }

    expect(api.requests.map((request) => request.path)).toEqual([
      '/sandboxes/seg%2Fment/secrets',
      '/sandboxes/seg%2Fment/secrets',
    ])
  })

  it.each(['create', 'createMacos', 'createFromBuild', 'replaceSecrets'] as const)('%s sends mixed attachments in order without mutating readonly input', async (route) => {
    const alias = Object.freeze({ name: 'project-token', env: 'SDK_TOKEN' })
    const nameOnly = Object.freeze({ name: 'inherited-token' })
    const nullEnv = Object.freeze({ name: 'null-env-token', env: null })
    const emptyEnv = Object.freeze({ name: 'empty-env-token', env: '' })
    const secrets: readonly (string | SandboxSecretAttachment)[] = Object.freeze([
      'LEGACY_TOKEN', alias, nameOnly, nullEnv as unknown as SandboxSecretAttachment, emptyEnv, 'LEGACY_TOKEN',
    ])
    const expected = [
      'LEGACY_TOKEN', { name: 'project-token', env: 'SDK_TOKEN' }, { name: 'inherited-token' },
      { name: 'null-env-token' }, { name: 'empty-env-token', env: '' }, 'LEGACY_TOKEN',
    ]
    const api = await startFakeApi([
      ...(route === 'createFromBuild' ? [
        { status: 201, body: { id: 'img_built' } },
        { status: 200, body: imageWire({ id: 'img_built' }) },
      ] : []),
      route === 'replaceSecrets'
        ? { status: 202, headers: { ETag: '"sv-2"' }, body: { secrets: ['LEGACY_TOKEN'], desired_revision: 2 } }
        : { status: 201, body: { id: 'sbx', status: 'running' } },
    ])
    const client = clientAt(api.url)
    try {
      const options = { secrets, waitSeconds: 0 }
      const calls = {
        create: () => client.v2.create('img_source', options),
        createMacos: () => client.v2.createMacos('img_source', options),
        createFromBuild: () => client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), options),
        replaceSecrets: () => lazySandbox(client.v2, 'sbx').replaceSecrets(secrets, { ifMatch: '"sv-1"' }),
      }
      await calls[route]()
      const count = route === 'createFromBuild' ? 3 : 1
      const request = sentRequest(api, count, count - 1)
      if (route === 'replaceSecrets') {
        expect([request.method, request.path, request.headers['if-match']]).toEqual(['PUT', '/sandboxes/sbx/secrets', '"sv-1"'])
        expect(jsonBody(request)).toEqual({ secrets: expected })
      } else {
        expect([request.method, request.path]).toEqual(['POST', route === 'createMacos' ? '/sandboxes/macos' : '/sandboxes'])
        expect(jsonBody(request)).toEqual({
          image: route === 'createFromBuild' ? 'img_built' : 'img_source',
          secrets: expected,
          wait_seconds: 0,
        })
      }
      expect(secrets).toEqual(['LEGACY_TOKEN', alias, nameOnly, nullEnv, emptyEnv, 'LEGACY_TOKEN'])
      expect(nameOnly).not.toHaveProperty('env')
      expect(nullEnv.env).toBeNull()
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each([
    ['omitted', undefined, {}],
    ['null', null, {}],
    ['empty', [], { secrets: [] }],
    ['legacy', ['TOKEN', 'TOKEN'], { secrets: ['TOKEN', 'TOKEN'] }],
  ] as const)('preserves %s create secrets on Linux, macOS and from-build requests', async (_label, secrets, expected) => {
    const api = await startFakeApi([
      { status: 201, body: { id: 'sbx-linux' } },
      { status: 201, body: { id: 'sbx-macos' } },
      { status: 201, body: { id: 'img_built' } },
      { status: 200, body: imageWire({ id: 'img_built' }) },
      { status: 201, body: { id: 'sbx-built' } },
    ])
    const client = clientAt(api.url)
    try {
      const options = { secrets, waitSeconds: 0 } as never
      await client.v2.create('img_source', options)
      await client.v2.createMacos('img_source', options)
      await client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), options)
      expect(api.requests.map(({ method, path }) => [method, path])).toEqual([
        ['POST', '/sandboxes'], ['POST', '/sandboxes/macos'], ['POST', '/images'], ['GET', '/images/img_built'], ['POST', '/sandboxes'],
      ])
      for (const index of [0, 1, 4]) {
        const body = jsonBody(sentRequest(api, 5, index)) as Record<string, unknown>
        expect(Object.prototype.hasOwnProperty.call(body, 'secrets') ? { secrets: body.secrets } : {}).toEqual(expected)
      }
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('leaves an empty plain-string name for the replace endpoint to validate', async () => {
    const api = await startFakeApi([
      { status: 202, headers: { ETag: '"sv-2"' }, body: { secrets: [], desired_revision: 2 } },
    ])
    const client = clientAt(api.url)
    try {
      await lazySandbox(client.v2, 'sbx').replaceSecrets([''], { ifMatch: '"sv-1"' })
      expect(jsonBody(sentRequest(api, 1))).toEqual({ secrets: [''] })
    } finally {
      await client.close()
      await api.close()
    }
  })
})
