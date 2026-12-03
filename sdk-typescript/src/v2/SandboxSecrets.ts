/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosResponse } from 'axios'
import type { SandboxSecretAttachment, SandboxSecretBinding, SandboxSecretsInfo } from './types.js'
import { badRequest, optionKeys, snapshotOptions } from './options.js'
import { deepFrozen } from './frozen.js'
import { hasLoneSurrogate } from './pyText.js'

const ATTACHMENT_KEYS = optionKeys<SandboxSecretAttachment>()({ name: true, env: true })

/**
 * The `secrets` request field of a create or a replacement, checked before any
 * request. Only create refuses empty names: replacement keeps accepting them.
 */
export function serializeSandboxSecretsInput(secrets: readonly (string | SandboxSecretAttachment)[], { creating = false } = {}): { secrets: (string | SandboxSecretAttachment)[] } {
  if (!Array.isArray(secrets)) throw badRequest('sandbox secrets must be an array of names or attachments')
  return {
    secrets: Array.from(secrets, (item: unknown) => {
      if (typeof item === 'string') {
        if (creating && item === '') throw badRequest('sandbox secret names must not be empty')
        if (hasLoneSurrogate(item)) throw badRequest('sandbox secret names must not contain a lone surrogate')
        return item
      }
      if (typeof item !== 'object' || item === null || Array.isArray(item)) throw badRequest('sandbox secrets must contain names or attachments')
      const attachment = snapshotOptions('SandboxSecretAttachment', item as SandboxSecretAttachment, ATTACHMENT_KEYS)
      if (typeof attachment?.name !== 'string') throw badRequest('sandbox secret attachment name must be a string')
      if (creating && attachment.name === '') throw badRequest('sandbox secret names must not be empty')
      if (attachment.env != null && typeof attachment.env !== 'string') throw badRequest('sandbox secret attachment env must be a string')
      if (hasLoneSurrogate(attachment.name)) throw badRequest('sandbox secret attachment name must not contain a lone surrogate')
      // An empty alias is no alias, as in Go, whose empty Env is omitted.
      if (!attachment.env) return { name: attachment.name }
      if (hasLoneSurrogate(attachment.env)) throw badRequest('sandbox secret attachment env must not contain a lone surrogate')
      return attachment
    }),
  }
}

export function parseSandboxSecretsResponse(response: AxiosResponse<unknown>): SandboxSecretsInfo {
  const data = recordValue(response.data, 'sandbox secrets response')
  const etagHeader = response.headers.etag
  if (typeof etagHeader !== 'string' || etagHeader.length === 0) {
    throw badRequest('sandbox secrets response is missing the ETag header')
  }
  return deepFrozen({
    secrets: requiredStringArray(data.secrets, 'secrets'),
    desiredRevision: requiredInteger(data.desired_revision, 'desired_revision'),
    etag: etagHeader,
    appliedRevision: optionalInteger(data.applied_revision, 'applied_revision'),
    status: optionalString(data.status),
    error: optionalString(data.error),
    captureStatus: optionalString(data.capture_status),
    captureUnresolvedCount: optionalInteger(data.capture_unresolved_count, 'capture_unresolved_count'),
    bindings: bindingsValue(data.bindings),
  })
}

// Optional in the contract: absent (or null, as for the other optional
// fields) reads as no bindings.
function bindingsValue(value: unknown): SandboxSecretBinding[] {
  if (value === undefined || value === null) return []
  if (!Array.isArray(value)) throw badRequest('bindings must be an array of objects')
  return value.map((item: unknown, index) => {
    if (!isRecord(item)) throw badRequest(`bindings[${index}] must be an object`)
    if (typeof item.name !== 'string') throw badRequest(`bindings[${index}].name must be a string`)
    if (typeof item.env !== 'string') throw badRequest(`bindings[${index}].env must be a string`)
    return { name: item.name, env: item.env }
  })
}

function requiredStringArray(value: unknown, fieldName: string): string[] {
  if (!Array.isArray(value) || value.some((item) => typeof item !== 'string')) {
    throw badRequest(`${fieldName} must be an array of strings`)
  }
  return [...value]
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
