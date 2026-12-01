/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createHttpClient } from '../src/v2/http'
import { SandboxStartFailedError, SandboxWakingError } from '../src/v2/index'
import type { LifecyclePolicyOptions } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

const detail = (sandboxClass = 'linux', persistent = true) => ({
  id: 'sbx', class: sandboxClass, persistent, name: 'sbx', status: 'running',
  cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, port_map: [], region_id: '',
  lifecycle_policy: { wake_on_request: true },
})

it.each([true, false])('sends and retains wakeOnRequest=%s when creating persistent Linux', async (wakeOnRequest) => {
  // Given a create acknowledgement carrying the policy.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', lifecycle_policy: { wake_on_request: wakeOnRequest } } }])
  const client = clientAt(api.url)
  try {
    // When creating.
    const sandbox = await client.v2.create({ persistent: true, lifecyclePolicy: { wakeOnRequest }, waitSeconds: 0 })
    // Then the wire, read model and JSON retain even false.
    expect(jsonBody(sentRequest(api, 1))).toMatchObject({ lifecycle_policy: { wake_on_request: wakeOnRequest } })
    expect(sandbox.lifecyclePolicy?.wakeOnRequest).toBe(wakeOnRequest)
    expect(sandbox.toJSON().lifecyclePolicy?.wakeOnRequest).toBe(wakeOnRequest)
  } finally { await client.close(); await api.close() }
})

it('forwards wake-on-request when persistence is inherited from a snapshot', async () => {
  // Given an accepted snapshot restore.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx' } }])
  const client = clientAt(api.url)
  try {
    // When restoring, then the server decides inherited persistence.
    await client.v2.createFromSnapshot('snap_source', { lifecyclePolicy: { wakeOnRequest: true }, waitSeconds: 0 })
    expect(jsonBody(sentRequest(api, 1))).toMatchObject({ lifecycle_policy: { wake_on_request: true } })
  } finally { await client.close(); await api.close() }
})

it.each(['ephemeral', 'macos', 'type'] as const)('rejects wake-on-request before create when %s is invalid', async (condition) => {
  // Given an unsupported create or a non-boolean JavaScript input.
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  const policy: LifecyclePolicyOptions = { wakeOnRequest: true }
  if (condition === 'type') Reflect.set(policy, 'wakeOnRequest', 'true')
  try {
    // When creating, then no billed request is submitted.
    const result = condition === 'macos'
      ? client.v2.createMacos('macos', { persistent: true, lifecyclePolicy: policy })
      : client.v2.create({ persistent: condition === 'type', lifecyclePolicy: policy })
    await expect(result).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK', statusCode: 400 })
    expect(api.requests).toEqual([])
  } finally { await client.close(); await api.close() }
})

it.each([true, false])('refreshes unknown metadata before enabling wake-on-request when persistent=%s', async (persistent) => {
  // Given an id-only handle, whose persistence must be read.
  const api = await startFakeApi([
    { status: 200, body: detail('linux', persistent) },
    { status: 200, body: { id: 'sbx', lifecycle_policy: { wake_on_request: true } } },
  ])
  const sandbox = createSandbox('sbx', createHttpClient(api.url, 'key'))
  try {
    // When enabling, then only persistent Linux reaches the PATCH.
    const result = sandbox.updateLifecyclePolicy({ wakeOnRequest: true })
    if (persistent) {
      await expect(result).resolves.toMatchObject({ wakeOnRequest: true })
      expect(jsonBody(sentRequest(api, 2, 1))).toEqual({ wake_on_request: true })
    } else {
      await expect(result).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
      expect(api.requests.map((request) => request.method)).toEqual(['GET'])
    }
  } finally { await api.close() }
})

it('allows false on ephemeral macOS and retains the update echo', async () => {
  // Given known unsupported wake metadata, disabling is still valid.
  const api = await startFakeApi([{ status: 200, body: { id: 'sbx', lifecycle_policy: { wake_on_request: false } } }])
  const sandbox = createSandbox({ id: 'sbx', class: 'macos', persistent: false }, createHttpClient(api.url, 'key'))
  try {
    // When disabling, then no metadata read is needed.
    await sandbox.updateLifecyclePolicy({ wakeOnRequest: false })
    expect(jsonBody(sentRequest(api, 1))).toEqual({ wake_on_request: false })
    expect(sandbox.toJSON().lifecyclePolicy?.wakeOnRequest).toBe(false)
  } finally { await api.close() }
})

it.each(['macos', 'gpu'])('refuses enabling wake-on-request on a known %s handle', async (sandboxClass) => {
  // Given known class/persistence observations.
  const api = await startFakeApi([])
  const sandbox = createSandbox({ id: 'sbx', class: sandboxClass, persistent: true }, createHttpClient(api.url, 'key'))
  try {
    // When enabling, then neither a refresh nor a PATCH is sent.
    await expect(sandbox.updateLifecyclePolicy({ wakeOnRequest: true })).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
    expect(api.requests).toEqual([])
  } finally { await api.close() }
})

it.each(['update', 'reset'] as const)('strictly validates the wake boolean in a %s echo', async (method) => {
  // Given a known handle and an incomplete lifecycle echo.
  const api = await startFakeApi([{ status: 200, body: { id: 'sbx', lifecycle_policy: {} } }])
  const sandbox = createSandbox({ id: 'sbx', class: 'linux', persistent: true }, createHttpClient(api.url, 'key'))
  try {
    // When updating or keeping alive, then the incomplete policy is refused.
    const result = method === 'update' ? sandbox.updateLifecyclePolicy({ wakeOnRequest: true }) : sandbox.resetIdleTimer()
    await expect(result).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining('wake_on_request') })
  } finally { await api.close() }
})

it('retains wake-on-request on detail reads', async () => {
  // Given a full sandbox detail.
  const api = await startFakeApi([{ status: 200, body: detail() }])
  const client = clientAt(api.url)
  try {
    // When reconnecting, then observed policy and handle JSON agree.
    const sandbox = await client.v2.get('sbx')
    expect(sandbox.lifecyclePolicy?.wakeOnRequest).toBe(true)
    expect(sandbox.toJSON().lifecyclePolicy?.wakeOnRequest).toBe(true)
  } finally { await client.close(); await api.close() }
})

it.each([undefined, null, 1, 'true'])('refuses malformed read-side wake_on_request=%s', async (value) => {
  // Given a detail response violating the required boolean.
  const api = await startFakeApi([{ status: 200, body: { ...detail(), lifecycle_policy: { wake_on_request: value } } }])
  const client = clientAt(api.url)
  try {
    // When reading, then the SDK names the malformed field.
    await expect(client.v2.get('sbx')).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK', message: expect.stringContaining('wake_on_request') })
  } finally { await client.close(); await api.close() }
})

it.each([
  ['SANDBOX_WAKING', 503, SandboxWakingError],
  ['SANDBOX_START_FAILED', 409, SandboxStartFailedError],
] as const)('maps %s without replaying an ordinary toolbox operation', async (code, status, ErrorClass) => {
  // Given a proxy refusal.
  const api = await startFakeApi([{ status, body: { code, source: 'DAYTONA_PROXY', message: 'sandbox unavailable' } }])
  const sandbox = createSandbox({ id: 'sbx' }, undefined, undefined, undefined, undefined, { toolboxUrl: api.url, accessToken: 'key' })
  try {
    // When accessing files, then the source-code class is raised once.
    await expect(sandbox.fs.readText('/file')).rejects.toBeInstanceOf(ErrorClass)
    expect(api.requests).toHaveLength(1)
  } finally { await api.close() }
})
