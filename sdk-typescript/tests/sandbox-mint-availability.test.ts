/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createHttpClient } from '../src/v2/http'
import { createSandbox } from './helpers/sandbox'
import { startFakeApi } from './networkPolicyTestServer'

it.each([404, 405, 501])('fails the toolbox call on a mint answering %i and mints again on the next one', async (status) => {
  // Given a mint failure followed by a successful mint.
  const api = await startFakeApi([
    { status, body: { message: 'mint unavailable' } },
    { status: 200, body: { access_token: 'minted-bearer', expires_at: '2040-01-01T00:00:00Z', token_type: 'Bearer', operations: [] } },
    { status: 200, body: { items: [] } },
  ])
  const sandbox = createSandbox('sandbox', createHttpClient(api.url, 'key'), undefined, 'key', undefined, { toolboxUrl: `${api.url}/toolbox` })
  try {
    // When the first toolbox request needs a bearer.
    await expect(sandbox.fs.list('/')).rejects.toMatchObject({ statusCode: status })
    // And another one follows.
    await sandbox.fs.list('/')
    // Then the API key never reaches the toolbox route.
    const mint = ['POST', '/sandboxes/sandbox/access-token']
    const read = ['GET', '/toolbox/files']
    expect(api.requests.map((request) => [request.method, request.path.split('?')[0]])).toEqual([mint, mint, read])
    const reads = api.requests.filter((request) => request.method === 'GET')
    expect(reads.map((request) => request.headers.authorization)).toEqual(['Bearer minted-bearer'])
    expect(sandbox.accessToken).toBe('minted-bearer')
  } finally {
    await api.close()
  }
})
