/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { DesktopSettings, Sandbox } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { createHttpClient } from '../src/v2/http'
import { assertNever } from '../src/v2/builderText'
import { sentRequest, startFakeApi } from './networkPolicyTestServer'

const detail = {
  id: 'sandbox', class: 'linux', name: 'sandbox', status: 'running',
  cpu: 1, cores_max: 1, memory_mib: 2048, disk_mib: 1024,
  region_id: '', port_map: [], toolbox_proxy_url: 'https://toolbox.example/sandboxes',
}
const configs = [
  { environment: 'xfce', resolution: { width: 1280, height: 720 } },
  { environment: 'gnome', resolution: { width: 1920, height: 1080 } },
  { environment: 'future-desktop', resolution: { width: 1600, height: 900 } },
  undefined, null,
] as const

describe.each(['get', 'refresh', 'wait', 'list', 'search'] as const)('%s desktop metadata', (operation) => {
  it.each(configs)('maps the detail\'s settings %j without inventing defaults', async (desktop) => {
    // Given a detail, or list and search items that carry the desktop (a
    // refresh starts from an item that omits it, as items may).
    const wire = { ...detail, desktop }
    const responses = operation === 'refresh'
      ? [{ status: 200, body: { sandboxes: [detail] } }, { status: 200, body: wire }]
      : operation === 'list' ? [{ status: 200, body: { sandboxes: [wire] } }]
        : operation === 'search' ? [{ status: 200, body: { sandboxes: [wire], total: 1, total_relation: 'eq' } }]
          : [{ status: 200, body: wire }]
    const expectedRequests = responses.length
    const api = await startFakeApi(responses)
    const client = clientAt(api.url)
    try {
      // When a public read path reads the response.
      let sandbox: Sandbox | undefined
      switch (operation) {
        case 'get': sandbox = await client.v2.get('sandbox'); break
        case 'refresh': {
          sandbox = (await client.v2.list()).items[0]
          expect(sandbox?.desktop).toBeUndefined()
          await sandbox?.refreshData()
          break
        }
        case 'wait': sandbox = await createSandbox('sandbox', createHttpClient(api.url)).wait({ until: 'started' }); break
        case 'list': sandbox = (await client.v2.list()).items[0]; break
        case 'search': sandbox = (await client.v2.search()).items[0]; break
        default: assertNever(operation)
      }
      // Then the raw environment survives forward-compatible normalization.
      const expected = desktop == null ? undefined : {
        environment: desktop.environment === 'future-desktop' ? 'unknown' : desktop.environment,
        rawEnvironment: desktop.environment, resolution: desktop.resolution,
      }
      expect(sandbox?.desktop).toEqual(expected)
      expect(sandbox?.toJSON().desktop).toEqual(expected)
      if (expected === undefined) expect(sandbox?.toJSON()).not.toHaveProperty('desktop')
      expect(api.requests).toHaveLength(expectedRequests)
    } finally {
      await client.close()
      await api.close()
    }
  })
})

it.each(['list', 'search', 'create'] as const)('leaves desktop unknown on a %s handle whose response does not carry it', async (operation) => {
  // Given list and search items that omit the desktop, and a create response, which has no such field.
  const body = operation === 'list' ? { sandboxes: [detail] }
    : operation === 'search' ? { sandboxes: [detail], total: 1, total_relation: 'eq' }
      : { id: 'sandbox', status: 'running' }
  const api = await startFakeApi([{ status: operation === 'create' ? 202 : 200, body }])
  const client = clientAt(api.url)
  try {
    // When the handle is built.
    const sandbox = operation === 'list' ? (await client.v2.list()).items[0]
      : operation === 'search' ? (await client.v2.search()).items[0]
        : await client.v2.create({ desktop: {}, waitSeconds: 0 })
    // Then the desktop is unknown, never inferred from the request.
    expect(sandbox?.desktop).toBeUndefined()
    expect(sandbox?.toJSON()).not.toHaveProperty('desktop')
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([false, true])('a batched wait read keeps a known desktop when its item omits it (carried: %s)', async (carried) => {
  // Given a handle that knows its desktop, and a wait read in batches whose
  // item omits it, as batch-wait snapshots do (or carries another one).
  const known = { environment: 'gnome', resolution: { width: 1920, height: 1080 } }
  const other = { environment: 'xfce', resolution: { width: 1280, height: 720 } }
  const api = await startFakeApi([
    { status: 200, body: { ...detail, status: 'starting', desktop: known } },
    { status: 200, body: { sandboxes: [{ ...detail, ...(carried ? { desktop: other } : {}) }] } },
  ])
  const client = clientAt(api.url)
  try {
    // When the wait is decided by the batched read.
    const sandbox = await client.v2.get('sandbox')
    await sandbox.wait({ until: 'started', timeoutSeconds: 5 })
    // Then an omitted desktop keeps the handle's; a carried one replaces it.
    expect(sentRequest(api, 2, 1).path).toContain('/sandboxes/batch-wait?')
    expect(sandbox.desktop?.environment).toBe(carried ? 'xfce' : 'gnome')
  } finally {
    await client.close()
    await api.close()
  }
})

it('detaches and freezes nested metadata when constructing a handle from internal info', () => {
  // Given externally owned normalized metadata (the create-response seam).
  const desktop: DesktopSettings = { environment: 'unknown', rawEnvironment: 'future', resolution: { width: 1600, height: 900 } }
  const sandbox = createSandbox({ sandboxId: 'sandbox', desktop })
  // When a caller tries changing the input, public observation, and JSON copy.
  Reflect.set(desktop.resolution, 'width', 1)
  expect(Reflect.set(sandbox.desktop?.resolution ?? {}, 'height', 1)).toBe(false)
  const json = sandbox.toJSON()
  Reflect.set(json.desktop?.resolution ?? {}, 'height', 2)
  // Then the observed configuration stays unchanged.
  expect(sandbox.desktop).toEqual({ environment: 'unknown', rawEnvironment: 'future', resolution: { width: 1600, height: 900 } })
})

const malformed = [
  true, [], {},
  { environment: null, resolution: { width: 1280, height: 720 } },
  { environment: 1, resolution: { width: 1280, height: 720 } },
  { environment: 'xfce' },
  { environment: 'xfce', resolution: null },
  { environment: 'xfce', resolution: [] },
  { environment: 'xfce', resolution: { width: 1280 } },
  { environment: 'xfce', resolution: { width: '1280', height: 720 } },
  { environment: 'xfce', resolution: { width: 1280, height: 720.5 } },
  { environment: 'xfce', resolution: { width: 2147483648, height: 720 } },
  { environment: 'xfce', resolution: { width: -1, height: 720 } },
  { environment: 'xfce', resolution: { width: 1280, height: -1 } },
] as const

describe('malformed detail desktop', () => {
  it.each(malformed)('refuses %j through response-field validation', async (desktop) => {
    // Given a response whose nested desktop violates the wire schema.
    const api = await startFakeApi([{ status: 200, body: { ...detail, desktop } }])
    const client = clientAt(api.url)
    try {
      // When reading the detail boundary.
      const pending = client.v2.get('sandbox')
      // Then malformed nested values are not exposed or silently defaulted.
      await expect(pending).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining('desktop') })
      expect(api.requests).toHaveLength(1)
    } finally {
      await client.close()
      await api.close()
    }
  })
})

it('keeps a list item whose toolbox lookup has an out-of-range desktop', async () => {
  // Given a list item without a toolbox URL, whose detail breaks the contract.
  const { toolbox_proxy_url: _omitted, ...item } = detail
  const api = await startFakeApi([
    { status: 200, body: { sandboxes: [item], total: 1, total_relation: 'eq' } },
    { status: 200, body: { ...detail, desktop: { environment: 'xfce', resolution: { width: 2147483648, height: 720 } } } },
  ])
  const client = clientAt(api.url)
  try {
    // When listing.
    const page = await client.v2.list()
    // Then the detail was read, and the page stands with the list item, as
    // for any unreadable detail.
    expect(api.requests).toHaveLength(2)
    expect(api.requests[1]?.path).toBe('/sandboxes/sandbox')
    expect(page.items.map((sandbox) => sandbox.id)).toEqual(['sandbox'])
    expect(page.items[0]?.desktop).toBeUndefined()
  } finally {
    await client.close()
    await api.close()
  }
})

it.each(['list', 'search'] as const)('refuses a %s page whose item carries a malformed desktop', async (operation) => {
  // Given a page item (with a toolbox URL, so no detail is read) whose desktop breaks the contract.
  const item = { ...detail, desktop: { environment: 'xfce' } }
  const api = await startFakeApi([{ status: 200, body: { sandboxes: [item], total: 1, total_relation: 'eq' } }])
  const client = clientAt(api.url)
  try {
    // When the page is read.
    const pending = operation === 'list' ? client.v2.list() : client.v2.search()
    // Then the page is refused, as for any malformed item.
    await expect(pending).rejects.toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining('desktop') })
    expect(api.requests).toHaveLength(1)
  } finally {
    await client.close()
    await api.close()
  }
})

it('keeps a list item\'s desktop when its toolbox lookup omits it', async () => {
  // Given a list item that reports its desktop but no toolbox URL, and a detail without it.
  const desktop = { environment: 'gnome', resolution: { width: 1920, height: 1080 } }
  const { toolbox_proxy_url: _omitted, ...item } = { ...detail, desktop }
  const api = await startFakeApi([
    { status: 200, body: { sandboxes: [item], total: 1, total_relation: 'eq' } },
    { status: 200, body: detail },
  ])
  const client = clientAt(api.url)
  try {
    // When listing.
    const page = await client.v2.list()
    // Then the detail was read, and the handle keeps the item's desktop.
    expect(api.requests[1]?.path).toBe('/sandboxes/sandbox')
    expect(page.items[0]?.desktop?.environment).toBe('gnome')
  } finally {
    await client.close()
    await api.close()
  }
})
