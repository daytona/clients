/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Daytona } from '../src/v2/Daytona'
import { BadRequestError, ImageBuilder, PreconditionFailedError } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { lazySandbox } from './lazySandbox'

import { sentRequest, startFakeApi, type PlannedResponse } from './networkPolicyTestServer'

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

describe('sandbox secret validation parity', () => {
  it.each([
    [412, { code: 'STALE_SECRETS_REVISION', message: 'revision mismatch', trace_id: 'trace-secret-stale' }, PreconditionFailedError],
  ])('preserves trace ids and never auto-retries on HTTP %i', async (status, body, expectedError) => {
    const api = await startFakeApi([{ status, body } as PlannedResponse])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      let thrown: unknown
      try {
      await lazySandbox(client, 'sbx').replaceSecrets([], { ifMatch: '"sv-9"' })
      } catch (error) {
        thrown = error
      }
      expect(thrown).toBeInstanceOf(expectedError as typeof Error)
      expect(thrown).toMatchObject({ traceId: (body as { trace_id: string }).trace_id })
    } finally {
      await api.close()
    }
    expect(sentRequest(api, 1).headers['if-match']).toBe('"sv-9"')
  })

  it.each(['linux', 'macos'] as const)('reads secrets for a %s sandbox', async (sandboxClass) => {
    // Given
    const api = await startFakeApi([{ status: 200, headers: { ETag: '"sv-1"' }, body: { secrets: ['TOKEN'], desired_revision: 1 } }])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    const sandbox = lazySandbox(client, { sandboxId: 'sbx', sandboxClass })
    try {
      // When
      const secrets = await sandbox.getSecrets()
      // Then
      expect(secrets.secrets).toEqual(['TOKEN'])
      expect(api.requests.map(({ method, path }) => [method, path])).toEqual([['GET', '/sandboxes/sbx/secrets']])
    } finally {
      await api.close()
    }
  })

  it('rejects plain-object secret maps before any request leaves the SDK', async () => {
    const api = await startFakeApi([])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    const plainObject = JSON.parse('{"NAME":"value"}')
    try {
      await expect(lazySandbox(client, 'sbx').replaceSecrets(plainObject, { ifMatch: '"sv-1"' })).rejects.toBeInstanceOf(BadRequestError)
      await expect(lazySandbox(client, 'sbx').replaceSecrets(plainObject, { ifMatch: '"sv-1"' })).rejects.toThrow('sandbox secrets must be an array of secret names or attachment objects')
    } finally {
      await api.close()
    }
    expect(api.requests).toHaveLength(0)
  })

  it.each([
    ['a missing name', [{}]],
    ['a numeric name', [{ name: 42 }]],
    ['a numeric env', [{ name: 'TOKEN', env: 42 }]],
    ['a lone high surrogate in a plain name', ['do-not-echo\ud800']],
    ['a lone low surrogate in a plain name', ['do-not-echo\udfff']],
    ['a lone high surrogate in an attachment name', [{ name: 'do-not-echo\ud800' }]],
    ['a lone low surrogate in an attachment name', [{ name: 'do-not-echo\udfff' }]],
    ['a lone high surrogate in an env alias', [{ name: 'TOKEN', env: 'do-not-echo\ud800' }]],
    ['a lone low surrogate in an env alias', [{ name: 'TOKEN', env: 'do-not-echo\udfff' }]],
    ['an unknown value field', [{ name: 'TOKEN', value: 'do-not-echo' }]],
    ['an inherited unknown field', [Object.create({ name: 'TOKEN', value: 'do-not-echo' })]],
    ['an unknown symbol field', [{ name: 'TOKEN', [Symbol('value')]: 'do-not-echo' }]],
    ['a primitive entry', ['TOKEN', false]],
    ['a sparse array', Array(1)],
  ])('rejects %s on create and replace before any HTTP request', async (_label, secrets) => {
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    const options = { secrets, waitSeconds: 0 } as never
    try {
      for (const call of [
        () => client.v2.create(options),
        () => client.v2.createMacos('macos', options),
        () => client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), options),
        () => lazySandbox(client.v2, 'sbx').replaceSecrets(secrets as never, { ifMatch: '"sv-1"' }),
      ]) {
        const pending = call()
        await expect(pending).rejects.toBeInstanceOf(BadRequestError)
        await expect(pending).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
        await expect(pending).rejects.not.toThrow('do-not-echo')
      }
      expect(api.requests).toEqual([])
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each([
    ['a name-only attachment', { name: '' }],
    ['an aliased attachment', { name: '', env: 'SDK_TOKEN' }],
  ])('rejects an empty name in %s on every create route before any HTTP request', async (_label, attachment) => {
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    const options = { secrets: [attachment], waitSeconds: 0 } as never
    try {
      for (const call of [
        () => client.v2.create(options),
        () => client.v2.createMacos('macos', options),
        () => client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), options),
      ]) {
        const pending = call()
        await expect(pending).rejects.toBeInstanceOf(BadRequestError)
        await expect(pending).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
      }
      expect(api.requests).toEqual([])
    } finally {
      await client.close()
      await api.close()
    }
  })
})
