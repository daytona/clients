/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { MacDevelopment } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'

const detail = {
  id: 'mac', class: 'macos', status: 'running', name: 'mac', persistent: true,
  cpu: 4, cores_max: 4, memory_mib: 8192, disk_mib: 81920, region_id: '', port_map: [],
}

it('distinguishes included Macs, a required project switch, and rentals', async () => {
  const region = { default_model: 'm4', models: [] }
  const api = await startFakeApi([{ status: 200, body: { regions: [
    { ...region, id: 'a', included: true },
    { ...region, id: 'b', included: false },
    { ...region, id: 'c' },
  ] } }])
  const client = clientAt(api.url)
  try {
    const catalog = await client.v2.macModels.catalog()
    expect(catalog.regions.map(({ included }) => included)).toEqual([true, false, undefined])
  } finally {
    await client.close()
    await api.close()
  }
})

it('replaces the entire Mac development attempt on refresh, preserving only reported fields', async () => {
  const deadline = '2026-12-20T15:04:05.123+02:00'
  const api = await startFakeApi([
    { status: 200, body: { ...detail, status: 'paused', mac_development: {
      pause_limit_seconds: 600, pause_deadline_at: deadline, runner_build: 'build-a', base_digest: 'digest-a',
      boot_step: 'future-step', boot_outcome: 'future-outcome', extra: 'ignored',
    } } },
    { status: 200, body: { ...detail, status: 'starting', mac_development: { pause_limit_seconds: 600 } } },
    { status: 200, body: detail },
  ])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.get('mac')
    const attempt: MacDevelopment | undefined = sandbox.macDevelopment
    expect(attempt).toEqual({
      pauseLimitSeconds: 600, pauseDeadlineAt: deadline, runnerBuild: 'build-a', baseDigest: 'digest-a',
      bootStep: 'future-step', bootOutcome: 'future-outcome',
    })
    expect(Object.isFrozen(attempt)).toBe(true)
    expect(sandbox.toJSON()).not.toHaveProperty('macDevelopment')
    await sandbox.refreshData()
    expect(sandbox.macDevelopment).toEqual({ pauseLimitSeconds: 600 })
    await sandbox.refreshData()
    expect(sandbox.macDevelopment).toBeUndefined()
  } finally {
    await client.close()
    await api.close()
  }
})

it('keeps the last Mac development detail when a batch wait omits it', async () => {
  const api = await startFakeApi([
    { status: 200, body: { ...detail, mac_development: { pause_limit_seconds: 600, runner_build: 'build-a' } } },
    { status: 202, body: {} },
    { status: 200, body: { ...detail, status: 'stopped' } },
  ])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.get('mac')
    await sandbox.stop()
    expect(sandbox.macDevelopment).toEqual({ pauseLimitSeconds: 600, runnerBuild: 'build-a' })
  } finally {
    await client.close()
    await api.close()
  }
})

it.each([
  { mac_development: null, field: 'mac_development' },
  { mac_development: {}, field: 'mac_development.pause_limit_seconds' },
  { mac_development: { pause_limit_seconds: 600, pause_deadline_at: 'later' }, field: 'mac_development.pause_deadline_at' },
])('rejects malformed Mac development metadata: $field', async ({ mac_development, field }) => {
  const api = await startFakeApi([{ status: 200, body: { ...detail, mac_development } }])
  const client = clientAt(api.url)
  try {
    await expect(client.v2.get('mac')).rejects.toThrow(field)
  } finally {
    await client.close()
    await api.close()
  }
})
