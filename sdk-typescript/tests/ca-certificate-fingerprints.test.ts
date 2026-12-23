/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import type { Sandbox } from '../src/v2/Sandbox'
import type { SandboxDto } from '../src/v2/types'

const DETAIL = {
  id: 'mac', class: 'macos', status: 'running', name: 'mac',
  cpu: 4, cores_max: 4, memory_mib: 8192, disk_mib: 81920, region_id: '', port_map: [],
}
const FINGERPRINTS = ['ab'.repeat(32), 'cd'.repeat(32)]

async function withSandbox(bodies: readonly unknown[], run: (sandbox: Sandbox) => Promise<void>): Promise<void> {
  const api = await startFakeApi(bodies.map((body) => ({ status: 200, body })))
  const client = clientAt(api.url)
  try {
    await run(await client.v2.get('mac'))
  } finally {
    await client.close()
    await api.close()
  }
}

it('reads the CA certificate fingerprints and keeps them through a batch item that omits them', async () => {
  await withSandbox([{ ...DETAIL, ca_certificate_fingerprints: FINGERPRINTS }, DETAIL], async (sandbox) => {
    expect(sandbox.caCertificateFingerprints).toEqual(FINGERPRINTS)
    expect(Object.isFrozen(sandbox.caCertificateFingerprints)).toBe(true)
    // A batch-wait item does not carry them: the handle keeps what it read.
    // SAFETY: the private adopter is what the batched reads call.
    ;(sandbox as unknown as { adoptBatchItem(item: SandboxDto): void }).adoptBatchItem({ id: 'mac', class: 'macos', status: 'stopped' })
    expect(sandbox.caCertificateFingerprints).toEqual(FINGERPRINTS)
    // A full read that omits them reports none (the API omits an empty list).
    await sandbox.refreshData()
    expect(sandbox.caCertificateFingerprints).toEqual([])
  })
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
