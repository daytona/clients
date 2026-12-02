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
    const supplementary = Object.freeze({ name: 'supplementary-\u{1f680}', env: 'TOKEN_\u{1f680}' })
    const secrets: readonly (string | SandboxSecretAttachment)[] = Object.freeze([
      'LEGACY_TOKEN', alias, nameOnly, nullEnv as unknown as SandboxSecretAttachment, emptyEnv, 'LEGACY_TOKEN',
      'LEGACY_\u{1f680}', supplementary,
      ...(route === 'replaceSecrets' ? ['', Object.freeze({ name: '' }), Object.freeze({ name: '', env: 'EMPTY_NAME_ALIAS' })] : []),
    ])
    const expected = [
      'LEGACY_TOKEN', { name: 'project-token', env: 'SDK_TOKEN' }, { name: 'inherited-token' },
      { name: 'null-env-token' }, { name: 'empty-env-token', env: '' }, 'LEGACY_TOKEN',
      'LEGACY_\u{1f680}', { name: 'supplementary-\u{1f680}', env: 'TOKEN_\u{1f680}' },
      ...(route === 'replaceSecrets' ? ['', { name: '' }, { name: '', env: 'EMPTY_NAME_ALIAS' }] : []),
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
      expect(jsonBody(sentRequest(api, count, count - 1))).toEqual({
        ...(route === 'replaceSecrets' ? {} : {
          image: route === 'createFromBuild' ? 'img_built' : 'img_source',
          wait_seconds: 0,
        }),
        secrets: expected,
      })
    } finally {
      await client.close()
      await api.close()
    }
  })
})
