/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { createHttpClient } from '../src/v2/http'

// The SDK's adapter calls a request's `daytona.onSend` as it goes on the
// wire: the batched reads time their rounds from it.
it('calls onSend once, before the server sees the request', async () => {
  const events: string[] = []
  const server = createServer((_request, response) => {
    events.push('server')
    response.setHeader('Content-Type', 'application/json')
    response.end('{"sandboxes":[]}')
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  try {
    const { port } = server.address() as AddressInfo
    const api = createHttpClient(`http://127.0.0.1:${port}`, 'key')
    const config = { params: {}, daytona: { onSend: () => { events.push('sent') } } }
    await api.get('/sandboxes/batch-wait', config)
    expect(events).toEqual(['sent', 'server'])
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()))
  }
})
