/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ImageBuilder } from '../src/v2/index'
import type { Sandbox } from '../src/v2/index'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'
import type { PlannedResponse } from './networkPolicyTestServer'

const MESSAGE =
  'A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/'
const anthropic = ['sk', 'ant', 'synthetic-example'].join('-')
const openrouter = ['sk', 'or', 'v1', 'synthetic-example'].join('-')
const credentialNames = [
  'ANTHROPIC_API_KEY', 'ANTHROPIC_AUTH_TOKEN', 'CLAUDE_CODE_OAUTH_TOKEN', 'OPENROUTER_API_KEY',
  'OTHER_ANTHROPIC_API_KEY', 'ACME_API_KEY', 'ACME_TOKEN', 'ACME_SECRET', 'ACME_PASSWORD',
  'OPENAI_API_KEY', 'GITHUB_TOKEN', 'AWS_SECRET_ACCESS_KEY', 'AWS_SESSION_TOKEN',
  'DATABASE_PASSWORD', 'DATABASE_PASS', 'DB_PWD', 'CLIENT_SECRET', 'JWT_SIGNING_KEY',
  'ENCRYPTION_KEY', 'SESSION_COOKIE', 'CREDENTIALS', 'API_KEY_PRIMARY', 'SECRET_VALUE',
  'SERVICE_PASSWD', 'SERVICE_PASSPHRASE', 'AUTH', 'AUTHORIZATION', 'myApiKey', 'myClientSecret',
]
const metadataSuffixes = [
  'ID', 'NAME', 'TYPE', 'METHOD', 'SCHEME', 'TTL', 'PATH', 'FILE', 'FILENAME', 'DIR', 'DIRECTORY',
  'URL', 'URI', 'ENDPOINT', 'HOST', 'DOMAIN', 'PORT', 'COUNT', 'LENGTH', 'SIZE', 'LIMIT',
  'ENABLED', 'DISABLED', 'REQUIRED', 'PRESENT', 'EXISTS', 'FORMAT', 'ALGORITHM', 'VERSION',
  'EXPIRY', 'EXPIRES', 'DURATION', 'TIMEOUT', 'PREFIX', 'SUFFIX', 'REF', 'REFERENCE', 'ARN',
  'POLICY', 'SECURE', 'HTTPONLY', 'SAMESITE',
]
const tokenPrefixes = [
  'sk-', 'ghp_', 'gho_', 'ghu_', 'ghs_', 'ghr_', 'github_pat_', 'glpat-', 'npm_',
  'sk_live_', 'sk_test_', 'rk_live_', 'rk_test_', 'xoxb-', 'xoxp-', 'xoxa-', 'xoxr-', 'xoxs-',
  'xapp-', 'AIza', 'ya29.',
]
const jwt = [
  Buffer.from('{"alg":"none"}').toString('base64url'),
  Buffer.from('{"example":true}').toString('base64url'),
  'synthetic-signature',
].join('.')
const pem = (label: string, body = 'synthetic-body'): string =>
  [`-----BEGIN ${label}-----`, body, `-----END ${label}-----`].join('\n')
const created = { id: 'sbx', status: 'running' }
const processRecord = {
  id: 'p', kind: 'exec', state: 'terminal', reason: 'exited', exitCode: 0,
  cwd: '/', stdin: 'closed', keepLogs: 'on_exit_ttl', createdAt: '2026-01-01T00:00:00Z', truncatedHead: false,
}
const logs = { frames: [], nextCursor: '', eof: true, truncatedHead: false }
const session = {
  id: 'ctx', kernel: 'python', kernelProcessId: 'kernel', cwd: '/',
  createdAt: '2026-01-01T00:00:00Z', active: true, processIds: [],
}
const ok = (body: unknown): PlannedResponse => ({ status: 200, body })
const empty = { status: 204, body: '' }
const codeResponses = [ok({ ...processRecord, kind: 'code' }), ok({ reason: 'exited', exitCode: 0 }), ok(logs)]

afterEach(() => jest.restoreAllMocks())

describe('raw credential environment warnings', () => {
  const cases: [string, Record<string, string>, boolean][] = [
    ...credentialNames.map((name): [string, Record<string, string>, boolean] => [
      name, { [name]: 'synthetic-credential' }, true,
    ]),
    ['case-insensitive credential name', { acme_auth_token: ' synthetic-credential ' }, true],
    ...[
      'LOG_LEVEL', 'MONKEY', 'KEYBOARD_LAYOUT', 'TOKENIZERS_PARALLELISM', 'MAX_TOKENS',
      'CLIENT_ID', 'PUBLIC_KEY', 'SSH_PUBLIC_KEY', 'STRIPE_PUBLISHABLE_KEY',
      'servicePublicKey', 'servicePublishableKey', 'GOOGLE_APPLICATION_CREDENTIALS_FILE',
      ...metadataSuffixes.map((suffix) => `TOKEN_${suffix}`),
    ].map((name): [string, Record<string, string>, boolean] => [
      `benign name ${name}`, { [name]: 'ordinary' }, false,
    ]),
    ['Anthropic prefix under a private custom name', { [`PRIVATE_${anthropic}`]: ` ${anthropic} ` }, true],
    ['OpenRouter prefix under a custom name', { CUSTOM: openrouter }, true],
    ...tokenPrefixes.map((prefix): [string, Record<string, string>, boolean] => [
      `recognizable prefix ${prefix}`, { PUBLIC_KEY: `${prefix}${'a'.repeat(24)}` }, true,
    ]),
    ...['AKIA', 'ASIA'].map((prefix): [string, Record<string, string>, boolean] => [
      `cloud access-key identifier ${prefix}`, { TOKEN_FILE: `${prefix}${'A1'.repeat(8)}` }, true,
    ]),
    ...['dtn_', 'dtno_', 'dtnv_'].flatMap((prefix) => [32, 64].map(
      (length): [string, Record<string, string>, boolean] => [
        `Daytona key ${prefix}${length}`, { CUSTOM: `${prefix}${'a'.repeat(length)}` }, true,
      ],
    )),
    ['Daytona invitation token', { CUSTOM: `${['dtni', ''].join('_')}${'a'.repeat(43)}` }, true],
    ['JWT-shaped custom value', { CUSTOM: jwt }, true],
    ['JWT-shaped metadata value', { TOKEN_FILE: jwt }, true],
    ...[
      'PRIVATE KEY', 'RSA PRIVATE KEY', 'EC PRIVATE KEY', 'DSA PRIVATE KEY', 'OPENSSH PRIVATE KEY',
      'ENCRYPTED PRIVATE KEY', 'PGP PRIVATE KEY BLOCK',
    ].map((label): [string, Record<string, string>, boolean] => [
      `complete ${label} frame`, { PUBLIC_KEY: pem(label) }, true,
    ]),
    ['private PEM inside structured text', { CUSTOM: JSON.stringify({ private_key: pem('PRIVATE KEY') }) }, true],
    ...['PUBLIC KEY', 'CERTIFICATE'].map((label): [string, Record<string, string>, boolean] => [
      `public ${label} frame`, { PUBLIC_KEY: pem(label) }, false,
    ]),
    ['blank private PEM body', { CUSTOM: pem('PRIVATE KEY', ' \t\n ') }, false],
    ['private PEM after a blank frame', { PUBLIC_KEY: `${pem('PRIVATE KEY', ' \n')}\n${pem('PRIVATE KEY')}` }, true],
    ['mismatched private PEM frames', { CUSTOM: pem('PRIVATE KEY').replace('END PRIVATE KEY', 'END RSA PRIVATE KEY') }, false],
    ['incomplete private PEM', { CUSTOM: ['-----BEGIN', 'PRIVATE KEY-----'].join(' ') }, false],
    ['short opaque prefix suffix', { CUSTOM: `${tokenPrefixes[0]}${'a'.repeat(19)}` }, false],
    ['invalid opaque prefix suffix', { CUSTOM: `${tokenPrefixes[0]}${'a'.repeat(24)}!` }, false],
    ['case-sensitive opaque prefix', { CUSTOM: `${tokenPrefixes[1].toUpperCase()}${'a'.repeat(24)}` }, false],
    ['short cloud access-key identifier', { CUSTOM: `${['AK', 'IA'].join('')}${'A1'.repeat(7)}` }, false],
    ['invalid Daytona key length', { CUSTOM: `${['dtn', ''].join('_')}${'a'.repeat(33)}` }, false],
    ['short JWT signature', { CUSTOM: `${jwt.slice(0, jwt.lastIndexOf('.'))}.short` }, false],
    ['incomplete JWT', { CUSTOM: jwt.slice(0, jwt.lastIndexOf('.')) }, false],
    ...['pk_live_', 'pk_test_'].map((prefix): [string, Record<string, string>, boolean] => [
      `public payment key ${prefix}`, { PUBLIC_KEY: `${prefix}${'a'.repeat(24)}` }, false,
    ]),
    ['blank and ordinary values', { ANTHROPIC_API_KEY: ' \t ', HOME: '/home/daytona', NORMAL: 'ordinary' }, false],
    ['credential-shaped name alone', { [anthropic]: 'ordinary' }, false],
    ['prefixes without a suffix under custom names', { FIRST: ['sk', 'ant', ''].join('-'), SECOND: ['sk', 'or', 'v1', ''].join('-') }, false],
    ...['dtn_secret_', 'dtns_', 'rlps_'].map((prefix): [string, Record<string, string>, boolean] => [
      `Secret placeholder ${prefix}`, { ACME_API_KEY: ` ${prefix}example ` }, false,
    ]),
    ...['test', 'DuMmY', 'placeholder', 'your-api-key', 'your_api_key', 'CHANGEME'].map((value): [string, Record<string, string>, boolean] => [
      `dummy ${value}`, { ACME_API_KEY: ` ${value} ` }, false,
    ]),
    ...([
      ...['postgresql', 'mysql', 'redis', 'https', 'HtTpS'].map((scheme): [string, string, boolean] => [
        `${scheme} password URL`, `${scheme}://user:synthetic-credential@example.com:5432/db`, true,
      ]),
      ['token username URL', 'https://synthetic-credential@example.com', true],
      ['last authority separator', 'https://user:synthetic-credential@intermediate@example.com', true],
      ...['api_key', 'token', 'password', 'KEY', 'x-amz-signature', 'SIG', 'myClientSecret'].map(
        (name): [string, string, boolean] => [
          `credential query ${name}`, `https://example.com/path?mode=ordinary&${name}=synthetic-credential`, true,
        ],
      ),
      ['recognizable ordinary query value', `https://example.com/?value=${tokenPrefixes[1]}${'a'.repeat(24)}`, true],
      ['credential query first equals', 'https://example.com/?token=synthetic=credential', true],
      ['empty password', 'https://user:@example.com', false],
      ['empty userinfo', 'https://@example.com', false],
      ['ordinary URL and numeric port', 'custom+db://example.com:8443/path?q=ordinary&monkey=value', false],
      ['metadata query keys', 'https://example.com/?token_ttl=3600&secret_name=ordinary&api_key_enabled=true', false],
      ['public query keys', 'https://example.com/?public.key=ordinary&publishable-key=ordinary', false],
      ['unbounded signature word', 'https://example.com/?design=ordinary', false],
      ['credential in fragment', 'https://example.com/#token=synthetic-credential', false],
      ['query-like fragment', 'https://example.com/#fragment?token=synthetic-credential', false],
      ['empty credential query', 'https://example.com/?token=&password', false],
      ['malformed escape in password', 'https://user:%ZZ@example.com', true],
      ['malformed escape in credential query', 'https://example.com/?token=%ZZ', true],
      ['malformed escape in ordinary URL', 'https://example.com/%ZZ?q=%', false],
      ...['dtn_secret_', 'dtns_', 'rlps_'].map((prefix): [string, string, boolean] => [
        `Secret references in URL ${prefix}`,
        `https://user:${prefix}example@example.com/?token=${prefix}example`, false,
      ]),
      ...['test', 'DuMmY', 'placeholder', 'your-api-key', 'your_api_key', 'CHANGEME'].map(
        (value): [string, string, boolean] => [
          `dummy credentials in URL ${value}`, `https://user:${value}@example.com/?token=${value}`, false,
        ],
      ),
    ] satisfies [string, string, boolean][]).map(([label, value, suspicious]): [string, Record<string, string>, boolean] => [
      label, { ACME_TOKEN: value }, suspicious,
    ]),
    ...[
      'http://example.com/key', 'https://example.com/key', 'HTTP://example.com/key',
      'hTtP://example.com/key', 'HTTPS://example.com/key', 'hTtPs://example.com/key',
      '/run/key', './key', '../key', '~/key', 'C:\\keys\\token', 'd:/keys/token',
      '\\\\server\\share\\token', '\\token', '.\\token', '..\\token', '~\\token',
    ].map((value): [string, Record<string, string>, boolean] => [
      `noncredential location ${value}`, { ANTHROPIC_AUTH_TOKEN: ` ${value} ` }, false,
    ]),
  ]

  it('classifies credential names and values without changing the create requests', async () => {
    const api = await startFakeApi(cases.map(() => ok(created)))
    const client = clientAt(api.url)
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      for (const [index, [label, input, suspicious]] of cases.entries()) {
        const env = Object.freeze(input)
        const before = { ...env }
        warn.mockClear()
        const sandbox = await client.v2.create('img', { env, waitSeconds: 0 })
        expect(sandbox.id).toBe('sbx')
        expect(jsonBody(sentRequest(api, index + 1, index))).toMatchObject({ env: before })
        expect(env).toEqual(before)
        expect({ label, warnings: warn.mock.calls }).toEqual({ label, warnings: suspicious ? [[MESSAGE]] : [] })
      }
    } finally {
      await client.close()
      await api.close()
    }
  })

  it('warns once per create despite multiple matches and a same-name Secret attachment', async () => {
    const api = await startFakeApi([ok(created), ok(created)])
    const client = clientAt(api.url)
    const env = Object.freeze({ ANTHROPIC_API_KEY: anthropic, PRIVATE: openrouter })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      for (let call = 0; call < 2; call++) {
        await client.v2.create('img', { env, secrets: ['ANTHROPIC_API_KEY'], waitSeconds: 0 })
      }
      expect(warn.mock.calls).toEqual([[MESSAGE], [MESSAGE]])
      for (const request of api.requests) expect(jsonBody(request)).toMatchObject({ env, secrets: ['ANTHROPIC_API_KEY'] })
      expect(api.requests).toHaveLength(2)
    } finally {
      await client.close()
      await api.close()
    }
  })

  it.each(['macos', 'build'] as const)('warns once for %s creates after all create validation', async (kind) => {
    const image = {
      id: 'img_built', name: 'example', anonymous: false, class: 'linux', status: 'ready',
      region_ids: [], region_id: '', origin: 'build', retention: 'permanent', format_version: 2,
      format_outdated: false, platform: false, default: false, deprecated: false,
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    }
    const api = await startFakeApi(kind === 'build' ? [ok({ id: image.id }), ok(image), ok(created)] : [ok(created)])
    const client = clientAt(api.url)
    const env = Object.freeze({ ANTHROPIC_AUTH_TOKEN: anthropic })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      const sandbox = kind === 'build'
        ? await client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), { env, waitSeconds: 0 })
        : await client.v2.createMacos('macos-image', { env, waitSeconds: 0 })
      expect(sandbox.id).toBe('sbx')
      const count = kind === 'build' ? 3 : 1
      expect(jsonBody(sentRequest(api, count, count - 1))).toMatchObject({ env })
      expect(warn.mock.calls).toEqual([[MESSAGE]])
    } finally {
      await client.close()
      await api.close()
    }
  })

  type EnvOperation = (sandbox: Sandbox, env: Record<string, string>) => Promise<unknown>
  const operations: [string, PlannedResponse[], EnvOperation, Record<string, string>][] = [
    ['updateEnv', [empty], (sandbox, env) => sandbox.updateEnv(env), {}],
    ['process.start', [ok(processRecord)], (sandbox, env) => sandbox.process.start('echo ok', { env }), {}],
    ['process.run', [ok({ ...processRecord, logs })], (sandbox, env) => sandbox.process.run('echo ok', { env }), {}],
    ['session.create', [ok({ ...processRecord, kind: 'session' })], (sandbox, env) => sandbox.process.createSession({ env }), {}],
    ['pty.start', [ok({ ...processRecord, kind: 'pty' })], (sandbox, env) => sandbox.pty.start(undefined, { env }), { TERM: 'xterm-256color' }],
    ['interpreter.createContext', [ok(session)], (sandbox, env) => sandbox.interpreter.createContext({ language: 'python', env }), {}],
    ['interpreter.run', codeResponses, (sandbox, env) => sandbox.interpreter.run('1', { env }), {}],
    ['interpreter.run isolated', [ok(session), ...codeResponses, empty], (sandbox, env) => sandbox.interpreter.run('1', { env, isolated: true }), {}],
  ]

  it.each(operations)('warns once and preserves structured env for %s', async (_label, responses, run, defaults) => {
    const api = await startFakeApi([...responses])
    const sandbox = createSandbox('sbx', undefined, undefined, undefined, undefined, { toolboxUrl: api.url, accessToken: 'test-token' })
    const env = Object.freeze({ CLAUDE_CODE_OAUTH_TOKEN: 'synthetic-credential', PRIVATE: openrouter })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      const result = await run(sandbox, env)
      expect(jsonBody(sentRequest(api, responses.length))).toMatchObject({ env: { ...defaults, ...env } })
      expect(env).toEqual({ CLAUDE_CODE_OAUTH_TOKEN: 'synthetic-credential', PRIVATE: openrouter })
      expect(warn.mock.calls).toEqual([[MESSAGE]])
      if (_label === 'process.run') expect(result).toMatchObject({ exitCode: 0, output: '' })
      if (_label.startsWith('interpreter.run')) expect(result).toMatchObject({ process: { reason: 'exited', exitCode: 0 }, logs: { stdout: '', stderr: '' } })
    } finally {
      await api.close()
    }
  })

  it.each([
    ['context', 'option'],
    ['context', 'entry'],
    ['isolated', 'option'],
    ['isolated', 'entry'],
  ] as const)('submits the warned snapshot for %s with a single-use %s getter', async (operation, accessor) => {
    const responses = operation === 'context' ? [ok(session)] : [ok(session), ...codeResponses, empty]
    const api = await startFakeApi([...responses])
    const sandbox = createSandbox('sbx', undefined, undefined, undefined, undefined, { toolboxUrl: api.url, accessToken: 'test-token' })
    let entryRead = false
    let optionRead = false
    const env = Object.freeze({
      get MODE() {
        if (accessor === 'entry' && entryRead) throw new Error('environment entry read more than once')
        entryRead = true
        return 'first'
      },
      ANTHROPIC_API_KEY: anthropic,
    })
    const readEnv = () => {
      if (accessor === 'option' && optionRead) throw new Error('environment option read more than once')
      optionRead = true
      return env
    }
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      if (operation === 'context') {
        await sandbox.interpreter.createContext({ language: 'python', get env() { return readEnv() } })
      } else {
        await sandbox.interpreter.run('1', { isolated: true, get env() { return readEnv() } })
      }
      expect(jsonBody(sentRequest(api, responses.length))).toMatchObject({
        env: { MODE: 'first', ANTHROPIC_API_KEY: anthropic },
      })
      expect(warn.mock.calls).toEqual([[MESSAGE]])
    } finally {
      await api.close()
    }
  })

  it('does not inspect command source or unrelated env names', async () => {
    const api = await startFakeApi([ok(processRecord)])
    const sandbox = createSandbox('sbx', undefined, undefined, undefined, undefined, { toolboxUrl: api.url, accessToken: 'test-token' })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      await sandbox.process.start(`echo ${anthropic}`, { env: { ORDINARY: 'value' } })
      expect(jsonBody(sentRequest(api, 1))).toMatchObject({ shellCommand: `echo ${anthropic}`, env: { ORDINARY: 'value' } })
      expect(warn).not.toHaveBeenCalled()
    } finally {
      await api.close()
    }
  })

  it('refuses invalid create and process inputs without issuing a credential warning', async () => {
    const api = await startFakeApi([])
    const client = clientAt(api.url)
    const sandbox = createSandbox('sbx', undefined, undefined, undefined, undefined, { toolboxUrl: api.url, accessToken: 'test-token' })
    const env = { ANTHROPIC_API_KEY: anthropic }
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      for (const call of [
        () => client.v2.create('img', { env: { ...env, INVALID: 1 } as never }),
        () => client.v2.create('img', { env, resources: { memory: -1 } }),
        () => client.v2.createMacos('macos', { env, resources: { cpu: -1 } }),
        () => client.v2.createFromBuild(ImageBuilder.fromRegistry('python:3.12'), { env, resources: { memory: -1 } }),
        () => sandbox.updateEnv(env, { unset: ['bad=name'] }),
        () => sandbox.process.start('echo ok', { env: { ...env, INVALID: 1 } as never }),
        () => sandbox.process.run('echo ok', { env, timeoutSeconds: -1 }),
        () => sandbox.interpreter.createContext({ language: '', env }),
        () => sandbox.interpreter.run('1', { env, context: 'ctx', language: 'python' }),
      ]) await expect(call()).rejects.toMatchObject({ code: 'BAD_REQUEST' })
      expect(api.requests).toEqual([])
      expect(warn).not.toHaveBeenCalled()
    } finally {
      await client.close()
      await api.close()
    }
  })
})
