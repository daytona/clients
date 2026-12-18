// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Requests from runtimes without Node's http module (browsers, Deno, serverless) follow no redirect.

import * as http from 'http'
import type { AddressInfo } from 'net'

type Server = { url: string; hits: () => number; close: () => Promise<void> }

function startServer(respond: (res: http.ServerResponse) => void): Promise<Server> {
  let hits = 0
  const server = http.createServer((req, res) => {
    hits++
    req.resume()
    respond(res)
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address() as AddressInfo
      resolve({
        url: `http://127.0.0.1:${port}`,
        hits: () => hits,
        close: () =>
          new Promise((done) => {
            server.closeAllConnections()
            server.close(() => done())
          }),
      })
    })
  })
}

async function redirectPair(): Promise<{ origin: Server; elsewhere: Server }> {
  const elsewhere = await startServer((res) => {
    res.writeHead(200, { 'Content-Type': 'application/json' })
    res.end('[]')
  })
  const origin = await startServer((res) => {
    res.writeHead(302, { Location: `${elsewhere.url}/elsewhere` })
    res.end()
  })
  return { origin, elsewhere }
}

describe('API and toolbox requests where XMLHttpRequest exists', () => {
  const realXhr = (globalThis as { XMLHttpRequest?: unknown }).XMLHttpRequest
  let xhrOpened = 0

  beforeEach(() => {
    xhrOpened = 0
    // axios picks its XMLHttpRequest adapter whenever the global exists, as in a browser; that adapter
    // follows redirects whatever maxRedirects says.
    ;(globalThis as { XMLHttpRequest?: unknown }).XMLHttpRequest = class {
      open(): void {
        xhrOpened++
        throw new Error('XMLHttpRequest must not be used')
      }
    }
  })

  afterEach(() => {
    ;(globalThis as { XMLHttpRequest?: unknown }).XMLHttpRequest = realXhr
  })

  it('never use the XMLHttpRequest adapter and do not follow a redirect', async () => {
    const { origin, elsewhere } = await redirectPair()
    try {
      let createAxiosInstance: () => import('axios').AxiosInstance = () => {
        throw new Error('not loaded')
      }
      jest.isolateModules(() => {
        createAxiosInstance = require('../Daytona').Daytona.createAxiosInstance
      })

      const error = await createAxiosInstance()
        .get(`${origin.url}/api/sandbox`)
        .then(
          () => undefined,
          (e: unknown) => e,
        )

      expect(error).toBeInstanceOf(Error)
      expect(xhrOpened).toBe(0)
      expect(origin.hits()).toBe(1)
      expect(elsewhere.hits()).toBe(0)
    } finally {
      await origin.close()
      await elsewhere.close()
    }
  })
})

describe('FileSystem.uploadFiles in a runtime without streaming uploads', () => {
  it('rejects a redirect instead of reporting success', async () => {
    const { origin, elsewhere } = await redirectPair()
    try {
      let errorMessage: string | undefined
      let upload: () => Promise<void> = async () => undefined
      jest.isolateModules(() => {
        jest.doMock('../utils/Runtime', () => ({
          ...jest.requireActual('../utils/Runtime'),
          RUNTIME: 'deno',
        }))

        const { FileSystem } = require('../FileSystem')
        const { Configuration } = require('@daytona/toolbox-api-client')
        const { REDIRECT_NOT_FOLLOWED_MESSAGE } = require('../utils/ApiSuppliedUrl')

        errorMessage = REDIRECT_NOT_FOLLOWED_MESSAGE
        const config = new Configuration({ basePath: `${origin.url}/toolbox/sb-1`, baseOptions: { headers: {} } })
        const fs = new FileSystem(config, {})
        upload = () => fs.uploadFiles([{ source: Buffer.from('data'), destination: '/tmp/file' }])
      })

      await expect(upload()).rejects.toThrow(errorMessage)
      expect(origin.hits()).toBe(1)
      expect(elsewhere.hits()).toBe(0)
    } finally {
      await origin.close()
      await elsewhere.close()
    }
  })
})
