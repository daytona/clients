/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Daytona } from '../src/v2/Daytona'
import { serializeNetworkPolicyInput } from '../src/v2/NetworkPolicy'
import { BadRequestError, ConflictError, ServiceUnavailableError, type OutboundProxy } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { lazySandbox } from './lazySandbox'
import { jsonBody, startFakeApi, type PlannedResponse } from './networkPolicyTestServer'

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

function policyResponse(desired: unknown, status = 202): PlannedResponse {
  return {
    status,
    headers: { ETag: '"np-2"' },
    body: {
      desired,
      desired_revision: 2,
      applied: null,
      applied_revision: null,
      applied_start_id: null,
      status: 'pending',
      error: null,
    },
  }
}

describe('network policy outbound proxy', () => {
  it('sends outboundProxy on create and leaves the body unchanged without it', async () => {
    const api = await startFakeApi([
      { status: 200, body: { id: 'sbx-a' } },
      { status: 200, body: { id: 'sbx-a', status: 'running' } },
      { status: 200, body: { id: 'sbx-b' } },
      { status: 200, body: { id: 'sbx-b', status: 'running' } },
      { status: 200, body: { id: 'sbx-c' } },
      { status: 200, body: { id: 'sbx-c', status: 'running' } },
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      await client.create('python:3.12', {
        networkPolicy: {
          allowDomains: ['pypi.org'],
          outboundProxy: { url: 'https://proxy.example.com:8443', credentialsSecret: 'proxy-creds' },
        },
      })
      await client.create('python:3.12', { networkPolicy: { allowDomains: ['pypi.org'], outboundProxy: undefined } })
      await client.create('python:3.12', { networkPolicy: { outboundProxy: { url: 'http://proxy.example.com' } } })
    } finally {
      await api.close()
    }

    const posts = api.requests.filter((request) => request.method === 'POST')
    expect(posts).toHaveLength(3)
    expect((jsonBody(posts[0]!) as Record<string, unknown>).network_policy).toEqual({
      allow_domains: ['pypi.org'],
      outbound_proxy: { url: 'https://proxy.example.com:8443', credentials_secret: 'proxy-creds' },
    })
    // Unset: the exact bytes of a policy without the option.
    expect(posts[1]!.body).not.toContain('outbound_proxy')
    expect((jsonBody(posts[1]!) as Record<string, unknown>).network_policy).toEqual({ allow_domains: ['pypi.org'] })
    expect((jsonBody(posts[2]!) as Record<string, unknown>).network_policy).toEqual({
      outbound_proxy: { url: 'http://proxy.example.com' },
    })
  })

  it('sends transparent TCP on macOS create and update, reads it back and opts out without opening direct access', async () => {
    const url = 'https://proxy.example.com:443'
    const outboundProxy = { url, credentialsSecret: 'proxy-creds', transparentTcp: true }
    const wire = { url, credentials_secret: 'proxy-creds', transparent_tcp: true }
    const policy = { version: 8, block_all: true, allow_cidrs: [], outbound_proxy: wire }
    const api = await startFakeApi([
      { status: 202, body: { id: 'sbx' } },
      policyResponse(policy),
      {
        status: 200,
        headers: { ETag: '"np-2"' },
        body: { desired: policy, desired_revision: 2, applied: policy, applied_revision: 2 },
      },
      policyResponse({ version: 3, block_all: true, allow_cidrs: [], outbound_proxy: { url } }),
    ])
    const client = clientAt(api.url)
    try {
      const sandbox = await client.v2.createMacos('base-macos', { networkPolicy: { outboundProxy }, waitSeconds: 0 })
      const updated = await sandbox.updateNetworkPolicy({ blockAll: true, outboundProxy }, { ifMatch: '"np-1"' })
      expect(updated.desired?.outboundProxy).toStrictEqual(outboundProxy)
      const current = await sandbox.getNetworkPolicy()
      expect(current.desired?.outboundProxy?.transparentTcp).toBe(true)
      expect(current.applied?.outboundProxy).toStrictEqual(outboundProxy)
      expect(Object.isFrozen(current.applied?.outboundProxy)).toBe(true)
      const web = await sandbox.updateNetworkPolicy(
        { blockAll: true, outboundProxy: { url, transparentTcp: false } }, { ifMatch: current.etag },
      )
      expect(web.desired?.outboundProxy).toStrictEqual({ url })
    } finally {
      await client.close()
      await api.close()
    }
    expect(api.requests[0]).toMatchObject({ method: 'POST', path: '/sandboxes/macos' })
    expect(jsonBody(api.requests[0]!)).toMatchObject({ network_policy: { outbound_proxy: wire } })
    expect(jsonBody(api.requests[1]!)).toStrictEqual({ block_all: true, outbound_proxy: wire })
    expect(jsonBody(api.requests[3]!)).toStrictEqual({ block_all: true, outbound_proxy: { url } })
  })

  it('sends outboundProxy and an explicit null on update and reads it back', async () => {
    const proxy = { url: 'https://proxy.example.com:443', credentials_secret: 'proxy-creds' }
    const api = await startFakeApi([
      policyResponse({ version: 3, block_all: false, allow_cidrs: [], outbound_proxy: proxy }),
      policyResponse({ version: 2, block_all: true, allow_cidrs: [], allow_domains: null }),
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    const sandbox = lazySandbox(client, 'sbx')
    let updated, cleared
    try {
      updated = await sandbox.updateNetworkPolicy(
        { outboundProxy: { url: 'https://proxy.example.com', credentialsSecret: 'proxy-creds' } },
        { ifMatch: '"np-1"' },
      )
      cleared = await sandbox.updateNetworkPolicy({ blockAll: true, outboundProxy: null }, { ifMatch: '"np-2"' })
    } finally {
      await api.close()
    }

    expect(jsonBody(api.requests[0]!)).toEqual({ outbound_proxy: { url: 'https://proxy.example.com', credentials_secret: 'proxy-creds' } })
    expect(jsonBody(api.requests[1]!)).toEqual({ block_all: true, outbound_proxy: null })
    expect(updated.desired?.version).toBe(3)
    const expected: OutboundProxy = { url: 'https://proxy.example.com:443', credentialsSecret: 'proxy-creds' }
    expect(updated.desired?.outboundProxy).toStrictEqual(expected)
    expect(Object.isFrozen(updated.desired?.outboundProxy)).toBe(true)
    expect(cleared.desired).not.toHaveProperty('outboundProxy')
  })

  it('reads a proxy without credentials', async () => {
    const api = await startFakeApi([
      policyResponse({ version: 3, block_all: false, allow_cidrs: [], outbound_proxy: { url: 'http://proxy.example.com:80' } }, 200),
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      const policy = await lazySandbox(client, 'sbx').getNetworkPolicy()
      expect(policy.desired?.outboundProxy).toStrictEqual({ url: 'http://proxy.example.com:80' })
      expect(policy.applied).toBeUndefined()
    } finally {
      await api.close()
    }
  })

  it.each([
    ['https://proxy.example.com', 'networkPolicy.outboundProxy must be an object'],
    [{}, 'networkPolicy.outboundProxy.url must be a string'],
    [{ url: 8080 }, 'networkPolicy.outboundProxy.url must be a string'],
    [{ url: 'https://p.example', port: 1 }, 'networkPolicy.outboundProxy contains unknown fields: port'],
    [{ url: 'https://p.example', credentials_secret: 'creds' }, 'networkPolicy.outboundProxy contains unknown fields: credentials_secret'],
    [{ url: 'https://p.example', credentialsSecret: 1 }, 'networkPolicy.outboundProxy.credentialsSecret must be a string'],
    [{ url: 'http://p.example', credentialsSecret: 'creds' }, 'networkPolicy.outboundProxy.url must use https when credentialsSecret is set'],
  ])('the serializer refuses %j', (proxy, message) => {
    let thrown: unknown
    try {
      serializeNetworkPolicyInput({ outboundProxy: proxy })
    } catch (error) {
      thrown = error
    }
    expect(thrown).toBeInstanceOf(BadRequestError)
    expect(thrown).toMatchObject({ message, statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  })

  it.each([
    [{ url: 'HTTPS://proxy.example.com', credentialsSecret: 'creds' }, { url: 'HTTPS://proxy.example.com', credentials_secret: 'creds' }],
    [{ url: 'http://proxy.example.com', credentialsSecret: null }, { url: 'http://proxy.example.com', credentials_secret: null }],
    [{ url: 'http://10.0.0.1:3128', credentialsSecret: undefined }, { url: 'http://10.0.0.1:3128' }],
  ])('leaves the rest of %j to the API', (proxy, body) => {
    expect(serializeNetworkPolicyInput({ outboundProxy: proxy })).toEqual({ outbound_proxy: body })
  })

  it('refuses inherited and symbol keys on networkPolicy', async () => {
    const inherited = Object.assign(Object.create({ extra: true }) as object, { blockAll: true })
    expect(() => serializeNetworkPolicyInput(inherited)).toThrow('networkPolicy contains unknown fields: extra')
    expect(() => serializeNetworkPolicyInput({ blockAll: true, [Symbol('extra')]: 1 })).toThrow(BadRequestError)
    // An inherited known key is still read, as before.
    expect(serializeNetworkPolicyInput(Object.create({ blockAll: true }) as object)).toStrictEqual({ block_all: true })
    const api = await startFakeApi([])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      await expect(client.create('python:3.12', { networkPolicy: inherited })).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
    } finally {
      await api.close()
    }
    expect(api.requests).toHaveLength(0)
  })

  it('refuses inherited and symbol keys', () => {
    const inherited = Object.assign(Object.create({ port: 1 }) as object, { url: 'https://p.example' })
    expect(() => serializeNetworkPolicyInput({ outboundProxy: inherited })).toThrow('networkPolicy.outboundProxy contains unknown fields: port')
    const symbol = { url: 'https://p.example', [Symbol('extra')]: 1 }
    expect(() => serializeNetworkPolicyInput({ outboundProxy: symbol })).toThrow(BadRequestError)
  })

  it('sends no request for a refused proxy', async () => {
    const api = await startFakeApi([])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      await expect(lazySandbox(client, 'sbx').updateNetworkPolicy(
        { blockAll: true, outboundProxy: { url: 'http://p.example', credentialsSecret: 'creds' } },
        { ifMatch: '"np-1"' },
      )).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
      await expect(client.create('python:3.12', { networkPolicy: { outboundProxy: { url: 8080 } as never } }))
        .rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
      for (const invalid of ['false', null]) {
        await expect(client.createMacos('base-macos', {
          networkPolicy: { outboundProxy: { url: 'https://p.example', transparentTcp: invalid as never } },
        })).rejects.toMatchObject({ message: 'networkPolicy.outboundProxy.transparentTcp must be a boolean', code: 'BAD_REQUEST', source: 'SDK' })
      }
    } finally {
      await api.close()
    }
    expect(api.requests).toHaveLength(0)
  })

  it.each(['http://proxy.example.com', 'https://proxy.example.com'])('treats an empty credentialsSecret with %s as no credentials', (url) => {
    // As in Go, whose empty CredentialsSecret is omitted: the same request in every SDK.
    expect(serializeNetworkPolicyInput({ outboundProxy: { url, credentialsSecret: '' } })).toStrictEqual({ outbound_proxy: { url } })
  })

  it.each([
    [null, undefined],
    [{ url: 'http://p.example:80', credentials_secret: null }, { url: 'http://p.example:80' }],
    [{ url: 'http://p.example:80', transparent_tcp: null }, { url: 'http://p.example:80' }],
  ])('reads a null optional field %j as absent', async (outboundProxy, expected) => {
    // As for every optional response field, and as in Python and Go.
    const api = await startFakeApi([
      policyResponse({ version: 3, block_all: false, allow_cidrs: [], outbound_proxy: outboundProxy }, 200),
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      const policy = await lazySandbox(client, 'sbx').getNetworkPolicy()
      expect(policy.desired?.outboundProxy).toStrictEqual(expected)
    } finally {
      await api.close()
    }
  })

  it.each([
    ['http://p.example', 'desired.outbound_proxy must be an object'],
    [{}, 'desired.outbound_proxy.url must be a string'],
    [{ url: 'http://p.example:80', credentials_secret: 7 }, 'desired.outbound_proxy.credentials_secret must be a string'],
    [{ url: 'http://p.example:80', transparent_tcp: 'true' }, 'desired.outbound_proxy.transparent_tcp must be a boolean'],
  ])('treats a malformed outbound_proxy %j as a contract error', async (outboundProxy, message) => {
    const api = await startFakeApi([
      policyResponse({ version: 3, block_all: false, allow_cidrs: [], outbound_proxy: outboundProxy }, 200),
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      await expect(lazySandbox(client, 'sbx').getNetworkPolicy()).rejects.toMatchObject({ message, code: 'BAD_REQUEST', source: 'SDK' })
    } finally {
      await api.close()
    }
  })

  it('surfaces the API error when the feature is unavailable', async () => {
    const api = await startFakeApi([
      { status: 503, body: { code: 'SERVICE_UNAVAILABLE', message: 'outbound proxy is not available', source: 'API' } },
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      await expect(
        lazySandbox(client, 'sbx').updateNetworkPolicy({ outboundProxy: { url: 'http://proxy.example.com' } }, { ifMatch: '"np-1"' }),
      ).rejects.toBeInstanceOf(ServiceUnavailableError)
    } finally {
      await api.close()
    }
    expect(api.requests).toHaveLength(1)
  })

  it.each(['running', 'paused'])('surfaces the conflict when proxy removal on a %s macOS sandbox requires a stop', async (state) => {
    const code = 'MACOS_OUTBOUND_PROXY_REMOVAL_REQUIRES_STOP'
    const message = `The sandbox is ${state}. Stop the sandbox, then remove the proxy.`
    const api = await startFakeApi([{ status: 409, body: { code, message, source: 'DAYTONA_API' } }])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      const removal = lazySandbox(client, 'sbx').resetNetworkPolicy({ ifMatch: '"np-1"' })
      await expect(removal).rejects.toBeInstanceOf(ConflictError)
      await expect(removal).rejects.toMatchObject({ code, message, statusCode: 409 })
    } finally {
      await api.close()
    }
    expect(api.requests).toHaveLength(1)
  })
})
