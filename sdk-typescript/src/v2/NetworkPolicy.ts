/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosResponse } from 'axios'
import { BadRequestError } from './errors/DaytonaError.js'
import type { NetworkPolicy, NetworkPolicyInfo, NetworkPolicyInput, OutboundProxy } from './types.js'
import { badRequest, enumerableKeys } from './options.js'
import { deepFrozen } from './frozen.js'

const INPUT_FIELDS = new Set(['blockAll', 'allowCidrs', 'allowDomains', 'outboundProxy', 'passthroughDomains'])
const OUTBOUND_PROXY_FIELDS = new Set(['url', 'credentialsSecret', 'transparentTcp'])

export function createNetworkPolicyCreateField(options: { readonly networkPolicy?: NetworkPolicyInput | null }): Record<string, unknown> | null | undefined {
  if (!Object.prototype.hasOwnProperty.call(options, 'networkPolicy')) return undefined
  const value = options.networkPolicy
  if (value === undefined) return undefined
  return value === null ? null : serializeNetworkPolicyInput(value)
}

export function serializeNetworkPolicyInput(input: unknown): Record<string, unknown> {
  if (!isRecord(input)) {
    throw new BadRequestError('networkPolicy must be an object', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  // An unknown inherited enumerable key or an enumerable symbol key is refused, as for options objects.
  const unknownFields = enumerableKeys('networkPolicy', input).filter((field) => !INPUT_FIELDS.has(field))
  if (unknownFields.length > 0) {
    throw new BadRequestError(`networkPolicy contains unknown fields: ${unknownFields.join(', ')}`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  // An explicitly `undefined` optional field is the same as an omitted one
  // (computed optionals), while `null` and `[]` keep their distinct meanings.
  const body: Record<string, unknown> = {}
  let blockAll: boolean | undefined
  if (input.blockAll !== undefined && input.blockAll !== null) {
    if (typeof input.blockAll !== 'boolean') {
      throw new BadRequestError('networkPolicy.blockAll must be a boolean', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    }
    blockAll = input.blockAll
  }
  let allowCidrs: string[] | undefined
  if (input.allowCidrs !== undefined) {
    allowCidrs = requestStringArray(input.allowCidrs, 'networkPolicy.allowCidrs')
    body.allow_cidrs = allowCidrs
  }
  let allowDomains: string[] | null | undefined
  if (input.allowDomains !== undefined) {
    allowDomains = input.allowDomains === null ? null : requestStringArray(input.allowDomains, 'networkPolicy.allowDomains')
    body.allow_domains = allowDomains
  }
  if (allowDomains !== undefined && allowDomains !== null && blockAll === false) {
    // Same code as the API's own 400 (the server catalog is upper case), so
    // callers can key on one value whichever side refused.
    throw new BadRequestError(
      'network_policy allow_domains requires block_all to be true or omitted',
      { statusCode: 400, code: 'NETWORK_POLICY_DOMAINS_REQUIRE_BLOCK_ALL', source: 'SDK' },
    )
  }
  // Without a domain list the API leaves blockAll false, and an open policy
  // ignores allowCidrs: refused, so an allow list never creates an open sandbox.
  if (allowCidrs !== undefined && allowCidrs.length > 0 && blockAll !== true && (allowDomains === undefined || allowDomains === null)) {
    throw badRequest('network_policy allow_cidrs restricts egress only with block_all set to true or with allow_domains; without them the policy is open')
  }
  if (blockAll !== undefined) {
    body.block_all = blockAll
  }
  if (input.outboundProxy !== undefined) {
    body.outbound_proxy = input.outboundProxy === null ? null : serializeOutboundProxy(input.outboundProxy)
  }
  if (input.passthroughDomains !== undefined) {
    const passthrough = requestStringArray(input.passthroughDomains, 'networkPolicy.passthroughDomains')
    // Empty is the default (every allowed domain is terminated), as in Go,
    // whose empty PassthroughDomains is omitted.
    if (passthrough.length > 0) body.passthrough_domains = passthrough
  }
  return body
}

function serializeOutboundProxy(input: unknown): Record<string, unknown> {
  if (!isRecord(input)) {
    throw badRequest('networkPolicy.outboundProxy must be an object')
  }
  // An unknown inherited enumerable key or an enumerable symbol key is refused, as for options objects.
  const unknownFields = enumerableKeys('networkPolicy.outboundProxy', input).filter((field) => !OUTBOUND_PROXY_FIELDS.has(field))
  if (unknownFields.length > 0) {
    throw badRequest(`networkPolicy.outboundProxy contains unknown fields: ${unknownFields.join(', ')}`)
  }
  const url = input.url
  if (typeof url !== 'string') {
    throw badRequest('networkPolicy.outboundProxy.url must be a string')
  }
  const body: Record<string, unknown> = { url }
  const secret = input.credentialsSecret
  if (secret !== undefined) {
    if (secret !== null && typeof secret !== 'string') {
      throw badRequest('networkPolicy.outboundProxy.credentialsSecret must be a string')
    }
    // An empty secret is no credentials, as in Go, whose empty
    // CredentialsSecret is omitted.
    if (secret !== '') {
      // The API sends credentials to the proxy only over TLS.
      if (secret !== null && url.slice(0, 8).toLowerCase() !== 'https://') {
        throw badRequest('networkPolicy.outboundProxy.url must use https when credentialsSecret is set')
      }
      body.credentials_secret = secret
    }
  }
  const transparentTcp = input.transparentTcp
  if (transparentTcp !== undefined && requiredBoolean(transparentTcp, 'networkPolicy.outboundProxy.transparentTcp')) {
    body.transparent_tcp = true
  }
  return body
}

export function parseNetworkPolicyResponse(response: AxiosResponse<unknown>): NetworkPolicyInfo {
  const data = recordValue(response.data, 'network policy response')
  const etagHeader = response.headers.etag
  if (typeof etagHeader !== 'string' || etagHeader.length === 0) {
    throw badRequest('network_policy response is missing the ETag header')
  }
  return deepFrozen({
    desired: optionalNetworkPolicy(data.desired, 'desired'),
    desiredRevision: requiredInteger(data.desired_revision, 'desired_revision'),
    etag: etagHeader,
    applied: optionalNetworkPolicy(data.applied, 'applied'),
    appliedRevision: optionalInteger(data.applied_revision, 'applied_revision'),
    appliedStartId: optionalString(data.applied_start_id),
    status: optionalString(data.status),
    error: optionalString(data.error),
  })
}

function optionalNetworkPolicy(value: unknown, fieldName: string): NetworkPolicy | undefined {
  if (value === undefined || value === null) return undefined
  const data = recordValue(value, fieldName)
  const policy: NetworkPolicy = {
    version: requiredInteger(data.version, `${fieldName}.version`),
    blockAll: requiredBoolean(data.block_all, `${fieldName}.block_all`),
    allowCidrs: responseStringArray(data.allow_cidrs, `${fieldName}.allow_cidrs`),
    allowDomains: optionalResponseStringArray(data.allow_domains, `${fieldName}.allow_domains`),
    passthroughDomains: optionalResponseStringArray(data.passthrough_domains, `${fieldName}.passthrough_domains`) ?? [],
  }
  const outboundProxy = optionalOutboundProxy(data.outbound_proxy, `${fieldName}.outbound_proxy`)
  return outboundProxy === undefined ? policy : { ...policy, outboundProxy }
}

function optionalOutboundProxy(value: unknown, fieldName: string): OutboundProxy | undefined {
  if (value === undefined || value === null) return undefined
  const data = recordValue(value, fieldName)
  if (typeof data.url !== 'string') {
    throw badRequest(`${fieldName}.url must be a string`)
  }
  const secret = data.credentials_secret
  if (secret !== undefined && secret !== null && typeof secret !== 'string') {
    throw badRequest(`${fieldName}.credentials_secret must be a string`)
  }
  const proxy = typeof secret === 'string' ? { url: data.url, credentialsSecret: secret } : { url: data.url }
  const transparentTcp = data.transparent_tcp
  if (transparentTcp === undefined || transparentTcp === null) return proxy
  return { ...proxy, transparentTcp: requiredBoolean(transparentTcp, `${fieldName}.transparent_tcp`) }
}

function requestStringArray(value: unknown, fieldName: string): string[] {
  if (!Array.isArray(value) || value.some((item) => typeof item !== 'string')) {
    throw new BadRequestError(`${fieldName} must be an array of strings`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  return [...value]
}

function responseStringArray(value: unknown, fieldName: string): string[] {
  if (!Array.isArray(value) || value.some((item) => typeof item !== 'string')) {
    throw badRequest(`${fieldName} must be an array of strings`)
  }
  return [...value]
}

function optionalResponseStringArray(value: unknown, fieldName: string): string[] | undefined {
  if (value === undefined || value === null) return undefined
  return responseStringArray(value, fieldName)
}

function requiredBoolean(value: unknown, fieldName: string): boolean {
  if (typeof value === 'boolean') return value
  throw badRequest(`${fieldName} must be a boolean`)
}

function requiredInteger(value: unknown, fieldName: string): number {
  if (typeof value === 'number' && Number.isInteger(value)) return value
  throw badRequest(`${fieldName} must be an integer`)
}

function optionalInteger(value: unknown, fieldName: string): number | undefined {
  if (value === undefined || value === null) return undefined
  return requiredInteger(value, fieldName)
}

function optionalString(value: unknown): string | undefined {
  return typeof value === 'string' ? value : undefined
}

function recordValue(value: unknown, fieldName: string): Record<string, unknown> {
  if (isRecord(value)) return value
  throw badRequest(`${fieldName} must be an object`)
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export type { NetworkPolicyInput }
