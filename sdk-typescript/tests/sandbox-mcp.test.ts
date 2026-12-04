/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import axios from 'axios'
import { inspect } from 'node:util'
import { Sandbox } from '../src/v2/Sandbox.js'
import { SandboxMcpService } from '../src/v2/SandboxMcp.js'
import { INTERNAL } from '../src/v2/internal.js'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'

const bearer = ['sandbox', 'mcp', 'fixture'].join('-')
const expiresAt = '2030-01-01T00:00:00Z'

function fixture(toolboxUrl: string | undefined = 'https://proxy.example/toolbox/sbx/') {
  const requests: { method?: string; path?: string; body: unknown }[] = []
  const api = axios.create({ adapter: async (config) => {
    requests.push({ method: config.method, path: config.url, body: JSON.parse(config.data) })
    return { config, status: 200, statusText: 'OK', headers: {}, data: {
      access_token: bearer, token_type: 'Bearer', expires_at: expiresAt,
      operations: ['toolbox:exec', 'toolbox:fs'], ports: [],
    } }
  } })
  return {
    sandbox: new Sandbox(INTERNAL, { sandbox: 'sbx', api, options: { toolboxUrl } }),
    api,
    requests,
  }
}

describe('sandbox MCP endpoint', () => {
  it.each([1, 900, 3600])('mints restricted credentials when ttlSeconds is %s', async (ttlSeconds) => {
    // Given
    const { sandbox, requests } = fixture()
    // When
    const endpoint = await sandbox.mcp.endpoint({ ttlSeconds })
    // Then
    expect(requests).toEqual([{
      method: 'post', path: '/sandboxes/sbx/access-token',
      body: { operations: ['toolbox:exec', 'toolbox:fs'], ports: [], ttl_seconds: ttlSeconds },
    }])
    expect(endpoint.headers.Authorization).toBe(`Bearer ${bearer}`)
    expect({ ...endpoint.headers }).toEqual({ Authorization: `Bearer ${bearer}` })
    expect(endpoint.expiresAt).toBe(expiresAt)
    expect(endpoint.recommendedTimeoutSeconds).toBe(660)
  })

  it('omits the lifetime when none is requested', async () => {
    // Given
    const { sandbox, requests } = fixture()
    // When
    await sandbox.mcp.endpoint()
    // Then
    expect(requests[0]?.body).toEqual({ operations: ['toolbox:exec', 'toolbox:fs'], ports: [] })
  })

  it('mints afresh when a framework asks for another endpoint', async () => {
    // Given
    const { sandbox, requests } = fixture()
    // When
    const endpoints = await Promise.all([sandbox.mcp.endpoint(), sandbox.mcp.endpoint()])
    // Then
    expect(requests).toHaveLength(2)
    expect(endpoints[0]).not.toBe(endpoints[1])
  })

  it.each([
    ['https://proxy.example/toolbox/sbx/', 'https://proxy.example/toolbox/sbx/mcp'],
    ['https://proxy.example/custom/{sandboxId}/', 'https://proxy.example/custom/sbx/mcp'],
    ['https://proxy.example/custom/{sandbox_id}', 'https://proxy.example/custom/sbx/mcp'],
  ])('uses the existing scoped toolbox URL when configured as %s', async (toolboxUrl, expected) => {
    // Given
    const { sandbox } = fixture(toolboxUrl)
    // When
    const endpoint = await sandbox.mcp.endpoint()
    // Then
    expect(endpoint.url).toBe(expected)
  })

  it.each(['{sandboxId}', '{sandbox_id}'])('refuses hostname template %s before I/O', (placeholder) => {
    // Given
    const { api, requests } = fixture()
    // When / Then
    expect(() => new Sandbox(INTERNAL, {
      sandbox: 'sbx', api, options: { toolboxUrl: `https://${placeholder}.example/toolbox` },
    })).toThrow(BadRequestError)
    expect(requests).toEqual([])
  })

  it.each([
    'https://regional.example/toolbox',
    'https://regional.example/toolbox/{sandboxId}',
    'https://regional.example/toolbox/{sandbox_id}/',
  ])('scopes the platform-provided URL %s before making an endpoint', async (toolboxProxyUrl) => {
    // Given
    const { api, requests } = fixture()
    const scoped = new Sandbox(INTERNAL, {
      sandbox: { id: 'sbx', toolbox_proxy_url: toolboxProxyUrl },
      api,
      options: { toolboxUrlFromApi: true },
    })
    // When
    const endpoint = await scoped.mcp.endpoint()
    // Then
    expect(endpoint.url).toBe('https://regional.example/toolbox/sbx/mcp')
    expect(requests).toHaveLength(1)
  })

  it.each([0, -1, 1.5, '60', null, true, NaN, Infinity, 3601])(
    'refuses invalid ttlSeconds %p before transport I/O', async (ttlSeconds) => {
      // Given
      const { sandbox, requests } = fixture()
      // When
      // Deliberately exercise runtime-invalid JavaScript input at the typed boundary.
      const pending = sandbox.mcp.endpoint({ ttlSeconds: ttlSeconds as never })
      // Then
      await expect(pending).rejects.toMatchObject({
        constructor: BadRequestError, statusCode: 400, code: 'BAD_REQUEST', source: 'SDK',
        message: expect.stringMatching(/3600.*new endpoint.*longer run/),
      })
      expect(requests).toEqual([])
    },
  )

  it.each([null, false, [], new Date(), { ttl: 60 }, { unexpected: true }])(
    'refuses invalid options %p before transport I/O', async (options) => {
      // Given
      const { sandbox, requests } = fixture()
      // When
      // Deliberately exercise runtime-invalid JavaScript input at the typed boundary.
      const pending = sandbox.mcp.endpoint(options as never)
      // Then
      await expect(pending).rejects.toBeInstanceOf(BadRequestError)
      expect(requests).toEqual([])
    },
  )

  it.each([
    'https://regional.example/toolbox?region=a',
    'https://regional.example/toolbox#part',
  ])('refuses the toolbox URL %s, which has a query or fragment, before minting', async (toolboxUrl) => {
    // Given
    const sandbox = new Sandbox(INTERNAL, { sandbox: 'sbx', options: { toolboxUrl } })
    const mint = jest.spyOn(sandbox, 'createAccessToken')
    // When
    const pending = sandbox.mcp.endpoint()
    // Then
    await expect(pending).rejects.toBeInstanceOf(BadRequestError)
    expect(mint).not.toHaveBeenCalled()
  })

  it('refuses a handle without a toolbox URL before minting', async () => {
    // Given
    const sandbox = new Sandbox(INTERNAL, { sandbox: 'sbx' })
    const mint = jest.spyOn(sandbox, 'createAccessToken')
    // When
    const pending = sandbox.mcp.endpoint()
    // Then
    await expect(pending).rejects.toBeInstanceOf(BadRequestError)
    expect(mint).not.toHaveBeenCalled()
  })

  it('redacts the bearer from inspection but keeps it in serialized client configuration', async () => {
    // Given
    const { sandbox } = fixture()
    // When
    const endpoint = await sandbox.mcp.endpoint()
    // Then
    for (const shown of [
      inspect(endpoint), inspect({ endpoint }, { depth: null, showHidden: true }),
      inspect(endpoint.headers), inspect(sandbox.mcp), JSON.stringify(sandbox.mcp),
    ]) expect(shown).not.toContain(bearer)
    const config: unknown = JSON.parse(JSON.stringify({ type: 'http', ...endpoint }))
    expect(config).toMatchObject({ url: endpoint.url, headers: { Authorization: `Bearer ${bearer}` } })
    expect(endpoint.headers.Authorization).toBe(`Bearer ${bearer}`)
    expect(Object.isFrozen(endpoint)).toBe(true)
    expect(Object.isFrozen(endpoint.headers)).toBe(true)
    expect(Reflect.set(endpoint.headers, 'Authorization', 'replacement')).toBe(false)
  })

  it.each([
    ['override', 'secret'].join('-'),
    ['over', 'ride@secret'].join('-'),
  ])('redacts credentials %s in a toolbox URL override from inspection only', async (secret) => {
    // Given
    const { sandbox } = fixture(`https://user:${secret}@proxy.example/toolbox/sbx/`)
    // When
    const endpoint = await sandbox.mcp.endpoint()
    // Then: inspection hides them, an '@' in them included; the URL a
    // framework is given keeps them.
    for (const part of secret.split('@')) expect(inspect(endpoint)).not.toContain(part)
    expect(inspect(endpoint)).toContain('https://[REDACTED]@proxy.example/toolbox/sbx/mcp')
    expect(endpoint.url).toBe(`https://user:${secret}@proxy.example/toolbox/sbx/mcp`)
  })

  it('requires internal construction of the MCP namespace', () => {
    // Given / When / Then
    expect(() => Reflect.construct(SandboxMcpService, [undefined, {}])).toThrow(TypeError)
  })
})
