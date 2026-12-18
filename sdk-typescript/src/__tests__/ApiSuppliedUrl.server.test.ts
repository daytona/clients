// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as http from 'http'
import type { AddressInfo } from 'net'

import type { Sandbox as SandboxDto, SandboxApi } from '@daytona/api-client'
import { Configuration } from '@daytona/toolbox-api-client'

import { Daytona } from '../Daytona'
import { Sandbox } from '../Sandbox'
import {
  REDIRECT_NOT_FOLLOWED_MESSAGE,
  REFUSED_BUILD_LOGS_URL_MESSAGE,
  REFUSED_TOOLBOX_URL_MESSAGE,
  apiSuppliedUrlAllowed,
  buildLogsFollowUrl,
  fetchBuildLogs,
  isUnfollowedRedirect,
} from '../utils/ApiSuppliedUrl'
import type { EventSubscriptionManager } from '../utils/EventSubscriptionManager'

const API_KEY = 'test-key-not-a-secret'
const PUBLIC_HTTP = 'http://192.0.2.1/toolbox'

type Recorded = { method?: string; url?: string; authorization?: string }
type Server = { url: string; requests: Recorded[]; close: () => Promise<void> }

/** A loopback server that records each request and answers with `respond`. */
function startServer(respond: (req: http.IncomingMessage, res: http.ServerResponse) => void): Promise<Server> {
  const requests: Recorded[] = []
  const server = http.createServer((req, res) => {
    requests.push({ method: req.method, url: req.url, authorization: req.headers.authorization })
    respond(req, res)
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address() as AddressInfo
      resolve({
        url: `http://127.0.0.1:${port}`,
        requests,
        close: () =>
          new Promise((done) => {
            server.closeAllConnections()
            server.close(() => done())
          }),
      })
    })
  })
}

const json = (body: unknown) => (_req: http.IncomingMessage, res: http.ServerResponse) => {
  res.writeHead(200, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify(body))
}

const redirectTo = (location: string) => (_req: http.IncomingMessage, res: http.ServerResponse) => {
  res.writeHead(302, { Location: location })
  res.end()
}

function sandboxWith(toolboxProxyUrl: string, apiUrl = 'https://app.daytona.example/api'): Sandbox {
  const dto = {
    id: 'sb-1',
    name: 'sandbox-one',
    organizationId: 'org-1',
    user: 'daytona',
    env: {},
    labels: {},
    public: false,
    target: 'us',
    cpu: 1,
    gpu: 0,
    memory: 1,
    disk: 1,
    state: 'started',
    nodeCount: 1,
    toolboxProxyUrl,
  } as unknown as SandboxDto
  const sandboxApi = {
    configuration: { basePath: apiUrl },
    getSandboxSigningKey: async () => ({ data: 'signing-key' }),
  } as unknown as SandboxApi
  return new Sandbox(
    dto,
    new Configuration({ basePath: apiUrl, baseOptions: { headers: { Authorization: `Bearer ${API_KEY}` } } }),
    Daytona.createAxiosInstance(),
    sandboxApi,
    async () => undefined,
    {} as EventSubscriptionManager,
  )
}

async function failure(promise: Promise<unknown>): Promise<Error> {
  return promise.then(
    () => {
      throw new Error('expected a failure')
    },
    (error: unknown) => error as Error,
  )
}

describe('apiSuppliedUrlAllowed', () => {
  it.each([
    ['https://proxy.app.daytona.io/toolbox', 'https://app.daytona.io/api', true],
    ['HTTPS://proxy.example/toolbox', 'https://api.example', true],
    ['https://bücher.example/toolbox', 'https://api.example', true],
    ['https://www.bücher.de/p', 'https://api.example', true],
    ['https://sub.例え.jp/p', 'https://api.example', true],
    ['https://storage.пример.рф/p', 'https://api.example', true],
    ['https://例え。jp/p', 'https://api.example', true],
    ['https://例え．jp/p', 'https://api.example', true],
    ['http://www.bücher.de/p', 'http://api.internal', true],
    ['https://xn--bcher-kva.example/toolbox', 'https://api.example', true],
    ['http://bücher.example/toolbox', 'https://api.example', false],
    ['http://127.0.0.1:4000/toolbox', 'https://api.example', true],
    ['http://localhost:4000/toolbox', 'https://api.example', true],
    ['http://LOCALHOST/toolbox', 'https://api.example', true],
    ['http://[::1]:4000/toolbox', 'https://api.example', true],
    ['http://192.0.2.1/toolbox', 'http://api.internal:3000/api', true],
    ['http://192.0.2.1/toolbox', 'https://api.example', false],
    ['http://192.0.2.1/toolbox', undefined, false],
    ['http://127.1/toolbox', 'https://api.example', false],
    ['http://localhost.example.com/toolbox', 'https://api.example', false],
    ['http://127.0.0.1@192.0.2.1/toolbox', 'https://api.example', false],
    ['http://127.0.0.2:4000\\@127.0.0.1/toolbox', 'https://api.example', false],
    ['http://evil.example\\@127.0.0.1/toolbox', 'https://api.example', false],
    ['http://127.0.0.1\\@evil.example/toolbox', 'https://api.example', false],
    ['https://evil.example\\@proxy.example/toolbox', 'https://api.example', false],
    ['http://127.0.0.1:4000/tool\\box', 'https://api.example', false],
    ['http://evil.example\\@127.0.0.1/toolbox', 'http://api.internal', false],
    ['ws://proxy.example/toolbox', 'https://api.example', false],
    ['ftp://proxy.example/toolbox', 'https://api.example', false],
    [' https://proxy.example/toolbox', 'https://api.example', false],
    ['https://proxy.example/tool\nbox', 'https://api.example', false],
    ['https:///toolbox', 'https://api.example', false],
    ['/toolbox', 'https://api.example', false],
    ['', 'https://api.example', false],
  ])('%j with API URL %j -> %s', (url, apiUrl, expected) => {
    expect(apiSuppliedUrlAllowed(url, apiUrl)).toBe(expected)
  })
})

describe('build logs URL', () => {
  it('refuses a plain http URL for a public host without naming it', () => {
    expect(() => buildLogsFollowUrl('http://192.0.2.1/logs', 'https://app.daytona.io/api')).toThrow(
      REFUSED_BUILD_LOGS_URL_MESSAGE,
    )
  })

  it('accepts https, loopback http and http under an http API URL', () => {
    expect(buildLogsFollowUrl('https://proxy.example/logs', 'https://api.example')).toBe(
      'https://proxy.example/logs?follow=true',
    )
    expect(buildLogsFollowUrl('http://127.0.0.1:9/logs', 'https://api.example')).toBe(
      'http://127.0.0.1:9/logs?follow=true',
    )
    expect(buildLogsFollowUrl('http://192.0.2.1/logs', 'http://api.internal')).toBe('http://192.0.2.1/logs?follow=true')
  })

  it('streams from a loopback URL with the credential', async () => {
    const logs = await startServer((_req, res) => res.end('line one\n'))
    try {
      const response = await fetchBuildLogs(buildLogsFollowUrl(`${logs.url}/logs`, 'https://api.example'), {
        Authorization: `Bearer ${API_KEY}`,
      })
      expect(await response.text()).toBe('line one\n')
      expect(logs.requests).toEqual([{ method: 'GET', url: '/logs?follow=true', authorization: `Bearer ${API_KEY}` }])
    } finally {
      await logs.close()
    }
  })

  it('does not follow a redirect', async () => {
    const elsewhere = await startServer((_req, res) => res.end('moved'))
    const logs = await startServer(redirectTo(`${elsewhere.url}/elsewhere`))
    try {
      const error = await failure(
        fetchBuildLogs(`${logs.url}/logs?follow=true`, { Authorization: `Bearer ${API_KEY}` }),
      )
      expect(error.message).toBe(REDIRECT_NOT_FOLLOWED_MESSAGE)
      expect(logs.requests).toHaveLength(1)
      expect(elsewhere.requests).toHaveLength(0)
    } finally {
      await logs.close()
      await elsewhere.close()
    }
  })
})

describe('toolbox URL', () => {
  it('refuses a plain http toolbox URL for a public host before any request', async () => {
    const sandbox = sandboxWith(PUBLIC_HTTP)

    // The handle and its metadata stay usable.
    expect(sandbox.id).toBe('sb-1')
    const [node] = sandbox.nodes
    if (!node) throw new Error('expected a node handle')
    const errors = [
      await failure(sandbox.fs.listFiles('/')),
      await failure(
        sandbox.process.getSessionCommandLogs(
          'session',
          'command',
          () => undefined,
          () => undefined,
        ),
      ),
      await failure(sandbox.downloadUrl('/file.txt')),
      await failure(sandbox.codeInterpreter.runCode('print(1)')),
      await failure(node.fs.listFiles('/')),
    ]
    for (const error of errors) {
      expect(error.message).toContain(REFUSED_TOOLBOX_URL_MESSAGE)
      expect(error.message).not.toContain('192.0.2.1')
      expect(error.message).not.toContain(API_KEY)
    }
  })

  it('sends toolbox calls to a loopback http URL with the credential', async () => {
    const toolbox = await startServer(json([]))
    try {
      const sandbox = sandboxWith(`${toolbox.url}/toolbox`)
      await expect(sandbox.fs.listFiles('/')).resolves.toEqual([])
      expect(toolbox.requests).toHaveLength(1)
      expect(toolbox.requests[0]?.url).toMatch(/^\/toolbox\/sb-1\/files/)
      expect(toolbox.requests[0]?.authorization).toBe(`Bearer ${API_KEY}`)
    } finally {
      await toolbox.close()
    }
  })

  it('uses an https toolbox URL', async () => {
    // Nothing listens there: the call fails to connect, not with the refusal.
    const error = await failure(sandboxWith('https://127.0.0.1:1/toolbox').fs.listFiles('/'))
    expect(error.message).not.toContain(REFUSED_TOOLBOX_URL_MESSAGE)
  })

  it('uses any http toolbox URL when the API URL is http', async () => {
    await expect(sandboxWith(PUBLIC_HTTP, 'http://api.internal/api').downloadUrl('/file.txt')).resolves.toMatch(
      /^http:\/\/192\.0\.2\.1\/toolbox\/sb-1\/files\/download\?/,
    )
  })

  it('refuses a toolbox URL the API changes to plain http on refresh', async () => {
    const toolbox = await startServer(json([]))
    try {
      const sandbox = sandboxWith(`${toolbox.url}/toolbox`)
      await sandbox.fs.listFiles('/')
      ;(sandbox as unknown as { processSandboxDto(dto: unknown): void }).processSandboxDto({
        id: 'sb-1',
        state: 'started',
        nodeCount: 1,
        toolboxProxyUrl: PUBLIC_HTTP,
      })
      const error = await failure(sandbox.fs.listFiles('/'))
      expect(error.message).toContain(REFUSED_TOOLBOX_URL_MESSAGE)
      expect(toolbox.requests).toHaveLength(1)
    } finally {
      await toolbox.close()
    }
  })

  it('does not follow a redirect from the toolbox', async () => {
    const elsewhere = await startServer(json([]))
    const toolbox = await startServer(redirectTo(`${elsewhere.url}/elsewhere`))
    try {
      const error = await failure(sandboxWith(`${toolbox.url}/toolbox`).fs.listFiles('/'))
      expect(error).toBeInstanceOf(Error)
      expect(toolbox.requests).toHaveLength(1)
      expect(elsewhere.requests).toHaveLength(0)
    } finally {
      await toolbox.close()
      await elsewhere.close()
    }
  })
})

describe('API requests', () => {
  it('do not follow a redirect', async () => {
    const elsewhere = await startServer(json({ id: 'sb-1' }))
    const api = await startServer(redirectTo(`${elsewhere.url}/elsewhere`))
    try {
      const daytona = new Daytona({ apiKey: API_KEY, apiUrl: `${api.url}/api`, target: 'us' })
      const error = await failure(daytona.get('sb-1'))
      expect(error).toBeInstanceOf(Error)
      expect(api.requests).toHaveLength(1)
      expect(api.requests[0]?.authorization).toBe(`Bearer ${API_KEY}`)
      expect(elsewhere.requests).toHaveLength(0)
    } finally {
      await api.close()
      await elsewhere.close()
    }
  })
})

/** What a browser's fetch returns for a `redirect: 'manual'` request answered with a redirect. */
function opaqueRedirect(): Response {
  return {
    type: 'opaqueredirect',
    status: 0,
    statusText: '',
    ok: false,
    redirected: false,
    url: '',
    headers: new Headers(),
    body: null,
    bodyUsed: false,
    text: async () => '',
    json: async () => undefined,
    arrayBuffer: async () => new ArrayBuffer(0),
    blob: async () => new Blob([]),
    clone: () => opaqueRedirect(),
  } as unknown as Response
}

describe('an unfollowed redirect in browsers', () => {
  it('is a redirect for isUnfollowedRedirect, by type or by status 0', () => {
    expect(isUnfollowedRedirect(opaqueRedirect())).toBe(true)
    expect(isUnfollowedRedirect({ type: 'basic', status: 0 } as Response)).toBe(true)
    expect(isUnfollowedRedirect({ type: 'basic', status: 302 } as Response)).toBe(true)
    expect(isUnfollowedRedirect({ type: 'basic', status: 200 } as Response)).toBe(false)
    expect(isUnfollowedRedirect({ type: 'cors', status: 404 } as Response)).toBe(false)
  })

  it('rejects an API or toolbox request through the fetch adapter instead of resolving it', async () => {
    const requests: Request[] = []
    const fetchStub = async (input: Request) => {
      requests.push(input)
      return opaqueRedirect()
    }

    const error = await failure(
      Daytona.createAxiosInstance().get('https://proxy.example/toolbox/sb-1/files', {
        // The adapter browsers get: axios' fetch adapter, driven with a stubbed fetch.
        adapter: 'fetch',
        env: { fetch: fetchStub as unknown as typeof fetch },
      }),
    )

    expect(error.message).toBe(REDIRECT_NOT_FOLLOWED_MESSAGE)
    expect(requests).toHaveLength(1)
    expect(requests[0]?.redirect).toBe('manual')
  })

  it('rejects the build log stream on an opaque redirect', async () => {
    const realFetch = global.fetch
    global.fetch = (async () => opaqueRedirect()) as typeof fetch
    try {
      await expect(fetchBuildLogs('https://proxy.example/logs?follow=true', {})).rejects.toThrow(
        REDIRECT_NOT_FOLLOWED_MESSAGE,
      )
    } finally {
      global.fetch = realFetch
    }
  })
})
