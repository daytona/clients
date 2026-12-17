/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { concealFields, credentialSafeDiagnostics, credentialSafeInspection } from '../diagnostics.js'
import { deepFrozen } from './frozen.js'
import { assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import { assertKnownOptions, badRequest, optionKeys } from './options.js'
import type { CreateAccessTokenOptions, SandboxAccessToken } from './types.js'

export interface McpEndpointOptions {
  /** Positive whole seconds, at most 3600; omitted uses the deployment default. */
  readonly ttlSeconds?: number
}

/**
 * Connection details for one sandbox. `headers` carries the bearer: pass it to
 * the MCP client (JSON serialization keeps it) but never log it; console and
 * `util.inspect` output redact it. Renew before `expiresAt`.
 */
export interface McpEndpoint {
  readonly url: string
  readonly headers: Readonly<Record<string, string>>
  /** RFC 3339 expiry of the bearer. */
  readonly expiresAt: string
  readonly recommendedTimeoutSeconds: number
}

interface McpBinding {
  /** The handle's toolbox URL; throws when the client refuses it. */
  toolboxUrl(): string | undefined
  createAccessToken(options: CreateAccessTokenOptions): Promise<SandboxAccessToken>
}

const ENDPOINT_KEYS = optionKeys<McpEndpointOptions>()({ ttlSeconds: true })

/** Sandbox-scoped MCP connection helper; obtain it from sandbox.mcp. */
export class SandboxMcpService {
  /** @internal */
  constructor(token: Internal, sandbox: McpBinding)
  /** Built by the SDK: get it from a sandbox. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, private readonly sandbox: McpBinding) {
    assertInternal(token, 'SandboxMcpService')
    concealFields(this, ['sandbox'])
    credentialSafeDiagnostics(this, () => ({ type: 'SandboxMcpService' }))
  }

  /** Mint a new, restricted bearer; this does not contact or resume the MCP server. */
  public async endpoint(options: McpEndpointOptions = {}): Promise<McpEndpoint> {
    assertKnownOptions('McpEndpointOptions', options, ENDPOINT_KEYS)
    const ttlSeconds = options.ttlSeconds
    if (ttlSeconds !== undefined && (
      !Number.isInteger(ttlSeconds) || ttlSeconds <= 0 || ttlSeconds > 3600
    )) {
      throw badRequest('ttlSeconds must be a positive whole number of seconds at most 3600; ask for a new endpoint for a longer run')
    }
    const baseUrl = this.sandbox.toolboxUrl()
    if (!baseUrl) throw badRequest('sandbox handle has no toolbox URL; fetch the sandbox with get(id) (or pass toolboxUrl)')
    // /mcp is appended to the path, which a query or fragment would follow.
    if (baseUrl.includes('?') || baseUrl.includes('#')) {
      throw badRequest('sandbox toolbox URL has a query or fragment, so it has no MCP endpoint')
    }
    const grant = { operations: ['toolbox:exec', 'toolbox:fs'], ports: [] }
    const token = await this.sandbox.createAccessToken(
      ttlSeconds === undefined ? grant : { ...grant, ttlSeconds },
    )
    // Inspection-only redaction, as for SandboxAccessToken: agent frameworks
    // serialize client configuration (often as JSON for a subprocess), so
    // JSON and object spread must keep the bearer.
    const headers = credentialSafeInspection(
      { Authorization: `Bearer ${token.accessToken}` },
      () => ({ Authorization: '[REDACTED]' }),
    )
    const result: McpEndpoint = {
      url: `${baseUrl.replace(/\/$/, '')}/mcp`,
      headers,
      expiresAt: token.expiresAt,
      recommendedTimeoutSeconds: 660,
    }
    credentialSafeInspection(result, () => ({
      type: 'McpEndpoint',
      // A toolboxUrl override may carry credentials in its userinfo, which
      // ends at the authority's last '@', as URL parsing reads it.
      url: result.url.replace(/^([a-z][a-z0-9+.-]*:\/\/)[^/?#]*@/i, '$1[REDACTED]@'),
      expiresAt: result.expiresAt,
      recommendedTimeoutSeconds: result.recommendedTimeoutSeconds,
    }))
    return deepFrozen(result)
  }
}
