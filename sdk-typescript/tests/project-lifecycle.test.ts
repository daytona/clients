/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { UpdateProjectLifecyclePolicyOptions } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

const persistent = {
  timeout_seconds: null, on_timeout: null, idle_timeout_seconds: 600,
  on_idle_timeout: 'pause', wake_on_request: true,
}
const effective = { ...persistent, timeout_source: 'platform', timeout_capped: false }
const policy = {
  policy: { ephemeral: { timeout_seconds: 300, idle_timeout_seconds: null }, persistent },
  effective: {
    linux: { ephemeral: effective, persistent: { ...effective, timeout_source: 'future', on_timeout: 'hibernate' } },
    macos: { ephemeral: effective, persistent: effective },
  },
}

it('uses the configured project and login JWT without a token exchange', async () => {
  // Given a login session and project defaults.
  const api = await startFakeApi([{ status: 200, body: policy }])
  const client = clientAt(api.url, { apiKey: undefined, jwtToken: 'login-fixture', projectId: 'configured' })
  try {
    // When fetching the policy.
    const result = await client.v2.getProjectLifecyclePolicy()
    // Then the login credential is sent directly and enums normalize at the boundary.
    expect(sentRequest(api, 1)).toMatchObject({ method: 'GET', path: '/projects/configured/lifecycle-policy', headers: { authorization: 'Bearer login-fixture' } })
    expect(result.defaults.persistent).toMatchObject({ wakeOnRequest: true, idleTimeoutSeconds: 600, timeoutSeconds: undefined })
    expect(result.effective.linux.persistent).toMatchObject({ timeoutSource: 'unknown', rawTimeoutSource: 'future', onTimeout: 'unknown', rawOnTimeout: 'hibernate' })
    expect(Object.isFrozen(result.effective.linux.persistent)).toBe(true)
  } finally { await client.close(); await api.close() }
})

it('updates the configured project with the login JWT', async () => {
  // Given a login session and configured project.
  const api = await startFakeApi([{ status: 200, body: policy }])
  const client = clientAt(api.url, { apiKey: undefined, jwtToken: 'login-fixture', projectId: 'configured' })
  try {
    // When replacing persistent defaults, then no exchange or read/merge occurs.
    await client.v2.updateProjectLifecyclePolicy({ persistent: { idleTimeoutSeconds: 600, onIdleTimeout: 'pause' } })
    const request = sentRequest(api, 1)
    expect(request).toMatchObject({ method: 'PATCH', path: '/projects/configured/lifecycle-policy', headers: { authorization: 'Bearer login-fixture' } })
    expect(jsonBody(request)).toEqual({ persistent: { idle_timeout_seconds: 600, on_idle_timeout: 'pause' } })
  } finally { await client.close(); await api.close() }
})

it.each(['get', 'update'] as const)('uses the configured project when %s receives an empty project override', async (method) => {
  // Given a configured project and an explicitly empty per-call override.
  const api = await startFakeApi([{ status: 200, body: policy }])
  const client = clientAt(api.url, { projectId: 'configured' })
  try {
    // When reading or updating the policy with the empty override.
    await (method === 'get'
      ? client.v2.getProjectLifecyclePolicy({ projectId: '' })
      : client.v2.updateProjectLifecyclePolicy({ projectId: '', persistent: null }))
    // Then the configured project's route is used.
    expect(sentRequest(api, 1).path).toBe('/projects/configured/lifecycle-policy')
  } finally { await client.close(); await api.close() }
})

it('sends an empty PATCH when update options are omitted', async () => {
  // Given a configured project and no lifecycle changes.
  const api = await startFakeApi([{ status: 200, body: policy }])
  const client = clientAt(api.url, { projectId: 'configured' })
  try {
    // When updating without options.
    await client.v2.updateProjectLifecyclePolicy()
    // Then it preserves the existing empty-object PATCH behavior.
    const request = sentRequest(api, 1)
    expect(request).toMatchObject({ method: 'PATCH', path: '/projects/configured/lifecycle-policy' })
    expect(jsonBody(request)).toEqual({})
  } finally { await client.close(); await api.close() }
})

it.each([
  [{}, {}],
  [{ ephemeral: null }, { ephemeral: null }],
  [{ persistent: null }, { persistent: null }],
  [{ ephemeral: {} }, { ephemeral: {} }],
  [{ persistent: {} }, { persistent: {} }],
  [{ ephemeral: { timeoutSeconds: 900, idleTimeoutSeconds: null } }, { ephemeral: { timeout_seconds: 900, idle_timeout_seconds: null } }],
  [{ persistent: { timeoutSeconds: null, onTimeout: 'stop', idleTimeoutSeconds: 120, onIdleTimeout: 'pause' } },
    { persistent: { timeout_seconds: null, on_timeout: 'stop', idle_timeout_seconds: 120, on_idle_timeout: 'pause' } }],
] satisfies readonly (readonly [UpdateProjectLifecyclePolicyOptions, unknown])[])('preserves PATCH block semantics for %j', async (options, expected) => {
  // Given a configured project distinct from the explicit override.
  const api = await startFakeApi([{ status: 200, body: policy }])
  const client = clientAt(api.url, { projectId: 'configured' })
  try {
    // When replacing or clearing selected blocks.
    const result = await client.v2.updateProjectLifecyclePolicy({ ...options, projectId: 'explicit/id' })
    // Then only supplied blocks are sent; the response is fully mapped.
    const request = sentRequest(api, 1)
    expect(request.path).toBe('/projects/explicit%2Fid/lifecycle-policy')
    expect(request.method).toBe('PATCH')
    expect(jsonBody(request)).toEqual(expected)
    expect(result.effective.macos.persistent.timeoutSource).toBe('platform')
  } finally { await client.close(); await api.close() }
})

it.each([
  ['get', undefined], ['update', undefined], ['get', ''], ['update', ''],
] as const)('refuses a missing project before %s with projectId=%j without a request', async (method, projectId) => {
  // Given an API-key client with no configured project.
  const previous = process.env.DAYTONA_PROJECT_ID
  delete process.env.DAYTONA_PROJECT_ID
  const api = await startFakeApi([])
  const client = clientAt(api.url)
  try {
    // When the override is omitted or empty, then the SDK refuses locally.
    const result = method === 'get' ? client.v2.getProjectLifecyclePolicy({ projectId }) : client.v2.updateProjectLifecyclePolicy({ projectId })
    await expect(result).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
    expect(api.requests).toEqual([])
  } finally {
    if (previous !== undefined) process.env.DAYTONA_PROJECT_ID = previous
    await client.close(); await api.close()
  }
})

it.each([
  { persistent: { timeoutSeconds: 1.5 } },
  { persistent: { idleTimeoutSeconds: Infinity } },
  { persistent: { onTimeout: 'hibernate' } },
  { ephemeral: { onTimeout: 'stop' } },
  { persistent: { wakeOnRequest: true } },
  { persistent: { wakeOnRequest: false } },
  { ephemeral: { wakeOnRequest: true } },
  { persistent: [] },
  { persistent: new Date() },
  { unknown: true },
])('rejects malformed JavaScript project options %j', async (invalid) => {
  // Given an untyped options object.
  const api = await startFakeApi([])
  const client = clientAt(api.url, { projectId: 'project' })
  const options: UpdateProjectLifecyclePolicyOptions = {}
  Object.assign(options, invalid)
  try {
    // When updating, then no request escapes validation.
    await expect(client.v2.updateProjectLifecyclePolicy(options)).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
    expect(api.requests).toEqual([])
  } finally { await client.close(); await api.close() }
})

it.each([
  { ...policy, policy: { ...policy.policy, persistent: { ...persistent, wake_on_request: undefined } } },
  { ...policy, effective: { ...policy.effective, linux: { ...policy.effective.linux, persistent: { ...effective, timeout_capped: 'false' } } } },
  { ...policy, policy: { ...policy.policy, ephemeral: { timeout_seconds: 300 } } },
])('strictly rejects malformed nested project responses', async (body) => {
  // Given a response that breaks a required nested field.
  const api = await startFakeApi([{ status: 200, body }])
  const client = clientAt(api.url, { projectId: 'project' })
  try {
    // When reading, then malformed data never becomes a public model.
    await expect(client.v2.getProjectLifecyclePolicy()).rejects.toMatchObject({ code: 'BAD_REQUEST', source: 'SDK' })
  } finally { await client.close(); await api.close() }
})

it.each([401, 403])('lets the server refuse API-key auth with %s', async (status) => {
  // Given an API key rather than a login session.
  const api = await startFakeApi([{ status, body: { code: status === 401 ? 'UNAUTHORIZED' : 'FORBIDDEN', source: 'DAYTONA_API', message: 'login required' } }])
  const client = clientAt(api.url, { projectId: 'project' })
  try {
    // When fetching, then the server's auth error is preserved.
    await expect(client.v2.getProjectLifecyclePolicy()).rejects.toMatchObject({ statusCode: status, source: 'DAYTONA_API' })
    expect(api.requests).toHaveLength(1)
  } finally { await client.close(); await api.close() }
})
