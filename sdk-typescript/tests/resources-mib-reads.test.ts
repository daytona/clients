/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createSandbox } from './helpers/sandbox'
import { createHttpClient } from '../src/v2/http'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'

const DETAIL = {
  id: 'sbx', class: 'linux', name: 'sbx', status: 'running', cpu: 1, cores_max: 1,
  memory_mib: 1537, memory_max_mib: 3073, disk_mib: 81921, disk_max_mib: 163841,
  region_id: '', port_map: [],
}
const SIZES = { memoryMib: 1537, memoryMaxMib: 3073, diskMib: 81921, diskMaxMib: 163841 }

it.each(['linux', 'macos', 'gpu'])('reads exact MiB alongside unchanged GiB for %s', (sandboxClass) => {
  // Given a response with non-GiB-aligned sizes.
  const response = { ...DETAIL, class: sandboxClass }
  // When constructing the observed handle.
  const sandbox = createSandbox(response)
  // Then both unit views retain the API's exact sizes.
  expect(sandbox).toMatchObject(SIZES)
  expect(sandbox.toJSON()).toMatchObject({
    ...SIZES, memory: 1537 / 1024, memoryMax: 3073 / 1024, disk: 81921 / 1024, diskMax: 163841 / 1024,
  })
  expect(Reflect.set(sandbox, 'memoryMib', 1)).toBe(false)
})

it.each([undefined, null])('omits unreported MiB maxima (%s) just like GiB maxima', (absent) => {
  // Given a read whose optional maxima were not reported.
  const response = { ...DETAIL, memory_max_mib: absent, disk_max_mib: absent }
  // When reading its handle and JSON view.
  const sandbox = createSandbox(response)
  const json = sandbox.toJSON()
  // Then neither unit invents a maximum.
  expect(sandbox.memoryMaxMib).toBeUndefined()
  expect(sandbox.diskMaxMib).toBeUndefined()
  for (const key of ['memoryMax', 'memoryMaxMib', 'diskMax', 'diskMaxMib']) expect(json).not.toHaveProperty(key)
})

it('keeps MiB absent before any sizing is observed', () => {
  // Given an identity-only handle.
  const sandbox = createSandbox('sbx')
  // When serializing it.
  const json = sandbox.toJSON()
  // Then the new fields remain absent alongside their GiB counterparts.
  expect(json).toEqual({ sandboxId: 'sbx' })
  expect(sandbox.memoryMib).toBeUndefined()
  expect(sandbox.diskMib).toBeUndefined()
})

it('preserves reported zero sizes in both unit views', () => {
  // Given a response before a macOS sandbox is assigned capacity.
  const response = { ...DETAIL, memory_mib: 0, disk_mib: 0 }
  // When reading the sandbox.
  const sandbox = createSandbox(response)
  // Then zero is observed capacity, not absence.
  expect(sandbox.toJSON()).toMatchObject({ memory: 0, disk: 0, memoryMib: 0, diskMib: 0 })
})

it('derives MiB from the latest refresh without warning on legacy reads', async () => {
  // Given an existing observation and a different detail response.
  const api = await startFakeApi([{ status: 200, body: { ...DETAIL, memory_mib: 2147483647 } }])
  const sandbox = createSandbox(DETAIL, createHttpClient(api.url))
  const emit = jest.spyOn(process, 'emitWarning').mockImplementation(() => undefined)
  try {
    // When refreshing the handle.
    await sandbox.refreshData()
    // Then the new view tracks the old storage exactly, without deprecation noise.
    expect(sandbox.memoryMib).toBe(2147483647)
    expect(sandbox.memory).toBe(2147483647 / 1024)
    expect(sandbox.toJSON().memoryMib).toBe(2147483647)
    expect(emit).not.toHaveBeenCalled()
  } finally {
    emit.mockRestore()
    await api.close()
  }
})

it('derives MiB after a batched wait merges new sizing', async () => {
  // Given a handle whose next wait is answered by a sparse batch item.
  const api = await startFakeApi([
    { status: 200, body: { ...DETAIL, status: 'starting' } },
    { status: 200, body: { ...DETAIL, memory_mib: 2049, memory_max_mib: null } },
  ])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.get('sbx')
    // When the wait adopts its batch read.
    await sandbox.wait({ until: 'started', timeoutSeconds: 2 })
    // Then changed sizing is fresh and an omitted maximum keeps the previous observation.
    expect(sandbox.memoryMib).toBe(2049)
    expect(sandbox.memoryMaxMib).toBe(3073)
    expect(sandbox.toJSON()).toMatchObject({ memoryMib: 2049, memoryMaxMib: 3073 })
  } finally {
    await client.close()
    await api.close()
  }
})
