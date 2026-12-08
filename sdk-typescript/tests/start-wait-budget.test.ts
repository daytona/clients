/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createHttpClient } from '../src/v2/http'
import { createSandbox } from './helpers/sandbox'

afterEach(() => { jest.restoreAllMocks() })

it.each([2000, 6000])('gives start the full readiness budget after a %i ms POST', async (postLatencyMs) => {
  // Given an exact clock and a submission that consumes some or all of five seconds.
  let now = 1000
  jest.spyOn(Date, 'now').mockImplementation(() => now)
  const api = createHttpClient('http://api.invalid')
  const post = jest.spyOn(api, 'post').mockImplementation(async () => {
    now += postLatencyMs
    return { data: {}, headers: {} }
  })
  const get = jest.spyOn(api, 'get').mockResolvedValue({
    data: {
      id: 'sbx', class: 'linux', status: 'running', name: 'sbx',
      cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [],
    },
  })
  const sandbox = createSandbox('sbx', api)

  // When start is accepted, the real wait engine begins with the full budget.
  await sandbox.start({ timeoutSeconds: 5 })

  // Then the readiness read gets five seconds independently of POST latency.
  expect(sandbox.state).toBe('started')
  expect(post).toHaveBeenCalledWith('/sandboxes/sbx/start')
  expect(get).toHaveBeenCalledWith('/sandboxes/sbx', expect.objectContaining({
    timeout: 5000,
    params: expect.objectContaining({ wait: 'running', timeout_ms: 5000 }),
  }))
  expect(post.mock.invocationCallOrder[0]).toBeLessThan(Math.min(...get.mock.invocationCallOrder))
})
