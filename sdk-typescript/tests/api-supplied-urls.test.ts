/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// URLs the API returns (the toolbox proxy URL, the pre-signed file and MCP
// URLs built on it, build-context part URLs) are used over https only, with
// plain http for a loopback host or under a plain http API URL. Same cases as
// the Python and Go twins.

import axios from 'axios'
import type { AxiosInstance, InternalAxiosRequestConfig } from 'axios'
import { createServer } from 'node:http'
import type { Server } from 'node:http'
import { once } from 'node:events'
import { Sandbox } from '../src/v2/Sandbox.js'
import { INTERNAL } from '../src/v2/internal.js'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'
import { apiSuppliedUrlAllowed } from '../src/v2/apiSuppliedUrl.js'
import { contextUploadRuntime, uploadBuildContext } from '../src/v2/contextUpload.js'

const HTTPS_API = 'https://api.invalid'
const PUBLIC = '192.0.2.1'
const SIGNATURE = ['sig', 'value'].join('-')
const TOKEN = ['sandbox', 'token', 'fixture'].join('-')

describe('apiSuppliedUrlAllowed', () => {
  test.each([
    [`https://${PUBLIC}/proxy`, HTTPS_API, true],
    ['https://storage.invalid:8443/part?sig=1', HTTPS_API, true],
    [`http://${PUBLIC}/proxy`, HTTPS_API, false],
    [`HTTP://${PUBLIC}/proxy`, HTTPS_API, false],
    ['http://127.0.0.1:8080/proxy', HTTPS_API, true],
    ['http://localhost/proxy', HTTPS_API, true],
    ['http://LOCALHOST:1/proxy', HTTPS_API, true],
    ['http://[::1]:9/proxy', HTTPS_API, true],
    [`http://127.0.0.1@${PUBLIC}/proxy`, HTTPS_API, false],
    ['http://localhost.invalid/proxy', HTTPS_API, false],
    [`http://${PUBLIC}/proxy`, 'http://api.internal:3000', true],
    [`ftp://${PUBLIC}/proxy`, 'http://api.internal', false],
    ['ws://127.0.0.1/proxy', HTTPS_API, false],
    // Checked exactly as given: surrounding spaces, control characters and a
    // missing host are refused, whatever the scheme.
    ['https://storage.invalid/part ', HTTPS_API, false],
    [' https://storage.invalid/part', HTTPS_API, false],
    ['https://storage.invalid/part\t', HTTPS_API, false],
    ['\thttps://storage.invalid/part', HTTPS_API, false],
    ['https://storage.invalid/pa\nrt', HTTPS_API, false],
    ['https://storage.invalid/part\x7f', HTTPS_API, false],
    ['https://', HTTPS_API, false],
    ['https:///part', HTTPS_API, false],
    ['http:/part', 'http://api.internal', false],
    ['https://user@/part', HTTPS_API, false],
    ['https://:443/part', HTTPS_API, false],
    // A backslash anywhere: URL parsers disagree on the host of such a URL.
    ['http://127.0.0.2:4000\\@127.0.0.1/proxy', HTTPS_API, false],
    ['http://evil.invalid\\@127.0.0.1/proxy', HTTPS_API, false],
    ['http://evil.invalid\\@127.0.0.1/proxy', 'http://api.internal', false],
    [`http://127.0.0.1\\@${PUBLIC}/proxy`, HTTPS_API, false],
    ['https://evil.invalid\\@storage.invalid/part', HTTPS_API, false],
    ['http://127.0.0.1:4000/pro\\xy', HTTPS_API, false],
    ['https://storage.invalid/part?sig=a\\b', HTTPS_API, false],
    // The loopback exception needs a URL the HTTP client reads with the same host.
    ['http://localhost:abc/proxy', HTTPS_API, false],
    // Any https host, an internationalized label anywhere in it included.
    ['https://www.b\u00fccher.invalid/part', HTTPS_API, true],
    ['https://storage.\u043f\u0440\u0438\u043c\u0435\u0440.invalid/part', HTTPS_API, true],
    ['https://xn--bcher-kva.invalid/part', HTTPS_API, true],
  ])('%s under %s -> %s', (url, apiUrl, allowed) => {
    expect(apiSuppliedUrlAllowed(url, apiUrl)).toBe(allowed)
  })
})

interface Recorded { readonly method?: string; readonly url?: string }

/** An API instance on `baseURL` that answers the signing route and the token mint, recording every request. */
function api(baseURL: string): { readonly instance: AxiosInstance; readonly requests: Recorded[] } {
  const requests: Recorded[] = []
  const instance = axios.create({
    baseURL,
    adapter: async (config: InternalAxiosRequestConfig) => {
      requests.push({ method: config.method, url: config.url })
      const data = config.url?.endsWith('/files/sign')
        ? { signature: SIGNATURE, expires_at: '2030-01-01T00:00:00Z' }
        : { access_token: TOKEN, token_type: 'Bearer', expires_at: '2030-01-01T00:00:00Z', operations: ['toolbox:exec', 'toolbox:fs'], ports: [] }
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    },
  })
  return { instance, requests }
}

function sandbox(apiInstance: AxiosInstance, toolboxProxyUrl: string, toolboxUrl?: string): Sandbox {
  return new Sandbox(INTERNAL, {
    sandbox: { id: 'sbx', status: 'running', class: 'linux', toolbox_proxy_url: toolboxProxyUrl } as never,
    api: apiInstance,
    apiKey: ['api', 'key', 'fixture'].join('-'),
    requestTimeout: 2_000,
    // No access token up front: the handle mints one, so a credential
    // resolved for a refused URL would show in the API's recorded requests.
    options: { toolboxUrlFromApi: true, ...(toolboxUrl === undefined ? {} : { toolboxUrl }) },
  })
}

// The refusal messages, written out: the Python and Go tests hold the same text.
const TOOLBOX_REFUSAL = "the toolbox URL the API returned for this sandbox is not a usable https URL; plain http is accepted only for a loopback host or when the client's API URL uses http"
const PART_REFUSAL = "build context upload response has a part URL that is not a usable https URL; plain http is accepted only for a loopback host or when the client's API URL uses http"

function expectRefusal(error: unknown, expected: string = TOOLBOX_REFUSAL): void {
  expect(error).toBeInstanceOf(BadRequestError)
  expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  const message = (error as Error).message
  expect(message).toBe(expected)
  expect(message).not.toContain(PUBLIC)
  expect(message).not.toContain(TOKEN)
}

describe('toolbox URL from the API', () => {
  test('plain http to a public host under an https API is refused before any request', async () => {
    // Given an https API that returned a plain http toolbox URL for a public host.
    const { instance, requests } = api(HTTPS_API)
    const handle = sandbox(instance, `http://${PUBLIC}/proxy`)
    // When the toolbox, a signed file URL and the MCP endpoint are used.
    const failures = await Promise.all([
      handle.fs.readText('/a').catch((error: unknown) => error),
      handle.fs.presignedDownloadUrl('/a').catch((error: unknown) => error),
      handle.mcp.endpoint().catch((error: unknown) => error),
    ])
    // Then each is refused, naming neither the URL nor a credential, the
    // handle's metadata stays readable and the API was not called either.
    for (const failure of failures) expectRefusal(failure)
    expect(handle.id).toBe('sbx')
    expect(requests).toEqual([])
  })

  test.each(['', '/'])('an empty toolboxUrl %j selects the API URL and its check', async (toolboxUrl) => {
    const { instance, requests } = api(HTTPS_API)
    const failure = await sandbox(instance, `http://${PUBLIC}/proxy`, toolboxUrl).fs.presignedDownloadUrl('/a').catch((error: unknown) => error)
    expectRefusal(failure)
    expect(requests).toEqual([])
  })

  test.each([
    [HTTPS_API, `https://${PUBLIC}/proxy`, undefined, `https://${PUBLIC}/proxy/sbx/files/download`],
    [HTTPS_API, 'http://127.0.0.1:9/proxy', undefined, 'http://127.0.0.1:9/proxy/sbx/files/download'],
    ['http://api.invalid', `http://${PUBLIC}/proxy`, undefined, `http://${PUBLIC}/proxy/sbx/files/download`],
    // A caller's own toolboxUrl is used as given.
    [HTTPS_API, `https://${PUBLIC}/proxy`, `http://${PUBLIC}/sandboxes/sbx`, `http://${PUBLIC}/sandboxes/sbx/files/download`],
  ])('under %s, %s (override %s) signs links on %s', async (apiUrl, toolboxProxyUrl, toolboxUrl, link) => {
    const { instance, requests } = api(apiUrl)
    const url = await sandbox(instance, toolboxProxyUrl, toolboxUrl).fs.presignedDownloadUrl('/a')
    expect(url.startsWith(`${link}?`)).toBe(true)
    expect(requests).toEqual([{ method: 'post', url: '/sandboxes/sbx/files/sign' }])
  })

  describe('over loopback http', () => {
    let server: Server
    let port: number
    let paths: string[]
    let authorizations: Array<string | undefined>

    beforeEach(async () => {
      paths = []
      authorizations = []
      server = createServer((request, response) => {
        paths.push(request.url ?? '')
        authorizations.push(request.headers.authorization)
        response.writeHead(200, { 'Content-Type': 'application/octet-stream' })
        response.end('hello')
      })
      server.listen(0, '127.0.0.1')
      await once(server, 'listening')
      port = (server.address() as { port: number }).port
    })

    afterEach(async () => {
      server.close()
      await once(server, 'close')
    })

    test('the toolbox is called with a minted token', async () => {
      const { instance, requests } = api(HTTPS_API)
      await expect(sandbox(instance, `http://127.0.0.1:${port}/proxy`).fs.readText('/a')).resolves.toBe('hello')
      expect(paths).toEqual(['/proxy/sbx/files/download?path=%2Fa'])
      expect(requests).toEqual([{ method: 'post', url: '/sandboxes/sbx/access-token' }])
      // The toolbox received the token the mint answered with.
      expect(authorizations).toEqual([`Bearer ${TOKEN}`])
    })
  })
})

describe('build-context part URLs', () => {
  const original = contextUploadRuntime.fetch
  afterEach(() => { contextUploadRuntime.fetch = original })

  function declaringApi(baseURL: string, partUrl: string): { readonly instance: AxiosInstance; readonly requests: Recorded[] } {
    const requests: Recorded[] = []
    const instance = axios.create({
      baseURL,
      adapter: async (config: InternalAxiosRequestConfig) => {
        requests.push({ method: config.method, url: config.url })
        const data = config.url === '/build-contexts'
          ? { id: 'upload-1', state: 'uploading', region_id: 'region-c', parts: [{ part_number: 1, bytes: 3, url: partUrl }] }
          : { id: 'upload-1', state: 'ready', region_id: 'region-c', parts: [] }
        return { config, status: 200, statusText: 'OK', headers: {}, data }
      },
    })
    return { instance, requests }
  }

  test('plain http to a public host under an https API is refused before any part', async () => {
    const puts: string[] = []
    contextUploadRuntime.fetch = async (input) => {
      puts.push(input)
      return new Response(null, { status: 200 })
    }
    const partUrl = `http://${PUBLIC}/part/1?${SIGNATURE}`
    const { instance, requests } = declaringApi(HTTPS_API, partUrl)
    const failure = await uploadBuildContext(instance, new Uint8Array([1, 2, 3]), { dockerfile: 'Dockerfile' }).catch((error: unknown) => error)
    expectRefusal(failure, PART_REFUSAL)
    expect((failure as Error).message).not.toContain(SIGNATURE)
    expect(puts).toEqual([])
    expect(requests).toEqual([{ method: 'post', url: '/build-contexts' }])
  })

  test.each(['http://127.0.0.1:9/part/1', 'https://storage.invalid/part/1', 'http://[::1]:9/part/1'])('%s is uploaded', async (partUrl) => {
    const puts: string[] = []
    contextUploadRuntime.fetch = async (input) => {
      puts.push(input)
      return new Response(null, { status: 200 })
    }
    const { instance, requests } = declaringApi(HTTPS_API, partUrl)
    await expect(uploadBuildContext(instance, new Uint8Array([1, 2, 3]), { dockerfile: 'Dockerfile' })).resolves.toEqual({ id: 'upload-1', regionId: 'region-c' })
    expect(puts).toEqual([partUrl])
    expect(requests.map((request) => request.url)).toEqual(['/build-contexts', '/build-contexts/upload-1/complete'])
  })
})
