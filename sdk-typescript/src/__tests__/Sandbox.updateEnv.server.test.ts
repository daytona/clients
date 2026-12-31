// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as http from 'http'
import type { AddressInfo } from 'net'

import { Configuration, type Sandbox as SandboxDto, type SandboxApi } from '@daytona/api-client'

import { Daytona } from '../Daytona'
import { Sandbox } from '../Sandbox'
import { DaytonaBadRequestError } from '../errors/DaytonaError'
import type { EventSubscriptionManager } from '../utils/EventSubscriptionManager'

type RecordedRequest = { method?: string; url?: string; contentType?: string; body: string }

/** Loopback toolbox endpoint: records each request and answers with a canned JSON response. */
function startToolboxServer(
  status: number,
  body: object,
): Promise<{ url: string; requests: RecordedRequest[]; close: () => Promise<void> }> {
  const requests: RecordedRequest[] = []
  const server = http.createServer((req, res) => {
    const chunks: Buffer[] = []
    req.on('data', (chunk: Buffer) => chunks.push(chunk))
    req.on('end', () => {
      requests.push({
        method: req.method,
        url: req.url,
        contentType: req.headers['content-type'],
        body: Buffer.concat(chunks).toString('utf8'),
      })
      res.writeHead(status, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(body))
    })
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

const sandboxFor = (toolboxProxyUrl: string): Sandbox => {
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
    toolboxProxyUrl,
  } as SandboxDto
  return new Sandbox(
    dto,
    new Configuration({ basePath: 'http://127.0.0.1:1/api', baseOptions: { headers: {} } }),
    Daytona.createAxiosInstance(),
    {} as SandboxApi,
    async () => undefined,
    {} as EventSubscriptionManager,
  )
}

describe('Sandbox.updateEnv over HTTP', () => {
  it('sends the set and unset values as a JSON body', async () => {
    const server = await startToolboxServer(200, { message: 'Environment updated successfully' })
    try {
      const sandbox = sandboxFor(`${server.url}/toolbox`)

      await expect(sandbox.updateEnv({ NODE_ENV: 'production' }, { unset: ['DEBUG'] })).resolves.toBeUndefined()

      expect(server.requests).toHaveLength(1)
      const [request] = server.requests
      expect(request.method).toBe('POST')
      expect(request.url).toBe('/toolbox/sb-1/env')
      expect(request.contentType).toMatch(/^application\/json/)
      expect(JSON.parse(request.body)).toEqual({ set: { NODE_ENV: 'production' }, unset: ['DEBUG'] })
    } finally {
      await server.close()
    }
  })

  it('maps an HTTP error to the SDK error type', async () => {
    const server = await startToolboxServer(400, { message: 'invalid request body', code: 'INVALID_REQUEST_BODY' })
    try {
      const sandbox = sandboxFor(`${server.url}/toolbox`)

      await expect(sandbox.updateEnv({ NODE_ENV: 'production' })).rejects.toBeInstanceOf(DaytonaBadRequestError)

      expect(server.requests[0].contentType).toMatch(/^application\/json/)
    } finally {
      await server.close()
    }
  })
})
