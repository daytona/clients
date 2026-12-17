/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/** Hosts a plain `http:` URL from the API may name, as written (case aside). */
const LOOPBACK_HOSTS = new Set(['localhost', '127.0.0.1', '[::1]'])

/**
 * Whether the host of an absolute `http://` URL, as written (case aside), is a
 * loopback host. The WHATWG parser rewrites hosts (`127.1` to `127.0.0.1`), so
 * the raw authority is read, as Python and Go read it; the parsed host must
 * agree, so userinfo cannot make another host look like one.
 * @internal
 */
export function loopbackHost(raw: string): boolean {
  const authority = raw.slice(raw.indexOf('//') + 2).split(/[/?#]/, 1)[0]!.toLowerCase()
  const hostPort = authority.slice(authority.lastIndexOf('@') + 1)
  const host = hostPort.startsWith('[') ? hostPort.slice(0, hostPort.indexOf(']') + 1) : hostPort.split(':', 1)[0]!
  if (!LOOPBACK_HOSTS.has(host)) return false
  try {
    return LOOPBACK_HOSTS.has(new URL(raw).hostname.toLowerCase())
  } catch {
    return false
  }
}

/**
 * Whether the client may send to `url`, a URL the API returned (a toolbox
 * proxy URL, a build-context part URL): `https:`, or plain `http:` to a
 * loopback host (`localhost`, `127.0.0.1`, `[::1]`, as written) or when the
 * client's own API URL `apiUrl` is plain `http:`. The Python and Go SDKs apply
 * the same rule.
 * @internal
 */
export function apiSuppliedUrlAllowed(url: string, apiUrl: string | undefined): boolean {
  const scheme = /^([a-z][a-z0-9+.-]*):/i.exec(url)?.[1]?.toLowerCase()
  if (scheme === 'https') return true
  if (scheme !== 'http') return false
  if (loopbackHost(url)) return true
  return apiUrl !== undefined && /^http:/i.test(apiUrl)
}

/** The message of a toolbox URL from the API that the client refuses; it names neither the URL nor a credential. */
export const INSECURE_TOOLBOX_URL_MESSAGE =
  "the toolbox URL the API returned for this sandbox does not use https; plain http is accepted only for a loopback host or when the client's API URL uses http"

/** The message of a build-context part URL the client refuses; it names neither the URL nor a credential. */
export const INSECURE_PART_URL_MESSAGE =
  "build context upload response has a part URL that does not use https; plain http is accepted only for a loopback host or when the client's API URL uses http"
