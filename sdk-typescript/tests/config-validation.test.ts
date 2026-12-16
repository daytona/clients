/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Client configuration checked before any request: boolean options are
// booleans, and get()'s toolbox URL override is an http(s) URL. The Python
// twin is sdk-python/tests/test_config_validation.py.

import { Daytona, resetTargetDeprecationWarningForTests, setV0ModuleLoaderForTests } from '../src/Daytona'
import { clientConnectionConfig as resolveClientConfig } from '../src/v2/clientConfig'
import { eventsHubConfig } from '../src/v2/events'
import type { DaytonaConfig } from '../src/index'
import { clientAt } from './helpers/client'
import { startFakeApi } from './networkPolicyTestServer'
import { assertToolboxOverrideUrl } from '../src/v2/toolboxUrl'
import type { PlannedResponse } from './networkPolicyTestServer'

const BAD_REQUEST = { name: 'BadRequestError', statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' }

describe('boolean config options', () => {
  // SAFETY: every `as never` is a deliberately invalid plain-JavaScript value.
  it.each([
    ['sharedHub', { sharedHub: 'no' as never }, 'sharedHub must be a boolean'],
    ['sharedHub', { sharedHub: 0 as never }, 'sharedHub must be a boolean'],
    ['otelEnabled', { otelEnabled: 'yes' as never }, 'otelEnabled must be a boolean'],
    ['otelEnabled', { otelEnabled: 1 as never }, 'otelEnabled must be a boolean'],
    ['events.enabled', { events: { enabled: 'no' as never } }, 'events.enabled must be a boolean'],
  ] as const)('refuses a non-boolean %s (%j) when the v2 client is built', (_name, config, message) => {
    const root = new Daytona({ apiKey: 'key', ...config } as DaytonaConfig)
    expect(() => root.v2).toThrow(expect.objectContaining({ ...BAD_REQUEST, message }) as Error)
  })

  it.each([true, false])('accepts %s for every boolean option', async (value) => {
    const root = new Daytona({ apiKey: 'key', sharedHub: value, otelEnabled: false, events: { enabled: value } })
    expect(root.v2).toBeDefined()
    await root.close()
  })

  it('refuses a non-boolean otelEnabled before the v0 client is loaded', () => {
    const loader = jest.fn(() => ({}))
    const root = setV0ModuleLoaderForTests(new Daytona({ apiKey: 'key', otelEnabled: 'yes' as never }), loader)
    expect(() => root.v0).toThrow(expect.objectContaining({ ...BAD_REQUEST, message: 'otelEnabled must be a boolean' }) as Error)
    expect(loader).not.toHaveBeenCalled()
  })
})

describe('get() toolbox URL override', () => {
  const URL_MESSAGE = 'toolboxUrl must be an http(s) URL with a host and no query or fragment'

  it.each([
    ['an unsupported scheme', 'ftp://toolbox.example/sbx', URL_MESSAGE],
    ['a relative URL', 'toolbox.example/sbx', URL_MESSAGE],
    ['text that is no URL', 'not a url', URL_MESSAGE],
    ['a URL without a host', 'https://', URL_MESSAGE],
    ['a scheme without slashes', 'http:toolbox.example', URL_MESSAGE],
    ['a query', 'https://toolbox.example/sbx?x=1', URL_MESSAGE],
    ['an empty query', 'https://toolbox.example/sbx?', URL_MESSAGE],
    ['a fragment', 'https://toolbox.example/sbx#top', URL_MESSAGE],
    ['an invalid port', 'https://toolbox.example:99999/sbx', URL_MESSAGE],
    ['surrounding whitespace', ' https://toolbox.example/sbx', URL_MESSAGE],
    ['whitespace in the path', 'https://toolbox.example/s bx', URL_MESSAGE],
    ['an empty authority', 'https:///toolbox.example/sbx', URL_MESSAGE],
    ['a backslash in the authority', 'https://toolbox.example\\sbx', URL_MESSAGE],
    ['a percent-encoded host', 'http://%41.toolbox.example/sbx', URL_MESSAGE],
    ['an IPv6 zone ID', 'http://[fe80::1%25eth0]:8080/sbx', URL_MESSAGE],
    ['a placeholder in the host', 'https://{sandboxId}.toolbox.example/', 'the {sandboxId} placeholder in a toolbox URL is only supported in the path'],
  ] as const)('refuses %s before any request', async (_name, toolboxUrl, message) => {
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    try {
      const error = await client.v2.get('sbx', { toolboxUrl }).then(() => undefined, (caught: unknown) => caught)
      expect(error).toMatchObject(BAD_REQUEST)
      expect((error as Error).message).toContain(message)
      expect(api.requests).toHaveLength(0)
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each([
    ['an https URL', 'https://toolbox.example/sandboxes/sbx', 'https://toolbox.example/sandboxes/sbx'],
    ['an upper-case scheme and a port', 'HTTP://127.0.0.1:8080/', 'HTTP://127.0.0.1:8080'],
    ['an IPv6 host', 'http://[::1]:8080/sbx', 'http://[::1]:8080/sbx'],
    ['userinfo', 'https://user@toolbox.example/sbx', 'https://user@toolbox.example/sbx'],
    ['a path placeholder', 'https://toolbox.example/{sandboxId}/tools', 'https://toolbox.example/sbx/tools'],
    ['the snake_case placeholder', 'https://toolbox.example/{sandbox_id}', 'https://toolbox.example/sbx'],
  ] as const)('accepts %s', async (_name, toolboxUrl, resolved) => {
    const planned: PlannedResponse[] = []
    const api = await startFakeApi(planned)
    planned.push({ status: 200, body: { id: 'sbx', class: 'linux', name: 'sbx', status: 'running', cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, port_map: [], region_id: 'region-a', toolbox_proxy_url: `${api.url}/toolbox` } })
    const client = clientAt(api.url)
    try {
      const sandbox = await client.v2.get('sbx', { toolboxUrl })
      expect(sandbox.id).toBe('sbx')
      // The override, not the API's toolbox URL, is where toolbox calls go.
      expect(Reflect.get(sandbox, 'toolboxProxyUrl')).toBe(resolved)
      expect(api.requests).toHaveLength(1)
    } finally {
      await client.close()
      await api.close()
    }
  })
})

// One toolbox URL override rule in every SDK: the same lists are in
// sdk-python/tests/test_config_validation.py and sdk-go/toolbox_url_validation_test.go.
const SAME_RULE_REFUSED: readonly string[] = [
  // A lone surrogate; Go's list has its UTF-8 form (invalid UTF-8).
  'https://toolbox.example/tools\ud800x',
  "http://%C3%A9.example/x",
  "http://fe80::1/x",
  "http://[xyz]/x",
  "https://user\\x@toolbox.example/x",
  "https://toolbox.example/tools\u0085x",
  "https://toolbox.example/tools\u0080x",
  "https://toolbox.example/tools\u009fx",
  "https://toolbox.example/tools\ufeffx",
  "https://toolbox.example/tools\u00a0x",
  "https://toolbox.example/tools\u3000x",
  "https://toolbox\u0080.example/tools",
  "https://toolbox\ufeff.example/tools",
  "http://a|b.example/x",
  "http://a<b.example/x",
  "http://a\"b.example/x",
  "http://a^b.example/x",
  "http://a{b.example/x",
  "http://[fe80::1%25eth0]:8080/x",
  "http://%41.example/x",
  "https://toolbox.example:99999/x",
  "https://h:+80/x",
]
const SAME_RULE_ACCEPTED: readonly string[] = [
  // A paired surrogate is an astral character (U+1F600), accepted in every SDK.
  'https://toolbox.example/tools\ud83d\ude00x',
  "https://toolbox.example/tools%20x",
  "http://my_host.example/x",
  "http://xn--bcher-kva.example/x",
  "http://b\u00fccher.example/x",
  "http://[::1]:8080/x",
  "https://user@toolbox.example/x",
  "https://toolbox.example:65535/{sandboxId}",
  "http://127.0.0.1/x",
]

describe('the toolbox URL override rule shared with Python and Go', () => {
  it.each(SAME_RULE_REFUSED)('refuses %j', (url) => {
    expect(() => assertToolboxOverrideUrl(url, 'toolboxUrl')).toThrow(expect.objectContaining(BAD_REQUEST) as Error)
  })

  it.each(SAME_RULE_ACCEPTED)('accepts %j', (url) => {
    expect(() => assertToolboxOverrideUrl(url, 'toolboxUrl')).not.toThrow()
  })
})

// #569: `null` for an optional config field means unset, as Python reads
// `None`. Inside `events`, `reconcileIntervalSeconds: null` disables the
// timer, as Python's `reconcile_interval=None` does.
describe('null config fields', () => {
  const OPTIONAL_FIELDS = ['jwtToken', 'projectId', 'requestTimeoutSeconds', 'maxResponseBytes', 'otelEnabled', 'otelApi', 'connectionPoolMaxsize', 'sharedHub', 'events'] as const

  it.each(OPTIONAL_FIELDS)('reads %s: null as unset in the v2 client config', (field) => {
    const unset = resolveClientConfig({ apiKey: 'key' })
    const withNull = resolveClientConfig({ apiKey: 'key', [field]: null })
    expect(withNull).toEqual(unset)
  })

  it('reads apiKey: null as unset, so DAYTONA_API_KEY applies', () => {
    const saved = process.env['DAYTONA_API_KEY']
    process.env['DAYTONA_API_KEY'] = 'ambient-key'
    try {
      expect(resolveClientConfig({ apiKey: null }).apiKey).toBe('ambient-key')
    } finally {
      if (saved === undefined) delete process.env['DAYTONA_API_KEY']
      else process.env['DAYTONA_API_KEY'] = saved
    }
  })

  it('builds the root and v2 clients with every optional field null, without the target warning', async () => {
    resetTargetDeprecationWarningForTests()
    const emit = jest.spyOn(process, 'emitWarning').mockImplementation(() => undefined)
    try {
      const root = new Daytona({
        apiKey: 'key', jwtToken: null, organizationId: null, target: null, projectId: null, requestTimeoutSeconds: null, maxResponseBytes: null,
        otelEnabled: null, otelApi: null, otelPackagesDir: null, connectionPoolMaxsize: null, sharedHub: null, events: null,
      })
      expect(root.v2).toBeDefined()
      expect(emit).not.toHaveBeenCalled()
      await root.close()
    } finally {
      emit.mockRestore()
    }
  })

  it('reads null events settings as Python reads None', () => {
    expect(eventsHubConfig({ enabled: null, reconcileIntervalSeconds: null, idleCloseSeconds: null })).toEqual({ enabled: undefined, reconcileIntervalMs: 0, idleCloseMs: undefined })
    expect(eventsHubConfig({})).toEqual({ enabled: undefined, reconcileIntervalMs: undefined, idleCloseMs: undefined })
  })
})
