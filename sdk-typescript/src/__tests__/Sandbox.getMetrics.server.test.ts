// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as http from 'http'
import type { AddressInfo } from 'net'

import { Configuration, type Sandbox as SandboxDto, type SandboxApi } from '@daytona/api-client'

import { Daytona } from '../Daytona'
import { Sandbox } from '../Sandbox'
import {
  DaytonaAuthenticationError,
  DaytonaNotFoundError,
  DaytonaRateLimitError,
  type DaytonaError,
} from '../errors/DaytonaError'
import { REFUSED_ANALYTICS_URL_MESSAGE } from '../utils/ApiSuppliedUrl'
import type { EventSubscriptionManager } from '../utils/EventSubscriptionManager'

type RecordedRequest = { method?: string; url?: string; authorization?: string }

/** Loopback Analytics API: records each request and answers with a canned JSON response. */
function startAnalyticsServer(
  status: number,
  body: object,
  headers: Record<string, string>,
): Promise<{ url: string; requests: RecordedRequest[]; close: () => Promise<void> }> {
  const requests: RecordedRequest[] = []
  const server = http.createServer((req, res) => {
    requests.push({ method: req.method, url: req.url, authorization: req.headers.authorization })
    res.writeHead(status, { 'Content-Type': 'application/json', ...headers })
    res.end(JSON.stringify(body))
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address() as AddressInfo
      resolve({
        url: `http://127.0.0.1:${port}`,
        requests,
        close: () => new Promise((done) => server.close(() => done())),
      })
    })
  })
}

const sandboxFor = (analyticsApiUrl: string, apiUrl = 'https://api.example/api'): Sandbox => {
  const dto = {
    nodes: [{ rank: 0, id: 'sb-1', state: 'started', incarnation: 1, cpu: 1, gpu: 0, memory: 1, disk: 1 }],
    topologyGeneration: 1,
    nodeCount: 1,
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
    kvm: false,
    networkBlockAll: false,
    createdAt: '2026-12-01T00:00:00Z',
    toolboxProxyUrl: 'http://127.0.0.1:1/toolbox',
  } as SandboxDto
  return new Sandbox(
    dto,
    new Configuration({
      basePath: 'http://127.0.0.1:1/api',
      baseOptions: { headers: { Authorization: 'Bearer test-key' } },
    }),
    Daytona.createAxiosInstance(),
    { configuration: { basePath: apiUrl } } as unknown as SandboxApi,
    async () => analyticsApiUrl,
    {} as EventSubscriptionManager,
  )
}

describe('Sandbox.getMetrics Analytics API errors', () => {
  it.each([
    [404, 'Sandbox not found', {}, DaytonaNotFoundError],
    [429, 'Daytona API rate limit exceeded', { 'Retry-After': '10' }, DaytonaRateLimitError],
    [401, 'Unauthorized', {}, DaytonaAuthenticationError],
  ] as const)('maps HTTP %i to its SDK error type', async (status, message, headers, errorClass) => {
    const server = await startAnalyticsServer(status, { message }, headers)
    try {
      const error = (await sandboxFor(server.url)
        .getMetrics()
        .then(() => undefined)
        .catch((e: unknown) => e)) as DaytonaError

      expect(error).toBeInstanceOf(errorClass)
      expect(error.statusCode).toBe(status)
      expect(error.message).toBe(message)
      for (const [key, value] of Object.entries(headers)) {
        expect(error.headers?.[key.toLowerCase()]).toBe(value)
      }
      expect(server.requests).toHaveLength(1)
      const [request] = server.requests
      expect(request.method).toBe('GET')
      expect(request.url).toMatch(/^\/organization\/org-1\/sandbox\/sb-1\/telemetry\/metrics\?/)
      expect(request.authorization).toBe('Bearer test-key')
    } finally {
      await server.close()
    }
  })
})

describe('Sandbox.getMetrics analytics API URL', () => {
  it('refuses a plain http URL before any request, naming neither the URL nor the credential', async () => {
    const error = (await sandboxFor('http://192.0.2.1/analytics')
      .getMetrics()
      .then(() => undefined)
      .catch((e: unknown) => e)) as DaytonaError

    expect(error.message).toBe(REFUSED_ANALYTICS_URL_MESSAGE)
    expect(error.message).not.toContain('192.0.2.1')
    expect(error.message).not.toContain('test-key')
  })

  it('accepts a plain http URL when the client API URL is plain http', async () => {
    const server = await startAnalyticsServer(200, [], {})
    try {
      // 127.1 reaches 127.0.0.1 but is not a loopback host as written, so only the http API URL admits it.
      const url = server.url.replace('127.0.0.1', '127.1')
      const refused = await sandboxFor(url)
        .getMetrics()
        .then(() => undefined)
        .catch((e: unknown) => e)
      expect((refused as DaytonaError).message).toBe(REFUSED_ANALYTICS_URL_MESSAGE)

      expect(await sandboxFor(url, 'http://api.internal/api').getMetrics()).toEqual([])
      expect(server.requests).toHaveLength(1)
    } finally {
      await server.close()
    }
  })

  it.each([302, 307])('does not follow a %i from the analytics API', async (status) => {
    const target = await startAnalyticsServer(200, [], {})
    const requests: RecordedRequest[] = []
    const redirecting = http.createServer((req, res) => {
      requests.push({ method: req.method, url: req.url })
      res.writeHead(status, { Location: `${target.url}/elsewhere` })
      res.end()
    })
    await new Promise<void>((done) => redirecting.listen(0, '127.0.0.1', () => done()))
    try {
      const { port } = redirecting.address() as AddressInfo
      const error = await sandboxFor(`http://127.0.0.1:${port}`)
        .getMetrics()
        .then(() => undefined)
        .catch((e: unknown) => e)

      expect(error).toBeDefined()
      expect(requests).toHaveLength(1)
      expect(target.requests).toHaveLength(0)
    } finally {
      await new Promise((done) => redirecting.close(() => done(undefined)))
      await target.close()
    }
  })
})
