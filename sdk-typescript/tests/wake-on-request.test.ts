/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createHttpClient } from '../src/v2/http'
import { SandboxStartFailedError, SandboxWakingError } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

const detail = (sandboxClass = 'linux', persistent = true) => ({
  id: 'sbx', class: sandboxClass, persistent, name: 'sbx', status: 'running',
  cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, port_map: [], region_id: '',
  lifecycle_policy: { wake_on_request: true },
})

it.each([true, false])('retains observed wakeOnRequest=%s when creating persistent Linux', async (wakeOnRequest) => {
  // Given a create acknowledgement carrying the policy.
  const api = await startFakeApi([{ status: 202, body: { id: 'sbx', lifecycle_policy: { wake_on_request: wakeOnRequest } } }])
  const client = clientAt(api.url)
  try {
    // When creating.
    const sandbox = await client.v2.create({ persistent: true, lifecyclePolicy: { timeoutSeconds: 600 }, waitSeconds: 0 })
    // Then only the requested timeout is sent; observed metadata retains even false.
    expect(jsonBody(sentRequest(api, 1))).toEqual(expect.objectContaining({ lifecycle_policy: { timeout_seconds: 600 } }))
    expect(sandbox.lifecyclePolicy?.wakeOnRequest).toBe(wakeOnRequest)
    expect(sandbox.toJSON().lifecyclePolicy?.wakeOnRequest).toBe(wakeOnRequest)
  } finally { await client.close(); await api.close() }
})

it('retains observed wake-on-request in the update echo', async () => {
  // Given a known sandbox and an observed policy with waking disabled.
  const api = await startFakeApi([{ status: 200, body: { id: 'sbx', lifecycle_policy: { wake_on_request: false } } }])
  const sandbox = createSandbox({ id: 'sbx', class: 'macos', persistent: false }, createHttpClient(api.url, 'key'))
  try {
    // When updating a timeout, then only that field is sent and the echo is retained.
    await sandbox.updateLifecyclePolicy({ timeoutSeconds: 600 })
    expect(jsonBody(sentRequest(api, 1))).toEqual({ timeout_seconds: 600 })
    expect(sandbox.toJSON().lifecyclePolicy?.wakeOnRequest).toBe(false)
  } finally { await api.close() }
})

it.each(['update', 'reset'] as const)('strictly validates the wake boolean in a %s echo', async (method) => {
  // Given a known handle and an incomplete lifecycle echo.
  const api = await startFakeApi([{ status: 200, body: { id: 'sbx', lifecycle_policy: {} } }])
  const sandbox = createSandbox({ id: 'sbx', class: 'linux', persistent: true }, createHttpClient(api.url, 'key'))
  try {
    // When updating or keeping alive, then the incomplete policy is refused.
    const result = method === 'update' ? sandbox.updateLifecyclePolicy({ timeoutSeconds: 600 }) : sandbox.resetIdleTimer()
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
