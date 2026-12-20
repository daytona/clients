/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosResponse } from 'axios'

import { Daytona } from '../src/v2/Daytona'
import { parseNetworkPolicyResponse, serializeNetworkPolicyInput } from '../src/v2/NetworkPolicy'
import { BadRequestError } from '../src/v2/index'

import { lazySandbox } from './lazySandbox'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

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

function policyResponse(desired: Record<string, unknown>): AxiosResponse<unknown> {
  return {
    data: { desired, desired_revision: 1, applied: null },
    headers: { etag: '"np-1"' },
  } as unknown as AxiosResponse<unknown>
}

// Shared with the Python SDK's test_network_policy_passthrough.py.
describe('network policy passthroughDomains', () => {
  it('serializes passthroughDomains as passthrough_domains', () => {
    expect(serializeNetworkPolicyInput({
      allowDomains: ['pinned.example.com', '*.example.org'],
      passthroughDomains: ['pinned.example.com', '*.example.org'],
    })).toEqual({
      allow_domains: ['pinned.example.com', '*.example.org'],
      passthrough_domains: ['pinned.example.com', '*.example.org'],
    })
  })

  it('sends an empty list as given and omits an undefined one', () => {
    expect(serializeNetworkPolicyInput({ allowDomains: [], passthroughDomains: [] })).toEqual({ allow_domains: [], passthrough_domains: [] })
    expect(serializeNetworkPolicyInput({ allowDomains: ['a.example'], passthroughDomains: undefined })).toEqual({ allow_domains: ['a.example'] })
  })

  it('leaves the allowDomains membership check to the API', () => {
    expect(serializeNetworkPolicyInput({ passthroughDomains: ['a.example'] })).toEqual({ passthrough_domains: ['a.example'] })
  })

  it('copies the caller array', () => {
    const domains = ['a.example']
    const body = serializeNetworkPolicyInput({ allowDomains: domains, passthroughDomains: domains })
    domains.push('b.example')
    expect(body.passthrough_domains).toEqual(['a.example'])
  })

  it.each([
    [null],
    ['a.example'],
    [[1]],
    [['a.example', null]],
    [{ 0: 'a.example' }],
  ])('refuses passthroughDomains %j', (value) => {
    const policy = JSON.parse(JSON.stringify({ allowDomains: ['a.example'], passthroughDomains: value }))
    expect(() => serializeNetworkPolicyInput(policy)).toThrow(expect.objectContaining({
      name: 'BadRequestError', statusCode: 400, code: 'BAD_REQUEST', source: 'SDK',
      message: 'networkPolicy.passthroughDomains must be an array of strings',
    }))
  })

  it('reads passthrough_domains when the response carries a non-empty list', () => {
    const info = parseNetworkPolicyResponse(policyResponse({
      version: 2, block_all: true, allow_cidrs: [], allow_domains: ['a.example'], passthrough_domains: ['a.example'],
    }))
    expect(info.desired?.passthroughDomains).toEqual(['a.example'])
    expect(Object.isFrozen(info.desired?.passthroughDomains)).toBe(true)
  })

  it.each([
    [{}],
    [{ passthrough_domains: null }],
    [{ passthrough_domains: [] }],
  ])('leaves passthroughDomains absent for %j', (extra) => {
    const info = parseNetworkPolicyResponse(policyResponse({
      version: 2, block_all: true, allow_cidrs: [], allow_domains: ['a.example'], ...extra,
    }))
    expect(info.desired).not.toHaveProperty('passthroughDomains')
  })

  it.each([
    ['a.example'],
    [[1]],
  ])('refuses a malformed passthrough_domains %j in a response', (value) => {
    expect(() => parseNetworkPolicyResponse(policyResponse({
      version: 2, block_all: true, allow_cidrs: [], allow_domains: ['a.example'], passthrough_domains: value,
    }))).toThrow(expect.objectContaining({
      name: 'BadRequestError', statusCode: 400, code: 'BAD_REQUEST', source: 'SDK',
      message: 'desired.passthrough_domains must be an array of strings',
    }))
  })

  it('sends passthrough_domains on create and update', async () => {
    const policy = {
      version: 2, block_all: true, allow_cidrs: [], allow_domains: ['a.example'], passthrough_domains: ['a.example'],
    }
    const api = await startFakeApi([
      { status: 200, body: { id: 'sbx-a' } },
      { status: 200, body: { id: 'sbx-a', status: 'running' } },
      {
        status: 202,
        headers: { ETag: '"np-2"' },
        body: { desired: policy, desired_revision: 2, applied: null, status: 'pending' },
      },
    ])
    const client = withApiUrl(api.url, () => new Daytona({ apiKey: 'key' }))
    let updated
    try {
      await client.create('python:3.12', { networkPolicy: { allowDomains: ['a.example'], passthroughDomains: ['a.example'] } })
      updated = await lazySandbox(client, 'sbx').updateNetworkPolicy(
        { allowDomains: ['a.example'], passthroughDomains: ['a.example'] },
        { ifMatch: '"np-1"' },
      )
    } finally {
      await api.close()
    }
    const expected = { allow_domains: ['a.example'], passthrough_domains: ['a.example'] }
    expect((jsonBody(sentRequest(api, 3, 0)) as Record<string, unknown>).network_policy).toEqual(expected)
    expect(jsonBody(sentRequest(api, 3, 2))).toEqual(expected)
    expect(updated.desired?.passthroughDomains).toEqual(['a.example'])
  })

  it('accepts passthroughDomains among the known fields', () => {
    expect(() => serializeNetworkPolicyInput(JSON.parse('{"passthroughDomains":[],"passthrough":[]}'))).toThrow(BadRequestError)
    expect(() => serializeNetworkPolicyInput(JSON.parse('{"passthroughDomains":[],"passthrough":[]}'))).toThrow('networkPolicy contains unknown fields: passthrough')
  })
})
