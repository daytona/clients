/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { PlannedResponse } from './networkPolicyTestServer'

// The sandbox handle's SSH gateway host and port. Python's twin is
// tests/test_sandbox_ssh_gateway.py.

const GATEWAY = { ssh_gateway_host: 'ssh.example', ssh_gateway_port: 2222 }

const sandboxItem = (id: string, extra: Record<string, unknown> = {}) => ({
  id, class: 'linux', name: id, status: 'running', toolbox_proxy_url: 'https://proxy.example/sandbox-api',
  cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: 'r1', port_map: [], ...extra,
})
const detail = (extra: Record<string, unknown> = {}): PlannedResponse => ({ status: 200, body: sandboxItem('sbx', extra) })
const page = (items: readonly Record<string, unknown>[]): PlannedResponse => ({
  status: 200,
  body: { sandboxes: items, next_cursor: null, total: 1, total_relation: 'eq' },
})

async function withApi(responses: PlannedResponse[], run: (client: ReturnType<typeof clientAt>, api: Awaited<ReturnType<typeof startFakeApi>>) => Promise<void>): Promise<void> {
  const api = await startFakeApi(responses)
  const client = clientAt(api.url)
  try {
    await run(client, api)
  } finally {
    await client.close()
    await api.close()
  }
}

describe('sandbox SSH gateway', () => {
  it('a read exposes it and keeps it out of the JSON, with no further request', async () => {
    await withApi([detail(GATEWAY)], async (client, api) => {
      const sandbox = await client.v2.get('sbx')
      expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual(['ssh.example', 2222])
      expect(Object.keys(sandbox.toJSON()).filter((key) => key.toLowerCase().includes('ssh'))).toEqual([])
      expect(api.requests).toHaveLength(1)
    })
  })

  it.each([
    ['absent', {}],
    ['null', { ssh_gateway_host: null, ssh_gateway_port: null }],
    ['empty host', { ssh_gateway_host: '', ssh_gateway_port: null }],
    ['space host, port 0', { ssh_gateway_host: ' ', ssh_gateway_port: 0 }],
    ['tab host', { ssh_gateway_host: '\t', ssh_gateway_port: null }],
    ['separator host', { ssh_gateway_host: '\x1c', ssh_gateway_port: null }],
  ])('an %s gateway is undefined', async (_, fields) => {
    await withApi([detail(fields)], async (client) => {
      const sandbox = await client.v2.get('sbx')
      expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual([undefined, undefined])
    })
  })

  it.each([
    ['a blank host keeps its port', { ssh_gateway_host: ' ', ssh_gateway_port: 2222 }, [undefined, 2222]],
    ['port 0 keeps its host', { ssh_gateway_host: 'ssh.example', ssh_gateway_port: 0 }, ['ssh.example', undefined]],
    ['the int32 maximum is a port', { ssh_gateway_port: 2_147_483_647 }, [undefined, 2_147_483_647]],
  ])('reads the host and port independently: %s', async (_, fields, expected) => {
    await withApi([detail(fields)], async (client) => {
      const sandbox = await client.v2.get('sbx')
      expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual(expected)
    })
  })

  it('a create handle has none until a read', async () => {
    await withApi([
      { status: 200, body: { id: 'sbx', status: 'pending', name: 'n', toolbox_proxy_url: 'https://proxy.example/sandbox-api' } },
      detail(GATEWAY),
    ], async (client, api) => {
      const sandbox = await client.v2.create('img_1', { waitSeconds: 0 })
      expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual([undefined, undefined])
      expect(api.requests).toHaveLength(1)
      await sandbox.refreshData()
      expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual(['ssh.example', 2222])
    })
  })

  it('list and search pages carry it', async () => {
    await withApi([page([sandboxItem('a', GATEWAY)]), page([sandboxItem('b', GATEWAY)])], async (client) => {
      const listed = (await client.v2.list()).items[0]
      const found = (await client.v2.search({ q: 'b' })).items[0]
      for (const sandbox of [listed, found]) expect([sandbox?.sshGatewayHost, sandbox?.sshGatewayPort]).toEqual(['ssh.example', 2222])
    })
  })

  it('plain list fallback items carry it', async () => {
    await withApi([
      { status: 501, body: { code: 'SEARCH_NOT_CONFIGURED', message: 'search is not configured' } },
      { status: 200, body: { sandboxes: [sandboxItem('a', GATEWAY)], next_cursor: null } },
    ], async (client, api) => {
      const listed = (await client.v2.list()).items[0]
      expect(api.requests.map((request) => new URL(request.path, 'http://x').pathname)).toEqual(['/sandboxes/search', '/sandboxes'])
      expect([listed?.sshGatewayHost, listed?.sshGatewayPort]).toEqual(['ssh.example', 2222])
    })
  })

  it.each(['get', 'list', 'search'])('refuses a port above int32 on %s', async (read) => {
    const bad = sandboxItem('sbx', { ssh_gateway_host: 'ssh.example', ssh_gateway_port: 2_147_483_648 })
    await withApi([read === 'get' ? { status: 200, body: bad } : page([bad])], async (client) => {
      const call = read === 'get' ? client.v2.get('sbx') : read === 'list' ? client.v2.list() : client.v2.search({ q: 'sbx' })
      const error = await call.then(() => undefined, (caught: unknown) => caught)
      expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
      expect(String((error as Error).message)).toContain('ssh_gateway_port')
    })
  })

  it('a refresh replaces it', async () => {
    await withApi([detail(GATEWAY), detail({ ssh_gateway_host: 'ssh2.example', ssh_gateway_port: 2200 })], async (client) => {
      const sandbox = await client.v2.get('sbx')
      await sandbox.refreshData()
      expect([sandbox.sshGatewayHost, sandbox.sshGatewayPort]).toEqual(['ssh2.example', 2200])
    })
  })

  it.each([
    ['ssh_gateway_port', -1],
    ['ssh_gateway_port', 2_147_483_648],
    ['ssh_gateway_port', '2222'],
    ['ssh_gateway_port', 22.5],
    ['ssh_gateway_host', 7],
  ])('refuses a malformed %s (%p) naming the field', async (field, value) => {
    await withApi([detail({ [field]: value })], async (client) => {
      const error = await client.v2.get('sbx').then(() => undefined, (caught: unknown) => caught)
      expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
      expect(String((error as Error).message)).toContain(field)
    })
  })
})
