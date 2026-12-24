/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'

const DETAIL = {
  id: 'mac', class: 'macos', status: 'running', name: 'mac',
  cpu: 4, cores_max: 4, memory_mib: 8192, disk_mib: 81920, region_id: '', port_map: [],
}
const FINGERPRINTS = ['ab'.repeat(32), 'cd'.repeat(32)]

it('reads the CA certificate fingerprints and keeps them through a batch-wait read that omits them', async () => {
  const api = await startFakeApi([
    { status: 200, body: { ...DETAIL, persistent: true, ca_certificate_fingerprints: FINGERPRINTS } },
    { status: 202, body: {} },
    // The stop's wait (events off) reads in batches: the item has no fingerprints.
    { status: 200, body: { ...DETAIL, persistent: true, status: 'stopped' } },
    { status: 200, body: { ...DETAIL, persistent: true, status: 'stopped' } },
  ])
  const client = clientAt(api.url)
  try {
    const sandbox = await client.v2.get('mac')
    expect(sandbox.caCertificateFingerprints).toEqual(FINGERPRINTS)
    expect(Object.isFrozen(sandbox.caCertificateFingerprints)).toBe(true)
    // Not part of the handle JSON, as the SSH gateway is not: get() reads them again.
    expect(sandbox.toJSON()).not.toHaveProperty('caCertificateFingerprints')
    await sandbox.stop()
    expect(api.requests.map((request) => `${request.method} ${request.path.split('?')[0]}`)).toEqual([
      'GET /sandboxes/mac', 'POST /sandboxes/mac/stop', 'GET /sandboxes/batch-wait',
    ])
    expect(sandbox.state).toBe('stopped')
    expect(sandbox.caCertificateFingerprints).toEqual(FINGERPRINTS)
    // A full read that omits them reports none (the API omits an empty list).
    await sandbox.refreshData()
    expect(sandbox.caCertificateFingerprints).toEqual([])
  } finally {
    await client.close()
    await api.close()
  }
})

it('refuses fingerprints that are not strings as a malformed response', async () => {
  const api = await startFakeApi([{ status: 200, body: { ...DETAIL, ca_certificate_fingerprints: [1] } }])
  const client = clientAt(api.url)
  try {
    await expect(client.v2.get('mac')).rejects.toThrow('ca_certificate_fingerprints')
  } finally {
    await client.close()
    await api.close()
  }
})
