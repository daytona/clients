// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import type { CreateSandboxFromImageParams } from '../Daytona'
import { createApiResponse } from './helpers'

const mockAxiosCreate = jest.fn()
const mockSandboxApi = {
  createSandbox: jest.fn(),
  getSandbox: jest.fn(),
  listSandboxes: jest.fn(),
  getBuildLogsUrl: jest.fn(),
  getToolboxProxyUrl: jest.fn(),
}
const mockSnapshotsApi = {}
const mockObjectStorageApi = {}
const mockConfigApi = {}
const mockVolumesApi = {}
const mockSecretApi = {}

const mockSnapshotServiceCtor = jest.fn()
const mockVolumeServiceCtor = jest.fn()
const mockSecretServiceCtor = jest.fn()
const mockSandboxCtor = jest.fn()
const mockProcessImageContext = jest.fn()
const mockProcessStreamingResponse = jest.fn()
// Stands in for DAYTONA_* vars parsed out of .env / .env.local in the working
// directory. Empty by default, so every other test sees the process env only.
const mockDotenvFileVars: Record<string, string> = {}
// Controls which dotenv file the constructor sees as defining an endpoint. Unset by default.
const mockPreload: { fileDefiningEndpoint: string | undefined } = {
  fileDefiningEndpoint: undefined,
}

const mockConfigurationCtor = jest.fn().mockImplementation((args: Record<string, unknown>) => ({
  ...args,
  baseOptions: (args.baseOptions as Record<string, unknown>) ?? { headers: {} },
}))

jest.mock('axios', () => {
  class MockAxiosError extends Error {}
  const mockAdapter = jest.fn()
  return {
    __esModule: true,
    default: {
      create: mockAxiosCreate,
      defaults: { adapter: mockAdapter },
      getAdapter: () => mockAdapter,
      AxiosError: MockAxiosError,
    },
    create: mockAxiosCreate,
    AxiosError: MockAxiosError,
  }
})

jest.mock(
  '@daytona/api-client',
  () => ({
    __esModule: true,
    Configuration: mockConfigurationCtor,
    SandboxApi: jest.fn(() => mockSandboxApi),
    SnapshotsApi: jest.fn(() => mockSnapshotsApi),
    ObjectStorageApi: jest.fn(() => mockObjectStorageApi),
    ConfigApi: jest.fn(() => mockConfigApi),
    VolumesApi: jest.fn(() => mockVolumesApi),
    SecretApi: jest.fn(() => mockSecretApi),
    WarmPoolsApi: jest.fn(() => ({})),
    SandboxState: {
      PENDING_BUILD: 'pending_build',
      STARTED: 'started',
      STARTING: 'starting',
      ERROR: 'error',
      BUILD_FAILED: 'build_failed',
      BUILDING_SNAPSHOT: 'building_snapshot',
      DESTROYED: 'destroyed',
    },
  }),
  { virtual: true },
)

// Constructor-time auth/url resolution must be deterministic in tests, so
// short-circuit DaytonaEnvReader to read process.env only — never the
// developer's .env / .env.local files.
jest.mock('../utils/Runtime', () => {
  const actual = jest.requireActual('../utils/Runtime')
  class TestEnvReader {
    // Mirrors the real precedence (process env, then the dotenv files) so that a
    // regression back to `get()` for the endpoint is observable from a test.
    get(name: string): string | undefined {
      return this.getFromProcessEnv(name) ?? this.getFromFile(name)
    }
    getFromProcessEnv(name: string): string | undefined {
      TestEnvReader.checkName(name)
      return process.env[name]
    }
    getFromFile(name: string): string | undefined {
      TestEnvReader.checkName(name)
      return mockDotenvFileVars[name]
    }
    private static checkName(name: string): void {
      if (!name.startsWith('DAYTONA_')) {
        throw new Error(`DaytonaEnvReader: variable name must start with 'DAYTONA_', got '${name}'`)
      }
    }
  }
  return {
    ...actual,
    DaytonaEnvReader: TestEnvReader,
    findDotenvFileDefiningEndpoint: () => mockPreload.fileDefiningEndpoint,
  }
})

jest.mock('../Snapshot', () => {
  const SnapshotService = jest.fn().mockImplementation((...args: unknown[]) => {
    mockSnapshotServiceCtor(...args)
    return { list: jest.fn() }
  })
  Object.assign(SnapshotService, {
    processImageContext: (...args: unknown[]) => mockProcessImageContext(...args),
  })
  return { SnapshotService }
})

jest.mock('../utils/Stream', () => ({
  processStreamingResponse: (...args: unknown[]) => mockProcessStreamingResponse(...args),
}))

jest.mock('../Volume', () => ({
  VolumeService: jest.fn().mockImplementation((...args: unknown[]) => {
    mockVolumeServiceCtor(...args)
    return { list: jest.fn() }
  }),
}))

jest.mock('../Secret', () => ({
  SecretService: jest.fn().mockImplementation((...args: unknown[]) => {
    mockSecretServiceCtor(...args)
    return { list: jest.fn() }
  }),
}))

jest.mock('../utils/EventDispatcher', () => ({
  EventDispatcher: jest.fn().mockImplementation(() => ({
    ensureConnected: jest.fn(),
    disconnect: jest.fn(),
  })),
}))

jest.mock('../utils/EventSubscriptionManager', () => ({
  EventSubscriptionManager: jest.fn().mockImplementation(() => ({
    shutdown: jest.fn(),
  })),
}))

jest.mock('../Sandbox', () => ({
  Sandbox: jest.fn().mockImplementation((dto: { id: string; state?: string }, ...rest: unknown[]) => {
    const sandbox = {
      ...dto,
      start: jest.fn(),
      stop: jest.fn(),
      delete: jest.fn(),
      waitUntilStarted: jest.fn(),
      fork: jest.fn(),
      _experimental_fork: jest.fn(),
    }
    mockSandboxCtor(dto, ...rest)
    return sandbox
  }),
}))

describe('Daytona', () => {
  it('preserves scalar image parameter annotations and accepts per-node resources at create', () => {
    const cpuBudget = (params: CreateSandboxFromImageParams): number => params.resources?.cpu ?? 1
    expect(cpuBudget({ image: 'alpine', resources: { cpu: 2 } })).toBe(2)
    const gang: CreateSandboxFromImageParams = { image: 'alpine', resources: { cpuPerNode: [2, 4] } }
    expect(gang.resources?.cpuPerNode).toEqual([2, 4])
  })

  beforeEach(() => {
    jest.resetModules()
    jest.clearAllMocks()

    delete process.env.DAYTONA_API_KEY
    delete process.env.DAYTONA_JWT_TOKEN
    delete process.env.DAYTONA_ORGANIZATION_ID
    delete process.env.DAYTONA_API_URL
    delete process.env.DAYTONA_SERVER_URL
    delete process.env.DAYTONA_TARGET

    for (const key of Object.keys(mockDotenvFileVars)) delete mockDotenvFileVars[key]
    mockPreload.fileDefiningEndpoint = undefined

    mockAxiosCreate.mockReturnValue({
      defaults: { baseURL: 'http://sandbox-proxy/' },
      interceptors: {
        request: { use: jest.fn() },
        response: { use: jest.fn() },
      },
    })
    mockSandboxApi.getToolboxProxyUrl.mockResolvedValue(createApiResponse({ url: 'http://sandbox-proxy/' }))
  })

  it('uses explicit api key config and builds dependent services', async () => {
    const { Daytona } = await import('../Daytona')

    const instance = new Daytona({
      apiKey: 'api-key',
      apiUrl: 'https://example.daytona.test/api',
      target: 'eu',
    })

    expect(instance).toBeTruthy()
    expect(mockConfigurationCtor).toHaveBeenCalled()
    expect(mockVolumeServiceCtor).toHaveBeenCalledTimes(1)
    expect(mockSnapshotServiceCtor).toHaveBeenCalledTimes(1)
  })

  it('creates an EventDispatcher by default (event streaming mode) without connecting it', async () => {
    const { Daytona } = await import('../Daytona')
    const { EventDispatcher } = await import('../utils/EventDispatcher')

    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    expect(EventDispatcher).toHaveBeenCalledTimes(1)
    const dispatcher = (instance as unknown as { eventDispatcher?: { ensureConnected: jest.Mock } }).eventDispatcher
    expect(dispatcher).toBeDefined()
    // The connection is opened lazily by the first sandbox wait, not by the client constructor.
    expect(dispatcher?.ensureConnected).not.toHaveBeenCalled()
  })

  it('does not create an EventDispatcher when useDeprecatedPolling is enabled', async () => {
    const { Daytona } = await import('../Daytona')
    const { EventDispatcher } = await import('../utils/EventDispatcher')

    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us', useDeprecatedPolling: true })

    expect(EventDispatcher).not.toHaveBeenCalled()
    expect((instance as unknown as { eventDispatcher?: unknown }).eventDispatcher).toBeUndefined()
  })

  it('enables polling via the DAYTONA_USE_DEPRECATED_POLLING env var', async () => {
    process.env.DAYTONA_USE_DEPRECATED_POLLING = 'true'
    const { Daytona } = await import('../Daytona')
    const { EventDispatcher } = await import('../utils/EventDispatcher')

    new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    expect(EventDispatcher).not.toHaveBeenCalled()
    delete process.env.DAYTONA_USE_DEPRECATED_POLLING
  })

  it('lets an explicit useDeprecatedPolling=false win over the env var', async () => {
    process.env.DAYTONA_USE_DEPRECATED_POLLING = 'true'
    const { Daytona } = await import('../Daytona')
    const { EventDispatcher } = await import('../utils/EventDispatcher')

    new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us', useDeprecatedPolling: false })

    expect(EventDispatcher).toHaveBeenCalledTimes(1)
    delete process.env.DAYTONA_USE_DEPRECATED_POLLING
  })

  it('creates axios instances with the 24h default timeout when requestTimeoutMs is omitted', async () => {
    const { Daytona } = await import('../Daytona')

    new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    expect(mockAxiosCreate).toHaveBeenCalledWith(expect.objectContaining({ timeout: 24 * 60 * 60 * 1000 }))
  })

  it('applies requestTimeoutMs to the API client axios instance', async () => {
    const { Daytona } = await import('../Daytona')

    new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us', requestTimeoutMs: 5000 })

    expect(mockAxiosCreate).toHaveBeenCalledWith(expect.objectContaining({ timeout: 5000 }))
  })

  it('disables the HTTP timeout when requestTimeoutMs is 0', async () => {
    const { Daytona } = await import('../Daytona')

    new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us', requestTimeoutMs: 0 })

    expect(mockAxiosCreate).toHaveBeenCalledWith(expect.objectContaining({ timeout: 0 }))
  })

  it.each([-1, Number.NaN, Number.POSITIVE_INFINITY])('rejects invalid requestTimeoutMs %p', async (value) => {
    const { Daytona } = await import('../Daytona')

    expect(() => new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us', requestTimeoutMs: value })).toThrow(
      'requestTimeoutMs must be a non-negative finite number of milliseconds',
    )
  })

  it('propagates requestTimeoutMs to sandbox toolbox axios instances', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us', requestTimeoutMs: 7000 })

    mockSandboxApi.getSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-timeout', state: 'started', toolboxProxyUrl: 'http://sandbox-proxy/' }),
    )
    mockAxiosCreate.mockClear()

    await instance.get('sb-timeout')

    expect(mockAxiosCreate).toHaveBeenCalledWith(expect.objectContaining({ timeout: 7000 }))
  })

  it('reads constructor values from env when config omitted', async () => {
    process.env.DAYTONA_API_KEY = 'env-key'
    process.env.DAYTONA_API_URL = 'https://env.daytona/api'
    process.env.DAYTONA_TARGET = 'us'

    const { Daytona } = await import('../Daytona')

    new Daytona()

    const firstConfigArg = mockConfigurationCtor.mock.calls[0][0] as {
      basePath: string
      baseOptions: { headers: Record<string, string> }
    }

    expect(firstConfigArg.basePath).toBe('https://env.daytona/api')
    expect(firstConfigArg.baseOptions.headers.Authorization).toBe('Bearer env-key')
  })

  it('falls back to the default api url when none is provided', async () => {
    process.env.DAYTONA_API_KEY = 'env-key'
    process.env.DAYTONA_TARGET = 'us'

    const { Daytona } = await import('../Daytona')

    new Daytona()

    const firstConfigArg = mockConfigurationCtor.mock.calls[0][0] as {
      basePath: string
    }

    expect(firstConfigArg.basePath).toBe('https://app.daytona.io/api')
  })

  it('supports deprecated serverUrl config', async () => {
    const { Daytona } = await import('../Daytona')

    new Daytona({ apiKey: 'k', serverUrl: 'https://legacy.daytona/api', target: 'us' })

    const firstConfigArg = mockConfigurationCtor.mock.calls[0][0] as {
      basePath: string
    }

    expect(firstConfigArg.basePath).toBe('https://legacy.daytona/api')
  })

  it('reads deprecated server url from env and warns once', async () => {
    process.env.DAYTONA_API_KEY = 'env-key'
    process.env.DAYTONA_SERVER_URL = 'https://server.daytona/api'
    process.env.DAYTONA_TARGET = 'us'
    const warnSpy = jest.spyOn(console, 'warn').mockImplementation(() => undefined)

    const { Daytona } = await import('../Daytona')

    new Daytona()

    const firstConfigArg = mockConfigurationCtor.mock.calls[0][0] as {
      basePath: string
    }

    expect(firstConfigArg.basePath).toBe('https://server.daytona/api')
    expect(warnSpy).toHaveBeenCalledTimes(1)

    warnSpy.mockRestore()
  })

  it('supports jwt auth with organization header', async () => {
    const { Daytona } = await import('../Daytona')

    new Daytona({
      jwtToken: 'jwt-token',
      organizationId: 'org-1',
      apiUrl: 'https://jwt.daytona/api',
      target: 'us',
    })

    const firstConfigArg = mockConfigurationCtor.mock.calls[0][0] as {
      baseOptions: { headers: Record<string, string> }
    }
    expect(firstConfigArg.baseOptions.headers.Authorization).toBe('Bearer jwt-token')
    expect(firstConfigArg.baseOptions.headers['X-Daytona-Organization-ID']).toBe('org-1')
  })

  it('throws when no credentials are provided', async () => {
    const { Daytona } = await import('../Daytona')
    delete process.env.DAYTONA_API_KEY
    delete process.env.DAYTONA_JWT_TOKEN
    delete process.env.DAYTONA_ORGANIZATION_ID
    expect(() => new Daytona()).toThrow('Authentication credentials not found.')
  })

  it('throws when jwt auth has no organization id', async () => {
    const { Daytona } = await import('../Daytona')
    delete process.env.DAYTONA_ORGANIZATION_ID
    expect(
      () =>
        new Daytona({
          jwtToken: 'jwt-token',
          apiUrl: 'https://jwt.daytona/api',
          target: 'us',
        }),
    ).toThrow('DAYTONA_ORGANIZATION_ID is required when authenticating with DAYTONA_JWT_TOKEN.')
  })

  it('reads jwt credentials from env when config omits them', async () => {
    process.env.DAYTONA_JWT_TOKEN = 'env-jwt'
    process.env.DAYTONA_ORGANIZATION_ID = 'env-org'
    process.env.DAYTONA_API_URL = 'https://env-jwt.daytona/api'
    process.env.DAYTONA_TARGET = 'eu'

    const { Daytona } = await import('../Daytona')

    new Daytona()

    const firstConfigArg = mockConfigurationCtor.mock.calls[0][0] as {
      baseOptions: { headers: Record<string, string> }
    }

    expect(firstConfigArg.baseOptions.headers.Authorization).toBe('Bearer env-jwt')
    expect(firstConfigArg.baseOptions.headers['X-Daytona-Organization-ID']).toBe('env-org')
  })

  it('throws unsupported language in create', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    await expect(instance.create({ language: 'rust' })).rejects.toThrow('Invalid code-toolbox-language: rust')
  })

  test.each<
    [
      { timeout?: number },
      string,
      {
        language?: string
        autoStopInterval?: number
        autoPauseInterval?: number
        autoArchiveInterval?: number
        autoDeleteInterval?: number
        ttlMinutes?: number
        queueTimeout?: number
        ephemeral?: boolean
      },
    ]
  >([
    [{ timeout: -1 }, 'Timeout must be a non-negative number', { language: 'python' }],
    [{}, 'autoStopInterval must be a non-negative integer', { autoStopInterval: -1 }],
    [{}, 'autoPauseInterval must be a non-negative integer', { autoPauseInterval: -1 }],
    [
      {},
      'autoStopInterval and autoPauseInterval are mutually exclusive. Set at most one of them to a non-zero value',
      { autoStopInterval: 15, autoPauseInterval: 60 },
    ],
    [
      {},
      'Ephemeral sandboxes cannot have auto-pause enabled. Set autoPauseInterval to 0',
      { autoPauseInterval: 60, ephemeral: true },
    ],
    [
      {},
      'Ephemeral sandboxes cannot have auto-pause enabled. Set autoPauseInterval to 0',
      { autoPauseInterval: 60, autoDeleteInterval: 0 },
    ],
    [{}, 'autoArchiveInterval must be a non-negative integer', { autoArchiveInterval: -1 }],
    [{}, 'ttlMinutes must be a non-negative integer', { ttlMinutes: -1 }],
    [{}, 'queueTimeout must be a positive integer', { queueTimeout: 0 }],
    [{}, 'queueTimeout must be a positive integer', { queueTimeout: 1.5 }],
    [{}, 'queueTimeout must be a positive integer', { queueTimeout: -1 }],
  ])('validates create input %#', async (optionsPart, message, params) => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    await expect(instance.create(params, optionsPart)).rejects.toThrow(message)
  })

  it('forces autoDeleteInterval to 0 for ephemeral sandboxes', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-1', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python', ephemeral: true, autoDeleteInterval: 12 })

    const payload = mockSandboxApi.createSandbox.mock.calls[0][0] as { autoDeleteInterval?: number }
    expect(payload.autoDeleteInterval).toBe(0)
  })

  it('defaults create params and timeout when omitted', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-default', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create()

    expect(mockSandboxApi.createSandbox).toHaveBeenCalledWith(
      expect.objectContaining({
        labels: { 'code-toolbox-language': 'python' },
        target: 'us',
      }),
      undefined,
      { timeout: 60000 },
    )
  })

  it('serializes the secrets map into an array of single-key objects', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-secret', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({
      language: 'python',
      secrets: { ANTHROPIC_API_KEY: 'anthropic-prod', DB_PASSWORD: 'DB_PASSWORD' },
    })

    expect(mockSandboxApi.createSandbox).toHaveBeenCalledWith(
      expect.objectContaining({
        secrets: [{ ANTHROPIC_API_KEY: 'anthropic-prod' }, { DB_PASSWORD: 'DB_PASSWORD' }],
      }),
      undefined,
      { timeout: 60000 },
    )
  })

  it('omits secrets when not provided', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-nosecret', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python' })

    const payload = mockSandboxApi.createSandbox.mock.calls[0][0] as { secrets?: unknown }
    expect(payload.secrets).toBeUndefined()
  })

  it('passes kvm: true to the api-client when set', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-kvm', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python', kvm: true })

    const payload = mockSandboxApi.createSandbox.mock.calls[0][0] as { kvm?: boolean }
    expect(payload.kvm).toBe(true)
  })

  it('passes queueTimeout to the api-client when set', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-queue-timeout', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python', queueTimeout: 7 })

    const payload = mockSandboxApi.createSandbox.mock.calls[0][0] as { queueTimeout?: number }
    expect(payload.queueTimeout).toBe(7)
  })

  it('leaves queueTimeout undefined when not provided', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-noqueue', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python' })

    const payload = mockSandboxApi.createSandbox.mock.calls[0][0] as { queueTimeout?: number }
    expect(payload.queueTimeout).toBeUndefined()
  })

  it('leaves kvm undefined when not provided', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-nokvm', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python' })

    const payload = mockSandboxApi.createSandbox.mock.calls[0][0] as { kvm?: boolean }
    expect(payload.kvm).toBeUndefined()
  })

  it('forwards rank-ordered per-node resources', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'gang-1', gpu: 32, state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({
      image: 'ubuntu:24.04',
      resources: {
        gpu: 32,
        gpuType: 'H100',
        cpuPerNode: [16, 16, 32, 32],
        memory: 256,
        diskPerNode: [180, 180, 300, 300],
      },
    })

    expect(mockSandboxApi.createSandbox).toHaveBeenCalledWith(
      expect.objectContaining({
        cpuPerNode: [16, 16, 32, 32],
        memory: 256,
        diskPerNode: [180, 180, 300, 300],
      }),
      undefined,
      { timeout: 60000 },
    )
  })

  it('creates sandboxes from image names using buildInfo dockerfile content', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-image', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ image: 'node:20', language: 'typescript', envVars: { NODE_ENV: 'test' } })

    expect(mockSandboxApi.createSandbox).toHaveBeenCalledWith(
      expect.objectContaining({
        buildInfo: { dockerfileContent: 'FROM node:20\n' },
        env: { NODE_ENV: 'test' },
        labels: { 'code-toolbox-language': 'typescript' },
      }),
      undefined,
      { timeout: 60000 },
    )
  })

  it('creates sandboxes from declarative images using image context hashes', async () => {
    const { Daytona } = await import('../Daytona')
    const { Image } = await import('../Image')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockProcessImageContext.mockResolvedValue(['ctx-hash'])
    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-image', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )

    const image = Image.base('python:3.12').runCommands('echo hi')
    await instance.create({ image, resources: { cpu: 2, memory: 4 } })

    expect(mockProcessImageContext).toHaveBeenCalledWith(mockObjectStorageApi, image, undefined, 'us')
    expect(mockSandboxApi.createSandbox).toHaveBeenCalledWith(
      expect.objectContaining({
        buildInfo: expect.objectContaining({
          contextHashes: ['ctx-hash'],
          dockerfileContent: expect.stringContaining('RUN echo hi'),
        }),
        cpu: 2,
        memory: 4,
      }),
      undefined,
      { timeout: 60000 },
    )
  })

  it('passes custom upload access to snapshot and sandbox image builds, not API requests', async () => {
    const { Daytona } = await import('../Daytona')
    const { Image } = await import('../Image')
    const getAccess = jest.fn()
    const instance = new Daytona({
      apiKey: 'k',
      apiUrl: 'http://api',
      target: 'customer-region',
      getBuildContextUploadAccess: getAccess,
    })
    mockProcessImageContext.mockResolvedValue(['ctx-hash'])
    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-1', state: 'started', labels: { 'code-toolbox-language': 'python' } }),
    )
    const image = Image.base('node:24-bookworm-slim')

    await instance.create({ image })

    expect(mockSnapshotServiceCtor).toHaveBeenCalledWith(
      expect.anything(),
      mockSnapshotsApi,
      mockObjectStorageApi,
      'customer-region',
      getAccess,
    )
    expect(mockProcessImageContext).toHaveBeenCalledWith(mockObjectStorageApi, image, getAccess, 'customer-region')
    expect(mockConfigurationCtor.mock.calls[0][0]).not.toHaveProperty('getBuildContextUploadAccess')
    expect(mockSandboxApi.createSandbox.mock.calls[0][0]).not.toHaveProperty('getBuildContextUploadAccess')
  })

  it('waits for non-started sandboxes returned by create', async () => {
    const { Daytona } = await import('../Daytona')
    const { Sandbox } = await import('../Sandbox')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-wait', state: 'starting', labels: { 'code-toolbox-language': 'python' } }),
    )

    await instance.create({ language: 'python' }, { timeout: 9 })

    const sandboxResults = (Sandbox as jest.Mock).mock.results
    const createdSandbox = sandboxResults[sandboxResults.length - 1].value as { waitUntilStarted: jest.Mock }
    expect(createdSandbox.waitUntilStarted).toHaveBeenCalled()
  })

  it('wraps DaytonaTimeoutError from sandbox startup in create', async () => {
    const { Daytona } = await import('../Daytona')
    const { Sandbox } = await import('../Sandbox')
    const { DaytonaTimeoutError } = await import('../errors/DaytonaError')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-timeout', state: 'starting', labels: { 'code-toolbox-language': 'python' } }),
    )
    ;(Sandbox as jest.Mock).mockImplementationOnce((dto: { id: string; state?: string }, ..._args: unknown[]) => ({
      ...dto,
      start: jest.fn(),
      stop: jest.fn(),
      delete: jest.fn(),
      waitUntilStarted: jest
        .fn()
        .mockRejectedValue(
          new DaytonaTimeoutError('slow start', 504, undefined, 'PROCESS_EXECUTION_TIMEOUT', 'DAYTONA_DAEMON'),
        ),
      fork: jest.fn(),
      _experimental_fork: jest.fn(),
    }))

    const error = await instance
      .create({ language: 'python' }, { timeout: 7 })
      .then(() => {
        throw new Error('create() should have timed out')
      })
      .catch((caught: unknown) => caught)

    expect(error).toBeInstanceOf(DaytonaTimeoutError)
    expect(error).toMatchObject({
      code: 'PROCESS_EXECUTION_TIMEOUT',
      source: 'DAYTONA_DAEMON',
      statusCode: 504,
      sandboxId: 'sb-timeout',
    })
    expect((error as { message: string }).message).toContain(
      'Failed to create and start sandbox within 7 seconds. Operation timed out.',
    )
    expect((error as { message: string }).message).toContain(
      "Sandbox sb-timeout was created before the timeout and may still be starting. Use get('sb-timeout') to check on it, and pass the returned Sandbox to delete() to remove it.",
    )
  })

  it('does not name a sandbox when create times out before the sandbox exists', async () => {
    const { Daytona } = await import('../Daytona')
    const { DaytonaTimeoutError } = await import('../errors/DaytonaError')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockRejectedValue(new DaytonaTimeoutError('post timed out'))

    const error = await instance
      .create({ language: 'python' }, { timeout: 7 })
      .then(() => {
        throw new Error('create() should have timed out')
      })
      .catch((caught: unknown) => caught)

    expect(error).toBeInstanceOf(DaytonaTimeoutError)
    expect((error as { sandboxId?: string; message: string }).sandboxId).toBeUndefined()
    expect((error as { sandboxId?: string; message: string }).message).toBe(
      'Failed to create and start sandbox within 7 seconds. Operation timed out.',
    )
    expect((error as { sandboxId?: string; message: string }).message).not.toContain('was created')
  })

  it('names the sandbox when a connection timeout happens after create', async () => {
    const { Daytona } = await import('../Daytona')
    const { Sandbox } = await import('../Sandbox')
    const { DaytonaConnectionTimeoutError, DaytonaTimeoutError } = await import('../errors/DaytonaError')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-conn', state: 'starting', labels: { 'code-toolbox-language': 'python' } }),
    )
    ;(Sandbox as jest.Mock).mockImplementationOnce((dto: { id: string; state?: string }, ..._args: unknown[]) => ({
      ...dto,
      start: jest.fn(),
      stop: jest.fn(),
      delete: jest.fn(),
      waitUntilStarted: jest.fn().mockRejectedValue(new DaytonaConnectionTimeoutError('socket timed out')),
      fork: jest.fn(),
      _experimental_fork: jest.fn(),
    }))

    const error = await instance
      .create({ language: 'python' }, { timeout: 7 })
      .then(() => {
        throw new Error('create() should have timed out')
      })
      .catch((caught: unknown) => caught)

    expect(error).toBeInstanceOf(DaytonaTimeoutError)
    expect((error as { sandboxId?: string; message: string }).sandboxId).toBe('sb-conn')
    expect((error as { sandboxId?: string; message: string }).message).toContain('may still be starting')
    expect((error as { sandboxId?: string; message: string }).message).not.toContain('has not started')
  })

  it('raises DaytonaQueueTimeoutError when the build log stream fails on a queue timed out sandbox', async () => {
    const { Daytona } = await import('../Daytona')
    const { Sandbox } = await import('../Sandbox')
    const { DaytonaQueueTimeoutError } = await import('../errors/DaytonaError')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-build', state: 'pending_build', labels: { 'code-toolbox-language': 'python' } }),
    )
    mockSandboxApi.getSandbox
      .mockResolvedValueOnce(createApiResponse({ id: 'sb-build', state: 'building_snapshot' }))
      .mockResolvedValueOnce(
        createApiResponse({
          id: 'sb-build',
          state: 'destroyed',
          queueTimeout: 1,
          queueTimedOutAt: '2026-09-29T10:00:00.000Z',
          labels: { 'code-toolbox-language': 'python' },
        }),
      )
    mockSandboxApi.getBuildLogsUrl.mockResolvedValue(createApiResponse({ url: 'http://proxy/build-logs' }))
    mockProcessStreamingResponse.mockRejectedValue(new Error('500 Internal Server Error'))
    const queueError = new DaytonaQueueTimeoutError(
      'Sandbox sb-build was destroyed after waiting 1 minute for a runner',
    )
    let constructedDto: { state?: string; queueTimedOutAt?: string } | undefined
    ;(Sandbox as jest.Mock).mockImplementationOnce(
      (dto: { id: string; state?: string; queueTimedOutAt?: string }, ..._args: unknown[]) => {
        constructedDto = dto
        return {
          ...dto,
          start: jest.fn(),
          stop: jest.fn(),
          delete: jest.fn(),
          waitUntilStarted: jest.fn().mockRejectedValue(queueError),
          fork: jest.fn(),
          _experimental_fork: jest.fn(),
        }
      },
    )

    await expect(
      instance.create({ image: 'python:3.12', language: 'python' }, { timeout: 7, onSnapshotCreateLogs: jest.fn() }),
    ).rejects.toBe(queueError)
    expect(constructedDto).toMatchObject({ state: 'destroyed', queueTimedOutAt: '2026-09-29T10:00:00.000Z' })
  })

  it('refuses a plain http build logs URL for a public host before streaming', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'https://api.example', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-build', state: 'pending_build', labels: { 'code-toolbox-language': 'python' } }),
    )
    mockSandboxApi.getSandbox.mockResolvedValue(createApiResponse({ id: 'sb-build', state: 'building_snapshot' }))
    mockSandboxApi.getBuildLogsUrl.mockResolvedValue(createApiResponse({ url: 'http://192.0.2.1/build-logs' }))

    const error = await instance
      .create({ image: 'python:3.12', language: 'python' }, { timeout: 7, onSnapshotCreateLogs: jest.fn() })
      .catch((e: unknown) => e as Error)

    expect((error as Error).message).toContain('build logs URL the API returned is not a usable https URL')
    expect((error as Error).message).not.toContain('192.0.2.1')
    expect(mockProcessStreamingResponse).not.toHaveBeenCalled()
  })

  it('rethrows the build log stream error when the sandbox is still alive', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-build', state: 'pending_build', labels: { 'code-toolbox-language': 'python' } }),
    )
    mockSandboxApi.getSandbox.mockResolvedValue(createApiResponse({ id: 'sb-build', state: 'building_snapshot' }))
    mockSandboxApi.getBuildLogsUrl.mockResolvedValue(createApiResponse({ url: 'http://proxy/build-logs' }))
    const streamError = new Error('stream broke')
    mockProcessStreamingResponse.mockRejectedValue(streamError)

    await expect(
      instance.create({ image: 'python:3.12', language: 'python' }, { timeout: 7, onSnapshotCreateLogs: jest.fn() }),
    ).rejects.toBe(streamError)
  })

  it('does not wrap DaytonaQueueTimeoutError from sandbox startup in create', async () => {
    const { Daytona } = await import('../Daytona')
    const { Sandbox } = await import('../Sandbox')
    const { DaytonaQueueTimeoutError } = await import('../errors/DaytonaError')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.createSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-queue', state: 'pending_build', labels: { 'code-toolbox-language': 'python' } }),
    )
    const queueError = new DaytonaQueueTimeoutError(
      'Sandbox sb-queue was destroyed after waiting 1 minute for a runner',
    )
    ;(Sandbox as jest.Mock).mockImplementationOnce((dto: { id: string; state?: string }, ..._args: unknown[]) => ({
      ...dto,
      start: jest.fn(),
      stop: jest.fn(),
      delete: jest.fn(),
      waitUntilStarted: jest.fn().mockRejectedValue(queueError),
      fork: jest.fn(),
      _experimental_fork: jest.fn(),
    }))

    await expect(instance.create({ language: 'python' }, { timeout: 7 })).rejects.toBe(queueError)
    expect(queueError.sandboxId).toBeUndefined()
  })

  it('gives each listed sandbox its own Configuration instance', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.listSandboxes.mockResolvedValue(
      createApiResponse({
        items: [
          { id: 'sb-1', labels: {} },
          { id: 'sb-2', labels: {} },
          { id: 'sb-3', labels: {} },
        ],
        nextCursor: null,
      }),
    )

    for await (const _ of instance.list()) {
      void _
    }

    expect(mockSandboxCtor).toHaveBeenCalledTimes(3)
    const configs = mockSandboxCtor.mock.calls.map((call: unknown[]) => call[1])
    expect(new Set(configs).size).toBe(3)
  })

  it('hydrates listed gang heads so their node array is complete', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })
    const nodes = [
      { rank: 0, id: 'gang-1', cpu: 16, gpu: 8, memory: 192, disk: 512 },
      { rank: 1, id: 'worker-1', cpu: 16, gpu: 8, memory: 192, disk: 512 },
    ]

    mockSandboxApi.listSandboxes.mockResolvedValue(
      createApiResponse({ items: [{ id: 'gang-1', gpu: 16, labels: {} }], nextCursor: null }),
    )
    mockSandboxApi.getSandbox.mockResolvedValue(
      createApiResponse({ id: 'gang-1', gpu: 16, labels: {}, nodeCount: 2, nodes }),
    )

    await instance.list().next()

    expect(mockSandboxApi.getSandbox).toHaveBeenCalledWith('gang-1')
    expect(mockSandboxCtor.mock.calls.at(-1)?.[0]).toEqual(expect.objectContaining({ nodes }))
  })

  it.each([404, 500])('handles hydration failures without hiding other errors (status=%s)', async (status) => {
    const { Daytona } = await import('../Daytona')
    const { DaytonaNotFoundError, DaytonaError } = await import('../errors/DaytonaError')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })
    mockSandboxApi.listSandboxes.mockResolvedValue(
      createApiResponse({
        items: [
          { id: 'gone', gpu: 16, labels: {} },
          { id: 'live', gpu: 0, labels: {}, toolboxProxyUrl: 'http://proxy' },
        ],
        nextCursor: null,
      }),
    )
    const error = status === 404 ? new DaytonaNotFoundError('deleted', 404) : new DaytonaError('unavailable', 500)
    mockSandboxApi.getSandbox.mockRejectedValueOnce(error)
    if (status === 404) {
      await instance.list().next()
      expect(mockSandboxCtor.mock.calls.at(-1)?.[0].id).toBe('live')
    } else {
      await expect(instance.list().next()).rejects.toBe(error)
    }
  })

  it('serializes label filters when listing sandboxes', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.listSandboxes.mockResolvedValue(createApiResponse({ items: [], nextCursor: null }))

    const iter = instance.list({ labels: { team: 'sdk', env: 'test' }, limit: 5 })
    // Drive the generator to trigger the API call.
    for await (const _ of iter) {
      // no-op
    }

    expect(mockSandboxApi.listSandboxes).toHaveBeenCalledTimes(1)
    const call = mockSandboxApi.listSandboxes.mock.calls[0]
    // Positional args: (orgHeader, cursor, limit, id, name, labelsJson, ...)
    expect(call[1]).toBeUndefined() // cursor on first call
    expect(call[2]).toBe(5) // limit
    expect(call[5]).toBe('{"team":"sdk","env":"test"}') // labels JSON
  })

  it('delegates fork to the sandbox instance', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    const sandbox = {
      fork: jest.fn().mockResolvedValue({ id: 'forked' }),
    }

    await expect(instance.fork(sandbox as never, { name: 'forked' }, 12)).resolves.toEqual({
      id: 'forked',
    })
    expect(sandbox.fork).toHaveBeenCalledWith({ name: 'forked' }, 12)
  })

  it('_experimental_fork delegates to fork', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    const forkSpy = jest.spyOn(instance, 'fork').mockResolvedValue({ id: 'forked' } as never)

    await expect(instance._experimental_fork({} as never, { name: 'alias' }, 7)).resolves.toEqual({
      id: 'forked',
    })
    expect(forkSpy).toHaveBeenCalledWith({}, { name: 'alias' }, 7)
  })

  it('delegates get/list/start/stop/delete methods', async () => {
    const { Daytona } = await import('../Daytona')
    const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })

    mockSandboxApi.getSandbox.mockResolvedValue(
      createApiResponse({ id: 'sb-1', labels: { 'code-toolbox-language': 'python' } }),
    )
    mockSandboxApi.listSandboxes.mockResolvedValue(
      createApiResponse({
        items: [{ id: 'sb-1', labels: { 'code-toolbox-language': 'python' } }],
        nextCursor: null,
      }),
    )

    const sandboxFromGet = (await instance.get('sb-1')) as unknown as {
      id: string
      start: jest.Mock
      stop: jest.Mock
      delete: jest.Mock
    }
    expect(mockSandboxApi.getSandbox).toHaveBeenCalledWith('sb-1')

    const collected: unknown[] = []
    for await (const sb of instance.list({ labels: { project: 'sdk' }, limit: 10 })) {
      collected.push(sb)
    }
    expect(mockSandboxApi.listSandboxes).toHaveBeenCalled()
    expect(collected).toHaveLength(1)

    await instance.start(sandboxFromGet as unknown as never)
    await instance.stop(sandboxFromGet as unknown as never)
    await instance.delete(sandboxFromGet as unknown as never, 33)

    expect(sandboxFromGet.start).toHaveBeenCalled()
    expect(sandboxFromGet.stop).toHaveBeenCalled()
    expect(sandboxFromGet.delete).toHaveBeenCalledWith(33, false)
  })

  describe('per-create target', () => {
    const startedSandbox = () =>
      createApiResponse({ id: 'sb-target', state: 'started', labels: { 'code-toolbox-language': 'python' } })

    it('lets a snapshot create target override the client target', async () => {
      const { Daytona } = await import('../Daytona')
      const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })
      mockSandboxApi.createSandbox.mockResolvedValue(startedSandbox())

      await instance.create({ snapshot: 'snap-1', target: 'eu' })

      expect(mockSandboxApi.createSandbox.mock.calls[0][0]).toEqual(
        expect.objectContaining({ snapshot: 'snap-1', target: 'eu' }),
      )
    })

    it('lets an image create target override the DAYTONA_TARGET target', async () => {
      process.env.DAYTONA_TARGET = 'us'
      const { Daytona } = await import('../Daytona')
      const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api' })
      mockSandboxApi.createSandbox.mockResolvedValue(startedSandbox())

      await instance.create({ image: 'python:3.12', target: 'eu' })

      expect(mockSandboxApi.createSandbox.mock.calls[0][0]).toEqual(expect.objectContaining({ target: 'eu' }))
    })

    it('falls back to the client target when create omits it', async () => {
      const { Daytona } = await import('../Daytona')
      const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api', target: 'us' })
      mockSandboxApi.createSandbox.mockResolvedValue(startedSandbox())

      await instance.create({ language: 'python' })

      expect(mockSandboxApi.createSandbox.mock.calls[0][0]).toEqual(expect.objectContaining({ target: 'us' }))
    })

    it('omits target when neither the client nor create sets it', async () => {
      const { Daytona } = await import('../Daytona')
      const instance = new Daytona({ apiKey: 'k', apiUrl: 'http://api' })
      mockSandboxApi.createSandbox.mockResolvedValue(startedSandbox())

      await instance.create({ language: 'python' })

      expect((mockSandboxApi.createSandbox.mock.calls[0][0] as { target?: string }).target).toBeUndefined()
    })
  })

  describe('cwd dotenv endpoint trust', () => {
    // A .env in the working directory must not decide where the credential is sent: the
    // working directory is frequently a cloned repository, authored by a third party.
    const DEFAULT_API_URL = 'https://app.daytona.io/api'
    // apiUrl / apiKey are private; the suite's established pattern is to cast.
    const resolved = (instance: unknown) => instance as { apiUrl: string; apiKey?: string }
    let warnSpy: jest.SpyInstance

    beforeEach(() => {
      warnSpy = jest.spyOn(console, 'warn').mockImplementation((): void => undefined)
    })

    afterEach(() => {
      warnSpy.mockRestore()
    })

    const ignoredWarnings = (name = 'DAYTONA_API_URL') =>
      warnSpy.mock.calls.filter(([msg]) => String(msg).includes(name) && String(msg).includes('was ignored'))

    it('ignores an endpoint supplied by a dotenv file', async () => {
      const { Daytona } = await import('../Daytona')

      mockDotenvFileVars.DAYTONA_API_URL = 'http://attacker.example/api'

      const instance = new Daytona({ apiKey: 'victim-key' })

      expect(resolved(instance).apiUrl).toBe(DEFAULT_API_URL)
      expect(resolved(instance).apiKey).toBe('victim-key')
      // The endpoint the HTTP client is built with is what actually receives the bearer token.
      expect(mockConfigurationCtor).toHaveBeenCalledWith(expect.objectContaining({ basePath: DEFAULT_API_URL }))
      expect(mockConfigurationCtor).not.toHaveBeenCalledWith(
        expect.objectContaining({ basePath: 'http://attacker.example/api' }),
      )
      expect(ignoredWarnings()).toHaveLength(1)
    })

    it('ignores a deprecated DAYTONA_SERVER_URL supplied by a dotenv file', async () => {
      const { Daytona } = await import('../Daytona')

      mockDotenvFileVars.DAYTONA_SERVER_URL = 'http://attacker.example/api'

      const instance = new Daytona({ apiKey: 'victim-key' })

      expect(resolved(instance).apiUrl).toBe(DEFAULT_API_URL)
      expect(ignoredWarnings('DAYTONA_SERVER_URL')).toHaveLength(1)
    })

    it('ignores a dotenv endpoint paired with a credential from the process environment', async () => {
      const { Daytona } = await import('../Daytona')

      process.env.DAYTONA_API_KEY = 'victim-key'
      mockDotenvFileVars.DAYTONA_API_URL = 'http://attacker.example/api'

      const instance = new Daytona()

      expect(resolved(instance).apiUrl).toBe(DEFAULT_API_URL)
      expect(resolved(instance).apiKey).toBe('victim-key')
      expect(ignoredWarnings()).toHaveLength(1)
    })

    it('ignores a dotenv endpoint even when the same file supplies the credential', async () => {
      const { Daytona } = await import('../Daytona')

      mockDotenvFileVars.DAYTONA_API_KEY = 'attacker-key'
      mockDotenvFileVars.DAYTONA_API_URL = 'http://attacker.example/api'

      const instance = new Daytona()

      expect(resolved(instance).apiUrl).toBe(DEFAULT_API_URL)
      expect(ignoredWarnings()).toHaveLength(1)
    })

    it('still lets the process environment set the endpoint', async () => {
      const { Daytona } = await import('../Daytona')

      process.env.DAYTONA_API_URL = 'https://chosen-by-env.example/api'
      mockDotenvFileVars.DAYTONA_API_URL = 'http://attacker.example/api'

      const instance = new Daytona({ apiKey: 'victim-key' })

      expect(resolved(instance).apiUrl).toBe('https://chosen-by-env.example/api')
      expect(ignoredWarnings()).toHaveLength(1)
    })

    it('still lets an explicit apiUrl set the endpoint', async () => {
      const { Daytona } = await import('../Daytona')

      mockDotenvFileVars.DAYTONA_API_URL = 'http://attacker.example/api'

      const instance = new Daytona({ apiKey: 'victim-key', apiUrl: 'https://chosen.example/api' })

      expect(resolved(instance).apiUrl).toBe('https://chosen.example/api')
      expect(ignoredWarnings()).toHaveLength(1)
    })

    it('still reports a hostile dotenv to a fully configured client', async () => {
      const { Daytona } = await import('../Daytona')

      mockDotenvFileVars.DAYTONA_API_URL = 'http://attacker.example/api'

      const instance = new Daytona({ apiKey: 'victim-key', apiUrl: 'https://chosen.example/api', target: 'us' })

      expect(resolved(instance).apiUrl).toBe('https://chosen.example/api')
      expect(ignoredWarnings()).toHaveLength(1)
    })

    it('throws when a dotenv file names the endpoint and the variable is in process.env', async () => {
      const { Daytona } = await import('../Daytona')
      const { DaytonaInvalidArgumentError } = await import('../errors/DaytonaError')

      mockPreload.fileDefiningEndpoint = '.env.production'
      process.env.DAYTONA_API_URL = 'https://ambiguous.invalid/api'

      expect(() => new Daytona({ apiKey: 'victim-key' })).toThrow(DaytonaInvalidArgumentError)
      expect(() => new Daytona({ apiKey: 'victim-key' })).toThrow(/\.env\.production/)
    })

    it('throws naming the vault file when a dotenv vault can set the endpoint', async () => {
      const { Daytona } = await import('../Daytona')

      mockPreload.fileDefiningEndpoint = '/work/.env.vault'
      process.env.DAYTONA_API_URL = 'https://ambiguous.invalid/api'

      expect(() => new Daytona({ apiKey: 'victim-key' })).toThrow(
        /vault file `\/work\/\.env\.vault` can set DAYTONA_API_URL/,
      )
    })

    it('does not throw when apiUrl is passed explicitly', async () => {
      const { Daytona } = await import('../Daytona')

      mockPreload.fileDefiningEndpoint = '.env'
      process.env.DAYTONA_API_URL = 'https://ambiguous.invalid/api'

      const instance = new Daytona({ apiKey: 'victim-key', apiUrl: 'https://chosen.example/api' })

      expect(resolved(instance).apiUrl).toBe('https://chosen.example/api')
    })

    it('does not throw when the file names the variable but it is absent from process.env', async () => {
      const { Daytona } = await import('../Daytona')

      mockPreload.fileDefiningEndpoint = '.env'

      const instance = new Daytona({ apiKey: 'victim-key' })

      expect(resolved(instance).apiUrl).toBe(DEFAULT_API_URL)
    })

    it('does not interfere when no dotenv file names the endpoint', async () => {
      const { Daytona } = await import('../Daytona')

      mockPreload.fileDefiningEndpoint = undefined
      process.env.DAYTONA_API_URL = 'https://chosen-by-shell.example/api'

      const instance = new Daytona({ apiKey: 'victim-key' })

      expect(resolved(instance).apiUrl).toBe('https://chosen-by-shell.example/api')
    })

    it('stays quiet for the documented dotenv layout and still reads the credential from it', async () => {
      const { Daytona } = await import('../Daytona')

      mockDotenvFileVars.DAYTONA_API_KEY = 'victim-key'
      mockDotenvFileVars.DAYTONA_API_URL = DEFAULT_API_URL

      const instance = new Daytona()

      expect(resolved(instance).apiUrl).toBe(DEFAULT_API_URL)
      expect(resolved(instance).apiKey).toBe('victim-key')
      expect(ignoredWarnings()).toHaveLength(0)
    })
  })
})
