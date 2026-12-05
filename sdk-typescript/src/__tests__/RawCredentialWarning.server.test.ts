// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import { createServer } from 'http'
import { once } from 'events'
import type { AddressInfo } from 'net'
import { WebSocketServer } from 'ws'
import { Configuration, ProcessApi } from '@daytona/toolbox-api-client'
import { Daytona } from '../Daytona'
import { Process } from '../Process'
import type { Sandbox } from '../Sandbox'

// Keep client construction independent of the caller's environment and dotenv files.
jest.mock('../utils/Runtime', () => {
  const actual = jest.requireActual('../utils/Runtime')
  return {
    ...actual,
    RUNTIME: actual.Runtime.NODE,
    DaytonaEnvReader: class {
      get(): undefined {
        return undefined
      }
      getFromProcessEnv(): undefined {
        return undefined
      }
      getFromFile(): undefined {
        return undefined
      }
    },
  }
})

const MESSAGE =
  'A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/'
const anthropic = ['sk', 'ant', 'synthetic-example'].join('-')
const openrouter = ['sk', 'or', 'v1', 'synthetic-example'].join('-')
const credentialNames = [
  'ANTHROPIC_API_KEY',
  'ANTHROPIC_AUTH_TOKEN',
  'CLAUDE_CODE_OAUTH_TOKEN',
  'OPENROUTER_API_KEY',
  'OTHER_ANTHROPIC_API_KEY',
  'ACME_API_KEY',
  'ACME_TOKEN',
  'ACME_SECRET',
  'ACME_PASSWORD',
  'OPENAI_API_KEY',
  'GITHUB_TOKEN',
  'AWS_SECRET_ACCESS_KEY',
  'AWS_SESSION_TOKEN',
  'DATABASE_PASSWORD',
  'DATABASE_PASS',
  'DB_PWD',
  'CLIENT_SECRET',
  'JWT_SIGNING_KEY',
  'ENCRYPTION_KEY',
  'SESSION_COOKIE',
  'CREDENTIALS',
  'API_KEY_PRIMARY',
  'SECRET_VALUE',
  'SERVICE_PASSWD',
  'SERVICE_PASSPHRASE',
  'AUTH',
  'AUTHORIZATION',
  'myApiKey',
  'myClientSecret',
]
const metadataSuffixes = [
  'ID',
  'NAME',
  'TYPE',
  'METHOD',
  'SCHEME',
  'TTL',
  'PATH',
  'FILE',
  'FILENAME',
  'DIR',
  'DIRECTORY',
  'URL',
  'URI',
  'ENDPOINT',
  'HOST',
  'DOMAIN',
  'PORT',
  'COUNT',
  'LENGTH',
  'SIZE',
  'LIMIT',
  'ENABLED',
  'DISABLED',
  'REQUIRED',
  'PRESENT',
  'EXISTS',
  'FORMAT',
  'ALGORITHM',
  'VERSION',
  'EXPIRY',
  'EXPIRES',
  'DURATION',
  'TIMEOUT',
  'PREFIX',
  'SUFFIX',
  'REF',
  'REFERENCE',
  'ARN',
  'POLICY',
  'SECURE',
  'HTTPONLY',
  'SAMESITE',
]
const tokenPrefixes = [
  'sk-',
  'ghp_',
  'gho_',
  'ghu_',
  'ghs_',
  'ghr_',
  'github_pat_',
  'glpat-',
  'npm_',
  'sk_live_',
  'sk_test_',
  'rk_live_',
  'rk_test_',
  'xoxb-',
  'xoxp-',
  'xoxa-',
  'xoxr-',
  'xoxs-',
  'xapp-',
  'AIza',
  'ya29.',
]
const jwt = [
  Buffer.from('{"alg":"none"}').toString('base64url'),
  Buffer.from('{"example":true}').toString('base64url'),
  'synthetic-signature',
].join('.')
const pem = (label: string, body = 'synthetic-body'): string =>
  [`-----BEGIN ${label}-----`, body, `-----END ${label}-----`].join('\n')

type RecordedRequest = { path: string; body: Record<string, unknown> }
type RecordedSocket = { path: string; protocols: string; body?: Record<string, unknown> }

async function startServer() {
  const requests: RecordedRequest[] = []
  const sockets: RecordedSocket[] = []
  const server = createServer(async (request, response) => {
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    const text = Buffer.concat(chunks).toString('utf8')
    const path = request.url ?? '/'
    requests.push({ path, body: text ? JSON.parse(text) : {} })
    const body =
      path === '/sandbox'
        ? {
            id: 'sbx',
            name: 'example',
            organizationId: 'org',
            state: 'started',
            target: 'us',
            user: 'daytona',
            cpu: 1,
            gpu: 0,
            memory: 1,
            disk: 1,
            env: {},
            labels: { 'code-toolbox-language': 'python' },
            public: false,
            toolboxProxyUrl: url,
          }
        : { exitCode: 0, result: 'ok', artifacts: {} }
    response.writeHead(200, { 'Content-Type': 'application/json' })
    response.end(JSON.stringify(body))
  })
  const websocketServer = new WebSocketServer({ server })
  websocketServer.on('connection', (socket, request) => {
    const record: RecordedSocket = {
      path: request.url ?? '/',
      protocols: request.headers['sec-websocket-protocol'] ?? '',
    }
    sockets.push(record)
    if (record.path.includes('/pty/create-connect')) {
      socket.send(JSON.stringify({ type: 'control', status: 'connected' }))
    } else {
      socket.on('message', (data) => {
        record.body = JSON.parse(data.toString())
        socket.send(JSON.stringify({ type: 'stdout', text: 'ok' }))
        socket.send(JSON.stringify({ type: 'control', text: 'completed' }))
      })
    }
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  return {
    url,
    requests,
    sockets,
    close: async () => {
      for (const socket of websocketServer.clients) socket.terminate()
      const socketsClosed = once(websocketServer, 'close')
      websocketServer.close()
      await socketsClosed
      const serverClosed = once(server, 'close')
      server.close()
      await serverClosed
    },
  }
}

function processAt(url: string): Process {
  const configuration = new Configuration({ basePath: url })
  return new Process(
    configuration,
    new ProcessApi(configuration, '', Daytona.createAxiosInstance()),
    async () => 'test-token',
    'python',
  )
}

afterEach(() => jest.restoreAllMocks())

describe('raw credential environment warnings over local transports', () => {
  const cases: [string, Record<string, string>, boolean][] = [
    ...credentialNames.map((name): [string, Record<string, string>, boolean] => [
      name,
      { [name]: 'synthetic-credential' },
      true,
    ]),
    ['case-insensitive credential name', { acme_auth_token: ' synthetic-credential ' }, true],
    ...[
      'LOG_LEVEL',
      'MONKEY',
      'KEYBOARD_LAYOUT',
      'TOKENIZERS_PARALLELISM',
      'MAX_TOKENS',
      'CLIENT_ID',
      'PUBLIC_KEY',
      'SSH_PUBLIC_KEY',
      'STRIPE_PUBLISHABLE_KEY',
      'servicePublicKey',
      'servicePublishableKey',
      'GOOGLE_APPLICATION_CREDENTIALS_FILE',
      ...metadataSuffixes.map((suffix) => `TOKEN_${suffix}`),
    ].map((name): [string, Record<string, string>, boolean] => [`benign name ${name}`, { [name]: 'ordinary' }, false]),
    ['Anthropic prefix under a private custom name', { [`PRIVATE_${anthropic}`]: ` ${anthropic} ` }, true],
    ['OpenRouter prefix under a custom name', { CUSTOM: openrouter }, true],
    ...tokenPrefixes.map((prefix): [string, Record<string, string>, boolean] => [
      `recognizable prefix ${prefix}`,
      { PUBLIC_KEY: `${prefix}${'a'.repeat(24)}` },
      true,
    ]),
    ...['AKIA', 'ASIA'].map((prefix): [string, Record<string, string>, boolean] => [
      `cloud access-key identifier ${prefix}`,
      { TOKEN_FILE: `${prefix}${'A1'.repeat(8)}` },
      true,
    ]),
    ...['dtn_', 'dtno_', 'dtnv_'].flatMap((prefix) =>
      [32, 64].map((length): [string, Record<string, string>, boolean] => [
        `Daytona key ${prefix}${length}`,
        { CUSTOM: `${prefix}${'a'.repeat(length)}` },
        true,
      ]),
    ),
    ['Daytona invitation token', { CUSTOM: `${['dtni', ''].join('_')}${'a'.repeat(43)}` }, true],
    ['JWT-shaped custom value', { CUSTOM: jwt }, true],
    ['JWT-shaped metadata value', { TOKEN_FILE: jwt }, true],
    ...[
      'PRIVATE KEY',
      'RSA PRIVATE KEY',
      'EC PRIVATE KEY',
      'DSA PRIVATE KEY',
      'OPENSSH PRIVATE KEY',
      'ENCRYPTED PRIVATE KEY',
      'PGP PRIVATE KEY BLOCK',
    ].map((label): [string, Record<string, string>, boolean] => [
      `complete ${label} frame`,
      { PUBLIC_KEY: pem(label) },
      true,
    ]),
    ['private PEM inside structured text', { CUSTOM: JSON.stringify({ private_key: pem('PRIVATE KEY') }) }, true],
    ...['PUBLIC KEY', 'CERTIFICATE'].map((label): [string, Record<string, string>, boolean] => [
      `public ${label} frame`,
      { PUBLIC_KEY: pem(label) },
      false,
    ]),
    ['blank private PEM body', { CUSTOM: pem('PRIVATE KEY', ' \t\n ') }, false],
    ['private PEM after a blank frame', { PUBLIC_KEY: `${pem('PRIVATE KEY', ' \n')}\n${pem('PRIVATE KEY')}` }, true],
    [
      'mismatched private PEM frames',
      { CUSTOM: pem('PRIVATE KEY').replace('END PRIVATE KEY', 'END RSA PRIVATE KEY') },
      false,
    ],
    ['incomplete private PEM', { CUSTOM: ['-----BEGIN', 'PRIVATE KEY-----'].join(' ') }, false],
    ['short opaque prefix suffix', { CUSTOM: `${tokenPrefixes[0]}${'a'.repeat(19)}` }, false],
    ['invalid opaque prefix suffix', { CUSTOM: `${tokenPrefixes[0]}${'a'.repeat(24)}!` }, false],
    ['case-sensitive opaque prefix', { CUSTOM: `${tokenPrefixes[1].toUpperCase()}${'a'.repeat(24)}` }, false],
    ['short cloud access-key identifier', { CUSTOM: `${['AK', 'IA'].join('')}${'A1'.repeat(7)}` }, false],
    ['invalid Daytona key length', { CUSTOM: `${['dtn', ''].join('_')}${'a'.repeat(33)}` }, false],
    ['short JWT signature', { CUSTOM: `${jwt.slice(0, jwt.lastIndexOf('.'))}.short` }, false],
    ['incomplete JWT', { CUSTOM: jwt.slice(0, jwt.lastIndexOf('.')) }, false],
    ...['pk_live_', 'pk_test_'].map((prefix): [string, Record<string, string>, boolean] => [
      `public payment key ${prefix}`,
      { PUBLIC_KEY: `${prefix}${'a'.repeat(24)}` },
      false,
    ]),
    ['blank and ordinary values', { ANTHROPIC_API_KEY: ' \t ', HOME: '/home/daytona', NORMAL: 'ordinary' }, false],
    ['credential-shaped name alone', { [anthropic]: 'ordinary' }, false],
    [
      'prefixes without a suffix under custom names',
      { FIRST: ['sk', 'ant', ''].join('-'), SECOND: ['sk', 'or', 'v1', ''].join('-') },
      false,
    ],
    ...['dtn_secret_', 'dtns_', 'rlps_'].map((prefix): [string, Record<string, string>, boolean] => [
      `Secret placeholder ${prefix}`,
      { ACME_API_KEY: ` ${prefix}example ` },
      false,
    ]),
    ...['test', 'DuMmY', 'placeholder', 'your-api-key', 'your_api_key', 'CHANGEME'].map(
      (value): [string, Record<string, string>, boolean] => [`dummy ${value}`, { ACME_API_KEY: ` ${value} ` }, false],
    ),
    ...(
      [
        ...['postgresql', 'mysql', 'redis', 'https', 'HtTpS'].map((scheme): [string, string, boolean] => [
          `${scheme} password URL`,
          `${scheme}://user:synthetic-credential@example.com:5432/db`,
          true,
        ]),
        ['token username URL', 'https://synthetic-credential@example.com', true],
        ['last authority separator', 'https://user:synthetic-credential@intermediate@example.com', true],
        ...['api_key', 'token', 'password', 'KEY', 'x-amz-signature', 'SIG', 'myClientSecret'].map(
          (name): [string, string, boolean] => [
            `credential query ${name}`,
            `https://example.com/path?mode=ordinary&${name}=synthetic-credential`,
            true,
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
          `https://user:${prefix}example@example.com/?token=${prefix}example`,
          false,
        ]),
        ...['test', 'DuMmY', 'placeholder', 'your-api-key', 'your_api_key', 'CHANGEME'].map(
          (value): [string, string, boolean] => [
            `dummy credentials in URL ${value}`,
            `https://user:${value}@example.com/?token=${value}`,
            false,
          ],
        ),
      ] satisfies [string, string, boolean][]
    ).map(([label, value, suspicious]): [string, Record<string, string>, boolean] => [
      label,
      { ACME_TOKEN: value },
      suspicious,
    ]),
    ...[
      'http://example.com/key',
      'https://example.com/key',
      'HTTP://example.com/key',
      'hTtP://example.com/key',
      'HTTPS://example.com/key',
      'hTtPs://example.com/key',
      '/run/key',
      './key',
      '../key',
      '~/key',
      'C:\\keys\\token',
      'd:/keys/token',
      '\\\\server\\share\\token',
      '\\token',
      '.\\token',
      '..\\token',
      '~\\token',
    ].map((value): [string, Record<string, string>, boolean] => [
      `noncredential location ${value}`,
      { ANTHROPIC_AUTH_TOKEN: ` ${value} ` },
      false,
    ]),
  ]

  it('classifies credential names and values without changing execution or disclosing env entries', async () => {
    const server = await startServer()
    const process = processAt(server.url)
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      for (const [index, [label, input, suspicious]] of cases.entries()) {
        const env = Object.freeze(input)
        const before = { ...env }
        warn.mockClear()
        await expect(process.executeCommand('echo ok', undefined, env)).resolves.toMatchObject({
          exitCode: 0,
          result: 'ok',
        })
        expect(server.requests).toHaveLength(index + 1)
        expect(server.requests[index]).toEqual({ path: '/process/execute', body: { command: 'echo ok', envs: before } })
        expect(env).toEqual(before)
        expect({ label, warnings: warn.mock.calls }).toEqual({ label, warnings: suspicious ? [[MESSAGE]] : [] })
      }
    } finally {
      await server.close()
    }
  })

  it('warns once per create despite multiple matches and a same-name Secret attachment', async () => {
    const server = await startServer()
    const client = new Daytona({ apiKey: 'test-key', apiUrl: server.url, target: 'us', useDeprecatedPolling: true })
    const env = Object.freeze({ ANTHROPIC_API_KEY: anthropic, PRIVATE: openrouter })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      for (let call = 0; call < 2; call++) {
        const sandbox = await client.create({
          snapshot: 'base',
          envVars: env,
          secrets: { ANTHROPIC_API_KEY: 'named-secret' },
        })
        expect(sandbox.id).toBe('sbx')
      }
      expect(server.requests).toHaveLength(2)
      for (const request of server.requests)
        expect(request.body).toMatchObject({ env, secrets: [{ ANTHROPIC_API_KEY: 'named-secret' }] })
      expect(env).toEqual({ ANTHROPIC_API_KEY: anthropic, PRIVATE: openrouter })
      expect(warn.mock.calls).toEqual([[MESSAGE], [MESSAGE]])
    } finally {
      await client[Symbol.asyncDispose]()
      await server.close()
    }
  })

  type EnvOperation = (sandbox: Sandbox, env: Record<string, string>) => Promise<unknown>
  const operations: [string, EnvOperation][] = [
    ['updateEnv', (sandbox, env) => sandbox.updateEnv(env)],
    ['codeRun', (sandbox, env) => sandbox.process.codeRun('1', { env })],
    [
      'createPty',
      async (sandbox, env) => {
        const handle = await sandbox.process.createPty({ id: 'pty', envs: env, onData: () => undefined })
        expect(handle.isConnected()).toBe(true)
        await handle.disconnect()
        return handle.sessionId
      },
    ],
    ['interpreter.runCode', (sandbox, env) => sandbox.codeInterpreter.runCode('1', { envs: env })],
  ]

  it.each(operations)('warns once and preserves structured env for %s', async (operation, run) => {
    const server = await startServer()
    const client = new Daytona({ apiKey: 'test-key', apiUrl: server.url, target: 'us', useDeprecatedPolling: true })
    const env = Object.freeze({ CLAUDE_CODE_OAUTH_TOKEN: 'synthetic-credential', PRIVATE: openrouter })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      const sandbox = await client.create({ snapshot: 'base' })
      server.requests.length = 0
      const result = await run(sandbox, env)
      expect(warn.mock.calls).toEqual([[MESSAGE]])
      if (operation === 'createPty') {
        expect(result).toBe('pty')
        expect(server.requests).toEqual([])
        expect(server.sockets).toHaveLength(1)
        const token = server.sockets[0].protocols.split(/,\s*/).find((value) => value.startsWith('X-Daytona-Pty-Envs~'))
        if (token === undefined) throw new Error('missing PTY environment subprotocol')
        expect(JSON.parse(Buffer.from(token.split('~')[1], 'base64url').toString('utf8'))).toEqual(env)
      } else if (operation === 'interpreter.runCode') {
        expect(result).toEqual({ stdout: 'ok', stderr: '' })
        expect(server.requests).toEqual([])
        expect(server.sockets).toHaveLength(1)
        expect(server.sockets[0].body).toMatchObject({ code: '1', envs: env })
      } else {
        expect(server.requests).toHaveLength(1)
        expect(server.sockets).toEqual([])
        expect(server.requests[0].body).toMatchObject(operation === 'updateEnv' ? { set: env } : { envs: env })
        if (operation === 'codeRun') expect(result).toMatchObject({ exitCode: 0, result: 'ok' })
      }
      expect(env).toEqual({ CLAUDE_CODE_OAUTH_TOKEN: 'synthetic-credential', PRIVATE: openrouter })
    } finally {
      await client[Symbol.asyncDispose]()
      await server.close()
    }
  })

  it.each([
    ['create', 'option'],
    ['create', 'entry'],
    ['updateEnv', 'entry'],
    ['executeCommand', 'entry'],
    ['codeRun', 'option'],
    ['codeRun', 'entry'],
    ['createPty', 'option'],
    ['createPty', 'entry'],
    ['interpreter.runCode', 'option'],
    ['interpreter.runCode', 'entry'],
  ] as const)('submits the warned snapshot for %s without extra %s getter reads', async (operation, accessor) => {
    const server = await startServer()
    const client = new Daytona({ apiKey: 'test-key', apiUrl: server.url, target: 'us', useDeprecatedPolling: true })
    let entryRead = false
    let optionReads = 0
    const env = Object.freeze({
      get MODE() {
        if (accessor === 'entry' && entryRead) throw new Error('environment entry read more than once')
        entryRead = true
        return 'first'
      },
      ANTHROPIC_API_KEY: anthropic,
    })
    const readEnv = () => {
      const existingReads = operation === 'createPty' ? 3 : operation === 'interpreter.runCode' ? 2 : 1
      if (accessor === 'option' && optionReads >= existingReads) throw new Error('environment option read again')
      optionReads++
      return env
    }
    const expected = { MODE: 'first', ANTHROPIC_API_KEY: anthropic }
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      if (operation === 'create') {
        await client.create({
          snapshot: 'base',
          get envVars() {
            return readEnv()
          },
        })
      } else {
        const sandbox = await client.create({ snapshot: 'base' })
        server.requests.length = 0
        switch (operation) {
          case 'updateEnv':
            await sandbox.updateEnv(env)
            break
          case 'executeCommand':
            await sandbox.process.executeCommand('echo ok', undefined, env)
            break
          case 'codeRun':
            await sandbox.process.codeRun('1', {
              get env() {
                return readEnv()
              },
            })
            break
          case 'createPty': {
            const handle = await sandbox.process.createPty({
              id: 'pty',
              get envs() {
                return readEnv()
              },
              onData: () => undefined,
            })
            await handle.disconnect()
            break
          }
          case 'interpreter.runCode':
            await sandbox.codeInterpreter.runCode('1', {
              get envs() {
                return readEnv()
              },
            })
            break
        }
      }
      expect(warn.mock.calls).toEqual([[MESSAGE]])
      if (operation === 'createPty') {
        expect(server.requests).toEqual([])
        expect(server.sockets).toHaveLength(1)
        const token = server.sockets[0].protocols.split(/,\s*/).find((value) => value.startsWith('X-Daytona-Pty-Envs~'))
        if (token === undefined) throw new Error('missing PTY environment subprotocol')
        expect(JSON.parse(Buffer.from(token.split('~')[1], 'base64url').toString('utf8'))).toEqual(expected)
      } else if (operation === 'interpreter.runCode') {
        expect(server.requests).toEqual([])
        expect(server.sockets).toHaveLength(1)
        expect(server.sockets[0].body).toMatchObject({ envs: expected })
      } else {
        expect(server.requests).toHaveLength(1)
        const field = operation === 'create' ? 'env' : operation === 'updateEnv' ? 'set' : 'envs'
        expect(server.requests[0].body[field]).toEqual(expected)
      }
    } finally {
      await client[Symbol.asyncDispose]()
      await server.close()
    }
  })

  it('validates before warning and does not inspect command source', async () => {
    const server = await startServer()
    const client = new Daytona({ apiKey: 'test-key', apiUrl: server.url, target: 'us', useDeprecatedPolling: true })
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => undefined)
    const env = { ANTHROPIC_API_KEY: anthropic }
    try {
      await expect(client.create({ envVars: env, autoPauseInterval: -1 })).rejects.toThrow('autoPauseInterval')
      expect(server.requests).toEqual([])
      expect(warn).not.toHaveBeenCalled()
      const sandbox = await client.create({ snapshot: 'base' })
      await expect(sandbox.codeInterpreter.runCode(' ', { envs: env })).rejects.toThrow('Code is required')
      await sandbox.process.executeCommand(`echo ${anthropic}`, undefined, { ORDINARY: 'value' })
      expect(server.requests).toHaveLength(2)
      expect(server.requests[1].body).toMatchObject({ command: `echo ${anthropic}`, envs: { ORDINARY: 'value' } })
      expect(warn).not.toHaveBeenCalled()
    } finally {
      await client[Symbol.asyncDispose]()
      await server.close()
    }
  })
})
