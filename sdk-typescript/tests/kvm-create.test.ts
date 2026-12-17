/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ImageBuilder } from '../src/v2/index'
import type { CreateSandboxOptions } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { imageWire } from './artifactFixtures'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

function detail(kvm: boolean | undefined) {
  const body = {
    id: 'sbx', class: 'linux', name: 'example', status: 'running', cpu: 1, cores_max: 2,
    memory_mib: 2048, disk_mib: 2048, region_id: 'region-a', port_map: [],
    toolbox_proxy_url: 'https://proxy.invalid',
  }
  if (kvm === undefined) return body
  return { ...body, kvm }
}

it.each([true, false])('create sends kvm %s and the handle holds the requested value', async (kvm) => {
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', status: 'creating' } }])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.create('img_1', { kvm, waitSeconds: 0 })
    expect(jsonBody(sentRequest(api, 1))).toEqual({ image: 'img_1', kvm, wait_seconds: 0 })
    // The create response has no such field: the request fixed it.
    expect(sandbox.kvm).toBe(kvm)
    expect(sandbox.toJSON().kvm).toBe(kvm)
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([undefined, null])('create omits a kvm of %s and leaves it unknown, as Python omits None', async (kvm) => {
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', status: 'creating' } }])
  const client = clientAt(api.url)
  const options: CreateSandboxOptions = { waitSeconds: 0 }
  Reflect.set(options, 'kvm', kvm)
  try {
    const sandbox = await client.v2.create(options)
    expect(jsonBody(sentRequest(api, 1))).not.toHaveProperty('kvm')
    expect(sandbox.kvm).toBeUndefined()
    expect(sandbox.toJSON()).not.toHaveProperty('kvm')
  } finally {
    await client.close()
    await api.close()
  }
})

it.each(['yes', 1])('create refuses a kvm of %j before any request', async (kvm) => {
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  try {
    await expect(client.v2.create('img_1', Object.assign<CreateSandboxOptions, object>({ waitSeconds: 0 }, { kvm })))
      .rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: 'kvm must be a boolean' })
    expect(api.requests).toEqual([])
  } finally {
    await client.close()
    await api.close()
  }
})

it('createFromBuild sends kvm on the sandbox create only', async () => {
  const api = await startFakeApi([
    { status: 202, body: { id: 'img_built' } },
    { status: 200, body: imageWire({ id: 'img_built', status: 'ready' }) },
    { status: 202, body: { id: 'sbx', status: 'creating' } },
  ])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), { kvm: true, waitSeconds: 0 })
    expect(jsonBody(sentRequest(api, 3, 0))).not.toHaveProperty('kvm')
    const request = sentRequest(api, 3, 2)
    expect([request.method, request.path]).toEqual(['POST', '/sandboxes'])
    expect(jsonBody(request)).toMatchObject({ image: 'img_built', kvm: true })
    expect(sandbox.kvm).toBe(true)
  } finally {
    await client.close()
    await api.close()
  }
})

it('createFromBuild refuses a malformed kvm before building', async () => {
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  try {
    const pending = client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), Object.assign<CreateSandboxOptions, object>({ waitSeconds: 0 }, { kvm: 'true' }))
    await expect(pending).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK', message: 'kvm must be a boolean' })
    expect(api.requests).toEqual([])
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([[true, true], [false, false], [undefined, undefined]])('get reads kvm %s from the detail', async (wire, expected) => {
  const api = await startFakeApi([{ status: 200, body: detail(wire) }])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.get('sbx')
    expect(sandbox.kvm).toBe(expected)
  } finally {
    await client.close()
    await api.close()
  }
})

it('refuses a detail whose kvm is not a boolean', async () => {
  const api = await startFakeApi([{ status: 200, body: { ...detail(undefined), kvm: 'yes' } }])
  const client = clientAt(api.url)
  try {
    await expect(client.v2.get('sbx')).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  } finally {
    await client.close()
    await api.close()
  }
})

it('a read that omits kvm keeps the known value; one that names a value replaces it', async () => {
  const api = await startFakeApi([
    { status: 202, body: { id: 'sbx', status: 'creating' } },
    { status: 200, body: detail(undefined) },
    { status: 200, body: detail(false) },
  ])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.create('img_1', { kvm: true, waitSeconds: 0 })
    await sandbox.refreshData()
    expect(sandbox.kvm).toBe(true)
    await sandbox.refreshData()
    expect(sandbox.kvm).toBe(false)
  } finally {
    await client.close()
    await api.close()
  }
})

it.each(['list', 'search'] as const)('%s items report kvm', async (operation) => {
  const body = operation === 'list'
    ? { sandboxes: [detail(true), { ...detail(false), id: 'sbx2' }] }
    : { sandboxes: [detail(true), { ...detail(false), id: 'sbx2' }], total: 2, total_relation: 'eq' }
  const api = await startFakeApi([{ status: 200, body }])
  const client = clientAt(api.url)
  try {
    const page = operation === 'list' ? await client.v2.list() : await client.v2.search()
    expect(page.items.map((sandbox) => sandbox.kvm)).toEqual([true, false])
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([false, true])('a batched wait read keeps a known kvm when its item omits it (carried: %s)', async (carried) => {
  // Given a handle that knows its kvm, and a wait read in batches whose item
  // omits it (or carries another value).
  const api = await startFakeApi([
    { status: 200, body: { ...detail(true), status: 'starting' } },
    { status: 200, body: { sandboxes: [detail(carried ? false : undefined)] } },
  ])
  const client = clientAt(api.url)
  try {
    // When the wait is decided by the batched read.
    const sandbox = await client.v2.get('sbx')
    await sandbox.wait({ until: 'started', timeoutSeconds: 5 })
    // Then an omitted kvm keeps the handle's; a carried one replaces it.
    expect(sentRequest(api, 2, 1).path).toContain('/sandboxes/batch-wait?')
    expect(sandbox.kvm).toBe(!carried)
  } finally {
    await client.close()
    await api.close()
  }
})
