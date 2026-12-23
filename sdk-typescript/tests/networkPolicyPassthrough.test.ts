/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Daytona } from '../src/v2/Daytona'
import { serializeNetworkPolicyInput } from '../src/v2/NetworkPolicy'
import { BadRequestError } from '../src/v2/index'
import { lazySandbox } from './lazySandbox'
import { jsonBody, startFakeApi, type PlannedResponse } from './networkPolicyTestServer'

const DOMAINS = ['pypi.org', '*.example.com']

function withApiUrl<T>(apiUrl: string, callback: () => T): T {
  const previous = process.env.DAYTONA_V2_API_URL
  process.env.DAYTONA_V2_API_URL = apiUrl
  try {
    return callback()
  } finally {
    if (previous === undefined) delete process.env.DAYTONA_V2_API_URL
    else process.env.DAYTONA_V2_API_URL = previous
  }
}

function policyResponse(desired: unknown, status = 202): PlannedResponse {
  return { status, headers: { ETag: '"np-2"' }, body: { desired, desired_revision: 2, status: 'pending' } }
}

describe('network policy passthrough domains', () => {
  it('sends passthroughDomains on create and update and reads them back', async () => {
    const api = await startFakeApi([
      { status: 200, body: { id: 'sbx-a', status: 'running' } },
      policyResponse({ version: 5, block_all: true, allow_cidrs: [], allow_domains: DOMAINS, passthrough_domains: ['*.example.com'] }),
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    let passthrough: readonly string[] | undefined
    try {
      await client.create('python:3.12', { networkPolicy: { allowDomains: DOMAINS, passthroughDomains: ['*.example.com'] }, waitSeconds: 0 })
      const updated = await lazySandbox(client, 'sbx').updateNetworkPolicy(
        { allowDomains: DOMAINS, passthroughDomains: ['*.example.com'] },
        { ifMatch: '"np-1"' },
      )
      passthrough = updated.desired?.passthroughDomains
    } finally {
      await api.close()
    }
    const expected = { allow_domains: DOMAINS, passthrough_domains: ['*.example.com'] }
    expect((jsonBody(api.requests[0]!) as Record<string, unknown>).network_policy).toEqual(expected)
    expect(jsonBody(api.requests[1]!)).toEqual(expected)
    expect(passthrough).toEqual(['*.example.com'])
  })

  it('does not send empty passthroughDomains, as Go omits them', () => {
    expect(serializeNetworkPolicyInput({ allowDomains: DOMAINS, passthroughDomains: [] })).toEqual({ allow_domains: DOMAINS })
  })

  it.each(['*.example.com', [1], null])('refuses passthroughDomains of %j', (value) => {
    expect(() => serializeNetworkPolicyInput({ allowDomains: DOMAINS, passthroughDomains: value })).toThrow(
      new BadRequestError('networkPolicy.passthroughDomains must be an array of strings'),
    )
  })

  it.each([
    [{}, []],
    [{ passthrough_domains: null }, []],
    [{ passthrough_domains: ['a.example'] }, ['a.example']],
  ])('reads %j as passthroughDomains %j', async (wire, expected) => {
    // The API reports version 5 for a policy with passthrough domains, 2 without.
    const version = 'passthrough_domains' in wire && wire.passthrough_domains ? 5 : 2
    const api = await startFakeApi([policyResponse({ version, block_all: true, allow_cidrs: [], ...wire }, 200)])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      const policy = await lazySandbox(client, 'sbx').getNetworkPolicy()
      expect(policy.desired?.passthroughDomains).toEqual(expected)
    } finally {
      await api.close()
    }
  })

  it('refuses passthrough_domains that are not strings in a response', async () => {
    const api = await startFakeApi([policyResponse({ version: 5, block_all: true, allow_cidrs: [], passthrough_domains: [1] }, 200)])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    try {
      await expect(lazySandbox(client, 'sbx').getNetworkPolicy()).rejects.toThrow('desired.passthrough_domains')
    } finally {
      await api.close()
    }
  })
})
