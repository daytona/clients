/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { DaytonaError } from '../errors/DaytonaError'

/** Hosts a plain `http:` URL from the API may name, as written (case aside). */
const LOOPBACK_HOSTS = new Set(['localhost', '127.0.0.1', '[::1]'])

function hasControlCharacter(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) return true
  }
  return false
}

/**
 * The host name of `raw` as written, after `scheme://` and any userinfo
 * (brackets kept), or undefined when it has none. The WHATWG parser would
 * supply a host for `https:///x` or `http:/x`, and rewrites hosts (`127.1` to
 * `127.0.0.1`), so the raw authority is read, as the Python, Ruby and Go SDKs
 * read it.
 */
function writtenHostname(raw: string): string | undefined {
  const authority = /^[a-z][a-z0-9+.-]*:\/\/([^/?#]*)/i.exec(raw)?.[1]
  if (authority === undefined) return undefined
  const hostPort = authority.slice(authority.lastIndexOf('@') + 1)
  const host = hostPort.startsWith('[')
    ? hostPort.slice(0, hostPort.indexOf(']') + 1)
    : (hostPort.split(':', 1)[0] ?? '')
  return host === '' || host === '[]' ? undefined : host.toLowerCase()
}

/**
 * Whether the SDK may send the caller's credential to `url`, a URL the API
 * returned (a toolbox proxy URL, a build logs URL, the analytics API URL), checked exactly as given:
 * no ASCII control character, no backslash, no leading or trailing space, a host, and
 * `https:`, or plain `http:` to a loopback host (`localhost`, `127.0.0.1`,
 * `[::1]`, as written, case aside) or when the client's own API URL `apiUrl`
 * is plain `http:`. The Python, Ruby, Go and Java SDKs apply the same rule.
 *
 * @internal
 */
export function apiSuppliedUrlAllowed(url: unknown, apiUrl: string | undefined): boolean {
  if (typeof url !== 'string') return false
  // The WHATWG parser strips surrounding spaces and drops tabs and newlines,
  // so the URL is checked before anything parses it.
  // A backslash makes URL parsers disagree on the host, so it is refused anywhere.
  if (url.startsWith(' ') || url.endsWith(' ') || hasControlCharacter(url) || url.includes('\\')) return false
  const host = writtenHostname(url)
  if (host === undefined) return false
  let parsedHost: string
  try {
    parsedHost = new URL(url).hostname.toLowerCase()
  } catch {
    return false
  }
  const scheme = /^([a-z][a-z0-9+.-]*):/i.exec(url)?.[1]?.toLowerCase()
  if (scheme === 'https') return true
  if (scheme !== 'http') return false
  // The parsed host must agree, so userinfo cannot make another host look like one.
  if (LOOPBACK_HOSTS.has(host) && LOOPBACK_HOSTS.has(parsedHost)) return true
  return apiUrl !== undefined && /^http:/i.test(apiUrl)
}

/** The message of a toolbox URL from the API that the SDK refuses; it names neither the URL nor a credential. */
export const REFUSED_TOOLBOX_URL_MESSAGE =
  "The toolbox URL the API returned for this sandbox is not a usable https URL; plain http is accepted only for a loopback host or when the client's API URL uses http"

/** The message of a build logs URL from the API that the SDK refuses; it names neither the URL nor a credential. */
export const REFUSED_BUILD_LOGS_URL_MESSAGE =
  "The build logs URL the API returned is not a usable https URL; plain http is accepted only for a loopback host or when the client's API URL uses http"

/** The message of an analytics API URL from the API that the SDK refuses; it names neither the URL nor a credential. */
export const REFUSED_ANALYTICS_URL_MESSAGE =
  "The analytics API URL the API returned is not a usable https URL; plain http is accepted only for a loopback host or when the client's API URL uses http"

/** The message of a credentialed request answered with a redirect. */
export const REDIRECT_NOT_FOLLOWED_MESSAGE = 'The server answered with a redirect, which the SDK does not follow'

/**
 * The follow URL of a build log stream the API returned.
 *
 * @throws {DaytonaError} If the URL may not be used; the error names no URL.
 * @internal
 */
export function buildLogsFollowUrl(url: string, apiUrl: string | undefined, sandboxId?: string): string {
  if (!apiSuppliedUrlAllowed(url, apiUrl)) {
    // A sandbox exists by then: name it, so the caller can find and delete it.
    const created = sandboxId
      ? ` Sandbox ${sandboxId} was created; use daytona.get('${sandboxId}') to check on it, and pass the returned Sandbox to daytona.delete() to remove it.`
      : ''
    throw new DaytonaError(REFUSED_BUILD_LOGS_URL_MESSAGE + created)
  }
  return `${url}?follow=true`
}

/**
 * Whether `response` is a redirect the SDK did not follow: a 3xx, or the opaque
 * response (`type` `opaqueredirect`, status 0) a manual-redirect fetch gives in browsers.
 *
 * @internal
 */
export function isUnfollowedRedirect(response: Response): boolean {
  return (
    response.type === 'opaqueredirect' || response.status === 0 || (response.status >= 300 && response.status < 400)
  )
}

/**
 * Fetches a build log stream with the client's headers, following no redirect.
 *
 * @throws {DaytonaError} If the server answers with a redirect.
 * @internal
 */
export async function fetchBuildLogs(url: string, headers: Record<string, string> | undefined): Promise<Response> {
  const response = await fetch(url, { method: 'GET', headers, redirect: 'manual' })
  if (isUnfollowedRedirect(response)) {
    await response.body?.cancel().catch(() => undefined)
    throw new DaytonaError(REDIRECT_NOT_FOLLOWED_MESSAGE)
  }
  return response
}

/** Configurations whose toolbox URL the SDK refused. */
const refusedToolboxConfigs = new WeakSet<object>()

/**
 * Records whether the toolbox URL behind `config` (its `basePath`) may be used.
 *
 * @internal
 */
export function setToolboxUrlAllowed(config: object, allowed: boolean): void {
  if (allowed) refusedToolboxConfigs.delete(config)
  else refusedToolboxConfigs.add(config)
}

/**
 * Throws before a toolbox request is sent when the toolbox URL behind `config` was refused.
 *
 * @throws {DaytonaError} If the toolbox URL may not be used; the error names no URL.
 * @internal
 */
export function ensureToolboxUrlAllowed(config: object | undefined): void {
  if (config && refusedToolboxConfigs.has(config)) throw new DaytonaError(REFUSED_TOOLBOX_URL_MESSAGE)
}

/**
 * The API URL a generated API object (`SandboxApi`, `SnapshotsApi`) sends to.
 *
 * @internal
 */
export function apiUrlOf(api: unknown): string | undefined {
  const basePath = (api as { configuration?: { basePath?: unknown } } | undefined)?.configuration?.basePath
  return typeof basePath === 'string' ? basePath : undefined
}
