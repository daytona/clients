/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import {
  Configuration,
  SnapshotsApi,
  ObjectStorageApi,
  SandboxApi,
  type Sandbox as SandboxDto,
  type SandboxListItem as SandboxListItemDto,
  SandboxState,
  SecretApi,
  VolumesApi,
  WarmPoolsApi,
  ConfigApi,
} from '@daytona/api-client'
import type { GpuType, SandboxVolume } from '@daytona/api-client'
import axios, { AxiosError } from 'axios'
import type { AxiosInstance, InternalAxiosRequestConfig } from 'axios'
import {
  DaytonaAuthenticationError,
  createAxiosDaytonaError,
  DaytonaError,
  DaytonaNotFoundError,
  DaytonaInvalidArgumentError,
  DaytonaQueueTimeoutError,
  DaytonaTimeoutError,
} from './errors/DaytonaError'
import { Image } from './Image'
import { Sandbox } from './Sandbox'
import type { ListSandboxesQuery } from './Sandbox'
import { SecretService } from './Secret'
import { SnapshotService } from './Snapshot'
import type { BuildContextUploadAccessProvider } from './Snapshot'
import { VolumeService } from './Volume'
import { WarmPoolService } from './WarmPool'
import { getPackageInfo, dynamicRequire } from './utils/Import'
import { EventDispatcher } from './utils/EventDispatcher'
import { EventSubscriptionManager } from './utils/EventSubscriptionManager'
import { resolveCredentials } from './utils/Credentials'
import type { ResolvedCredentials } from './utils/Credentials'
import { withConnectionRetry } from './utils/RetryAdapter'

const packageJson = getPackageInfo()
import { processStreamingResponse } from './utils/Stream'
import { REDIRECT_NOT_FOLLOWED_MESSAGE, buildLogsFollowUrl, fetchBuildLogs } from './utils/ApiSuppliedUrl'
import {
  DaytonaEnvReader,
  endpointNamedInProcessEnv,
  findDotenvFileDefiningEndpoint,
  isDotenvVaultPath,
  RUNTIME,
  Runtime,
  warnIfDotenvApiUrlIgnored,
} from './utils/Runtime'
import { WithInstrumentation } from './utils/otel.decorator'
import { context, trace, propagation, SpanStatusCode } from '@opentelemetry/api'
import type { NodeSDK } from '@opentelemetry/sdk-node'

export const CODE_TOOLBOX_LANGUAGE_LABEL = 'code-toolbox-language'

const DEFAULT_REQUEST_TIMEOUT_MS = 24 * 60 * 60 * 1000

/**
 * Represents a volume mount for a Sandbox.
 *
 * @interface
 * @property {string} volumeId - ID or name of the Volume to mount
 * @property {string} mountPath - Path on the Sandbox to mount the Volume
 */

export interface VolumeMount extends SandboxVolume {
  volumeId: string
  mountPath: string
}

/**
 * Configuration options for initializing the Daytona client.
 *
 * @interface
 * @property {string} apiKey - API key for authentication with the Daytona API
 * @property {string} jwtToken - JWT token for authentication with the Daytona API. If not set, it must be provided
 * via the environment variable `DAYTONA_JWT_TOKEN`, or an API key must be provided instead.
 * @property {string} organizationId - Organization ID used for JWT-based authentication. Required if a JWT token
 * is provided, and must be set either here or in the environment variable `DAYTONA_ORGANIZATION_ID`.
 * @property {string} apiUrl - URL of the Daytona API. Defaults to 'https://app.daytona.io/api'
 * if not set here and not set in environment variable DAYTONA_API_URL.
 * @property {string} target - Default region for Sandboxes and Snapshots. A per-call `target` / `regionId` overrides it
 * @property {boolean} otelEnabled - OpenTelemetry tracing enabled.
 * If set, all SDK operations will be traced.
 * @property {string} [otelPackagesDir] - Absolute path of a directory to resolve the OpenTelemetry
 * packages from, as if a file in it required them: its `node_modules`, then those of its parent
 * directories, so a hoisted install is found too. Tried after the SDK's own location and before the
 * app's entry script. Read only from this configuration object, never from the environment or a
 * `.env` file. For apps whose bundle does not keep the location of the SDK and that are started
 * from another directory.
 *
 * @example
 * const config: DaytonaConfig = {
 *     apiKey: "your-api-key",
 *     apiUrl: "https://your-api.com",
 *     target: "us"
 * };
 * const daytona = new Daytona(config);
 */
export interface DaytonaConfig {
  /** API key for authentication with the Daytona API */
  apiKey?: string
  /** JWT token for authentication with the Daytona API */
  jwtToken?: string
  /** Organization ID for authentication with the Daytona API */
  organizationId?: string
  /** URL of the Daytona API.
   */
  apiUrl?: string
  /**
   * @deprecated Use `apiUrl` instead. This property will be removed in future versions.
   */
  serverUrl?: string
  /** Default region for Sandboxes and Snapshots; a per-call `target` / `regionId` overrides it */
  target?: string
  /** Advanced override for region-aware API upload access. No API fallback on override failure. */
  getBuildContextUploadAccess?: BuildContextUploadAccessProvider
  /** Enable OpenTelemetry tracing for SDK operations. */
  otelEnabled?: boolean
  /**
   * Absolute path of a directory to load the OpenTelemetry packages from (they are resolved as
   * if a file in this directory required them, so from its `node_modules` and those of its
   * parents). The SDK always tries its own location first and the app's entry script last;
   * set this when neither reaches the packages, for example an app bundled from the SDK's ES
   * module build into CommonJS (`__dirname`) and started by a function runtime or process
   * manager from another directory. Only read from this configuration, never from the
   * environment or a `.env` file.
   */
  otelPackagesDir?: string
  /**
   * Observe sandbox state by legacy polling instead of WebSocket event streaming.
   * Defaults to `false`, where state changes are streamed over WebSocket. Can also
   * be enabled via the `DAYTONA_USE_DEPRECATED_POLLING` environment variable.
   *
   * @deprecated Polling-only mode will be removed in a future release. Event
   * streaming is the default and falls back to polling automatically when
   * WebSockets are unavailable.
   */
  useDeprecatedPolling?: boolean
  /**
   * Maximum time in milliseconds the SDK waits for a single HTTP response before
   * failing the request. Applies to the Daytona API client and to the toolbox
   * clients of every Sandbox obtained from this Daytona instance. Defaults to
   * 24 hours; `0` disables the deadline.
   *
   * This is a client-side deadline only — it does not cancel the operation on
   * the server. Calls that carry their own operation or execution timeout
   * (e.g. `create`, `start`, `stop`, `fork`, `process.executeCommand`,
   * `process.codeRun`) are not capped by this value; their HTTP wait is
   * bounded by that per-call timeout instead.
   */
  requestTimeoutMs?: number
  /** Configuration for experimental features */
  _experimental?: Record<string, any>
}

/**
 * Supported programming languages for code execution
 *
 * Python is used as the default sandbox language when no language is explicitly specified.
 */
export enum CodeLanguage {
  PYTHON = 'python',
  TYPESCRIPT = 'typescript',
  JAVASCRIPT = 'javascript',
}

/**
 * Resource allocation for a Sandbox.
 *
 * @interface
 * @property {number} [cpu] - CPU allocation for the Sandbox in cores
 * @property {number} [gpu] - GPU allocation for the Sandbox in units
 * @property {number} [memory] - Memory allocation for the Sandbox in GiB
 * @property {number} [disk] - Disk space allocation for the Sandbox in GiB
 *
 * @example
 * const resources: SandboxResources = {
 *     cpu: 2,
 *     memory: 4,  // 4GiB RAM
 *     disk: 20    // 20GiB disk
 * };
 */
export interface Resources {
  /** CPU allocation for the Sandbox */
  cpu?: number
  /** GPU allocation for the Sandbox */
  gpu?: number
  /** Preferred GPU type for the Sandbox */
  gpuType?: GpuType | GpuType[]
  /** Memory allocation for the Sandbox in GiB */
  memory?: number
  /** Disk space allocation for the Sandbox in GiB */
  disk?: number
}

/** Resource allocation used when creating a Sandbox from an image. */
export type CreateSandboxResources = Resources & {
  /** CPU cores for each node, ordered by rank. */
  cpuPerNode?: number[]
  /** Memory in GiB for each node, ordered by rank. */
  memoryPerNode?: number[]
  /** Disk in GiB for each node, ordered by rank. */
  diskPerNode?: number[]
}

/**
 * Base parameters for creating a new Sandbox.
 *
 * @interface
 * @property {string} [user] - Optional os user to use for the Sandbox
 * @property {CodeLanguage | string} [language] - Programming language for direct code execution. Defaults to "python" if not specified.
 * @property {Record<string, string>} [envVars] - Optional environment variables to set in the Sandbox
 * @property {Record<string, string>} [labels] - Sandbox labels
 * @property {boolean} [public] - Is the Sandbox port preview public
 * @property {number} [autoStopInterval] - Auto-stop interval in minutes (0 means disabled). Default is 15 minutes (for sandbox classes that support pausing, auto-pause defaults to 60 minutes instead and auto-stop is disabled).
 * @property {number} [autoPauseInterval] - Auto-pause interval in minutes (0 means disabled). Only supported for sandbox classes that support pausing. Not allowed for ephemeral sandboxes. At most one of autoStopInterval and autoPauseInterval may be non-zero. For non-ephemeral sandbox classes that support pausing, defaults to 60 minutes (with auto-stop disabled) when neither interval is provided.
 * @property {number} [autoArchiveInterval] - Auto-archive interval in minutes (0 means the maximum interval will be used). Default is 7 days.
 * @property {number} [autoDeleteInterval] - Auto-delete interval in minutes (negative value means disabled, 0 means delete immediately upon stopping). By default, auto-delete is disabled.
 * @property {number} [ttlMinutes] - Maximum time to live in minutes, counted as wall-clock time since creation regardless of sandbox state (0 means disabled). When it elapses the Sandbox is destroyed, even if it is stopped, paused, or archived.
 * @property {number} [queueTimeout] - Minutes to wait for runner assignment before the API destroys an unassigned sandbox. Omit to use the organization default.
 * @property {VolumeMount[]} [volumes] - Optional array of volumes to mount to the Sandbox
 * @property {boolean} [kvm] - Expose KVM (/dev/kvm) inside the sandbox via nested virtualization. linux-vm snapshots only. Requires the sandbox_kvm feature for the organization.
 * @property {boolean} [networkBlockAll] - Whether to block all network access for the Sandbox
 * @property {string} [networkAllowList] - Comma-separated list of allowed CIDR network addresses for the Sandbox
 * @property {string} [domainAllowList] - Comma-separated list of allowed domains for the Sandbox
 * @property {string} [outboundProxyUrl] - Outbound proxy URL to route the Sandbox HTTP(S) traffic through. Applied via the HTTP(S)_PROXY environment variables (convenience routing, not a security boundary on its own); combine with domainAllowList for unbypassable network-layer enforcement.
 * @property {string} [otelEndpointOverride] - OTel collector endpoint override for the Sandbox. When set, sandbox OTel data is sent to this endpoint instead of the default collector and will not be available in the Daytona analytics API or dashboard.
 * @property {boolean} [ephemeral] - Whether the Sandbox should be ephemeral. If true, autoDeleteInterval will be set to 0.
 * @property {boolean} [spot] - GPU-only. When true, the Sandbox may be instantly terminated without notice to free GPU capacity for an on-demand (non-spot) GPU Sandbox. Rejected when the Sandbox requests no GPUs.
 * @property {string} [linkedSandbox] - ID or name of an existing sandbox to link the new sandbox to. The new sandbox will be scheduled on the same runner as the linked sandbox so a local network can be established between them. Linked sandboxes must be ephemeral (autoDeleteInterval=0) and cannot themselves be linked to another sandbox.
 * @property {Record<string, string>} [secrets] - Optional map of environment variable name to an existing organization Secret name.
 * Every referenced Secret name must already exist in the organization. Provision Secrets from a trusted host
 * or the dashboard before mounting their names. The env var holds an opaque placeholder, substituted only
 * in HTTPS request headers to allowed hosts. Secrets created with omitted or empty `hosts` permit any HTTPS
 * destination. Set a narrow list of exact provider hostnames for every Secret. See {@link Secret} for supported
 * transports and host restrictions. Keep Daytona client credentials on the trusted host, not in the Sandbox.
 * @property {string} [target] - Target (region) where the Sandbox is created. Overrides the client-level `target` for this call. When omitted, the client-level `target` is used if configured; otherwise the organization's default region.
 */
export type CreateSandboxBaseParams = {
  name?: string
  user?: string
  language?: CodeLanguage | string
  envVars?: Record<string, string>
  labels?: Record<string, string>
  public?: boolean
  autoStopInterval?: number
  autoPauseInterval?: number
  autoArchiveInterval?: number
  autoDeleteInterval?: number
  ttlMinutes?: number
  queueTimeout?: number
  volumes?: VolumeMount[]
  kvm?: boolean
  networkBlockAll?: boolean
  networkAllowList?: string
  domainAllowList?: string
  outboundProxyUrl?: string
  otelEndpointOverride?: string
  ephemeral?: boolean
  spot?: boolean
  linkedSandbox?: string
  secrets?: Record<string, string>
  target?: string
}

/**
 * Parameters for creating a new Sandbox.
 *
 * @interface
 * @property {string | Image} [image] - Custom Docker image to use for the Sandbox. If an Image object is provided,
 * the image will be dynamically built.
 * @property {CreateSandboxResources} [resources] - Scalar allocations apply to every node. Use per-node arrays for rank-specific values.
 */
export type CreateSandboxFromImageParams = CreateSandboxBaseParams & {
  image: string | Image
  resources?: CreateSandboxResources
}

/**
 * Parameters for creating a new Sandbox from a snapshot.
 *
 * @interface
 * @property {string} [snapshot] - Name of the snapshot to use for the Sandbox.
 */
export type CreateSandboxFromSnapshotParams = CreateSandboxBaseParams & {
  snapshot?: string
}

/**
 * Parameters for forking a Sandbox.
 *
 * @property {string} [name] - Optional name for the forked Sandbox. If not provided, a unique name will be generated.
 */
export type ForkSandboxParams = {
  /** Optional name for the forked Sandbox. If not provided, a unique name will be generated. */
  name?: string
}

/**
 * Main class for interacting with the Daytona API.
 * Provides methods for creating, managing, and interacting with Daytona Sandboxes.
 * Can be initialized either with explicit configuration or using environment variables.
 *
 * @property {VolumeService} volume - Service for managing Daytona Volumes
 * @property {SnapshotService} snapshot - Service for managing Daytona Snapshots
 * @property {SecretService} secret - Service for managing Daytona Secrets
 * @property {WarmPoolService} warmPool - Service for managing Daytona Warm Pools
 *
 * @example
 * // Using environment variables
 * // Uses DAYTONA_API_KEY, DAYTONA_API_URL, DAYTONA_TARGET
 * const daytona = new Daytona();
 * const sandbox = await daytona.create();
 *
 * @example
 * // Using explicit configuration
 * const config: DaytonaConfig = {
 *     apiKey: "your-api-key",
 *     apiUrl: "https://your-api.com",
 *     target: "us"
 * };
 * const daytona = new Daytona(config);
 *
 * @example
 * // Disposes daytona and flushes traces when done
 * await using daytona = new Daytona({
 *   otelEnabled: true,
 * });
 * @class
 */
export class Daytona implements AsyncDisposable {
  private readonly clientConfig: Configuration
  private readonly sandboxApi: SandboxApi
  private readonly objectStorageApi: ObjectStorageApi
  private readonly configApi: ConfigApi
  private analyticsApiUrlPromise?: Promise<string | undefined>

  /**
   * Resolves the deployment's Analytics API URL via `/config`, cached for the client's
   * lifetime. The in-flight promise is shared by concurrent callers; a rejected lookup
   * is evicted so the next call retries.
   */
  private readonly getAnalyticsApiUrl = (): Promise<string | undefined> => {
    this.analyticsApiUrlPromise ??= this.configApi
      .configControllerGetConfig()
      .then((response) => response.data.analyticsApiUrl)
      .catch((error: unknown) => {
        this.analyticsApiUrlPromise = undefined
        throw error
      })
    return this.analyticsApiUrlPromise
  }
  private readonly target?: string
  private readonly getBuildContextUploadAccess?: BuildContextUploadAccessProvider
  private readonly apiKey?: string
  private readonly jwtToken?: string
  private readonly organizationId?: string
  private readonly apiUrl: string
  private readonly requestTimeoutMs?: number
  private otelSdk?: NodeSDK
  private eventDispatcher?: EventDispatcher
  private eventSubscriptionManager: EventSubscriptionManager
  public readonly volume: VolumeService
  public readonly snapshot: SnapshotService
  public readonly secret: SecretService
  public readonly warmPool: WarmPoolService

  /**
   * Creates a new Daytona client instance.
   *
   * @param {DaytonaConfig} [config] - Configuration options
   * @throws {DaytonaAuthenticationError} When no credentials are provided (neither API key nor JWT token)
   * @throws {DaytonaAuthenticationError} When JWT token is provided without an organization ID
   */
  constructor(config?: DaytonaConfig) {
    let apiUrl: string | undefined
    this.getBuildContextUploadAccess = config?.getBuildContextUploadAccess
    const givenCredentials: ResolvedCredentials = {
      apiKey: config?.apiKey,
      jwtToken: config?.jwtToken,
      organizationId: config?.organizationId,
    }
    const endpointGivenByCaller = Boolean(config?.apiUrl || config?.serverUrl)
    if (config) {
      apiUrl = config?.apiUrl || config?.serverUrl
      this.target = config?.target
      if (
        config?.requestTimeoutMs !== undefined &&
        (!Number.isFinite(config.requestTimeoutMs) || config.requestTimeoutMs < 0)
      ) {
        throw new DaytonaInvalidArgumentError('requestTimeoutMs must be a non-negative finite number of milliseconds')
      }
      this.requestTimeoutMs = config?.requestTimeoutMs
    }

    let _envReader: DaytonaEnvReader | null | undefined
    const envReader = (): DaytonaEnvReader | null => {
      if (_envReader === undefined) {
        _envReader = RUNTIME !== Runtime.BROWSER ? new DaytonaEnvReader() : null
      }
      return _envReader
    }

    const readEnv =
      !config ||
      (!(givenCredentials.apiKey && apiUrl && this.target) &&
        !(givenCredentials.jwtToken && givenCredentials.organizationId && apiUrl && this.target))
    if (readEnv) {
      const reader = envReader()
      if (reader) {
        // Resolved from the process environment only, never from .env / .env.local:
        // the endpoint decides where the credential is sent.
        apiUrl = apiUrl || reader.getFromProcessEnv('DAYTONA_API_URL') || reader.getFromProcessEnv('DAYTONA_SERVER_URL')
        this.target = this.target || reader.get('DAYTONA_TARGET')

        if (reader.getFromProcessEnv('DAYTONA_SERVER_URL') && !reader.getFromProcessEnv('DAYTONA_API_URL')) {
          console.warn(
            '[Deprecation Warning] Environment variable `DAYTONA_SERVER_URL` is deprecated and will be removed in future versions. Use `DAYTONA_API_URL` instead.',
          )
        }
      }
    }

    // A credential set in code or in the process environment always wins over one in
    // .env / .env.local; see resolveCredentials.
    const credentials = resolveCredentials(givenCredentials, readEnv ? envReader() : null)
    this.apiKey = credentials.apiKey
    this.jwtToken = credentials.jwtToken
    this.organizationId = credentials.organizationId

    // When no explicit endpoint was given and the process environment names one, a
    // working-directory dotenv file that also names it makes the source ambiguous: the
    // variable could have come from the file or from the shell. Refuse to guess.
    if (!endpointGivenByCaller && endpointNamedInProcessEnv()) {
      const dotenvFile = findDotenvFileDefiningEndpoint()
      if (dotenvFile && isDotenvVaultPath(dotenvFile)) {
        throw new DaytonaInvalidArgumentError(
          `The Daytona API endpoint is ambiguous: the dotenv vault file \`${dotenvFile}\`` +
            ` can set DAYTONA_API_URL or DAYTONA_SERVER_URL when a dotenv loader reads it, and an` +
            ` endpoint variable is present in the process environment, so the endpoint cannot be` +
            ` attributed to you. Pass \`apiUrl\` to the Daytona constructor to say which endpoint you` +
            ` mean, or remove \`${dotenvFile}\`.`,
        )
      }
      if (dotenvFile) {
        throw new DaytonaInvalidArgumentError(
          `The Daytona API endpoint is ambiguous: a dotenv loader may read the file \`${dotenvFile}\`` +
            ` as setting DAYTONA_API_URL or DAYTONA_SERVER_URL, and an endpoint variable is present in` +
            ` the process environment, so the endpoint cannot be attributed to you. Pass \`apiUrl\` to` +
            ` the Daytona constructor to say which endpoint you mean, or remove those variable names,` +
            ` commented-out lines included, from \`${dotenvFile}\`.`,
        )
      }
    }

    this.apiUrl = apiUrl || 'https://app.daytona.io/api'

    // A dotenv file that tried to redirect the endpoint is always reported, however the
    // client was configured: it tells the caller the working directory is hostile, which
    // matters even when their explicit configuration already made them immune. envReader()
    // is memoized and called again below, so this adds no extra parse.
    const readerForReport = envReader()
    if (readerForReport) {
      warnIfDotenvApiUrlIgnored(readerForReport, this.apiUrl)
    }

    if (!this.apiKey && !this.jwtToken) {
      throw new DaytonaAuthenticationError(
        'Authentication credentials not found. Set DAYTONA_API_KEY, or both DAYTONA_JWT_TOKEN and DAYTONA_ORGANIZATION_ID.' +
          ' These can also be provided via DaytonaConfig.',
      )
    }

    const orgHeader: Record<string, string> = {}
    if (!this.apiKey) {
      if (!this.organizationId) {
        throw new DaytonaAuthenticationError(
          'DAYTONA_ORGANIZATION_ID is required when authenticating with DAYTONA_JWT_TOKEN.' +
            ' It can also be provided via DaytonaConfig.',
        )
      }
      orgHeader['X-Daytona-Organization-ID'] = this.organizationId
    }

    const isLegacyPackage = packageJson.name === '@daytonaio/sdk'
    const sdkLabel = isLegacyPackage ? 'sdk-typescript-legacy' : 'sdk-typescript'

    const configuration = new Configuration({
      basePath: this.apiUrl,
      baseOptions: {
        headers: {
          Authorization: `Bearer ${this.apiKey || this.jwtToken}`,
          'X-Daytona-Source': sdkLabel,
          'X-Daytona-SDK-Version': packageJson.version,
          'User-Agent': `${sdkLabel}/${packageJson.version}`,
          ...orgHeader,
        },
      },
    })

    const axiosInstance = Daytona.createAxiosInstance(this.requestTimeoutMs)

    this.sandboxApi = new SandboxApi(configuration, '', axiosInstance)
    this.objectStorageApi = new ObjectStorageApi(configuration, '', axiosInstance)
    this.configApi = new ConfigApi(configuration, '', axiosInstance)
    this.volume = new VolumeService(new VolumesApi(configuration, '', axiosInstance))
    this.secret = new SecretService(new SecretApi(configuration, '', axiosInstance))
    this.warmPool = new WarmPoolService(new WarmPoolsApi(configuration, '', axiosInstance))
    this.snapshot = new SnapshotService(
      configuration,
      new SnapshotsApi(configuration, '', axiosInstance),
      this.objectStorageApi,
      this.target,
      this.getBuildContextUploadAccess,
    )
    this.clientConfig = configuration

    const useDeprecatedPolling =
      config?.useDeprecatedPolling ?? envReader()?.get('DAYTONA_USE_DEPRECATED_POLLING') === 'true'

    // The dispatcher connects lazily, when a sandbox wait first subscribes to events.
    if (!useDeprecatedPolling) {
      this.eventDispatcher = new EventDispatcher(
        this.apiUrl,
        this.apiKey || this.jwtToken,
        this.organizationId,
        sdkLabel,
        packageJson.version,
      )
    }
    this.eventSubscriptionManager = new EventSubscriptionManager(this.eventDispatcher ?? null)

    const env = envReader()
    const otelEnabled =
      config?.otelEnabled ||
      config?._experimental?.otelEnabled ||
      env?.get('DAYTONA_OTEL_ENABLED') === 'true' ||
      env?.get('DAYTONA_EXPERIMENTAL_OTEL_ENABLED') === 'true'

    if (!otelEnabled) {
      return
    }

    const errPrefix = 'OpenTelemetry instrumentation is not supported: '
    const from = { packagesDir: config?.otelPackagesDir }
    const { diag, DiagConsoleLogger, DiagLogLevel } = dynamicRequire('@opentelemetry/api', errPrefix, from)
    const { NodeSDK } = dynamicRequire('@opentelemetry/sdk-node', errPrefix, from)
    const { HttpInstrumentation } = dynamicRequire('@opentelemetry/instrumentation-http', errPrefix, from)
    const { BatchSpanProcessor } = dynamicRequire('@opentelemetry/sdk-trace', errPrefix, from)
    const { OTLPTraceExporter } = dynamicRequire('@opentelemetry/exporter-trace-otlp-http', errPrefix, from)
    const { CompressionAlgorithm } = dynamicRequire('@opentelemetry/otlp-exporter-base', errPrefix, from)
    const { ATTR_SERVICE_NAME, ATTR_SERVICE_VERSION } = dynamicRequire(
      '@opentelemetry/semantic-conventions',
      errPrefix,
      from,
    )
    const { resourceFromAttributes } = dynamicRequire('@opentelemetry/resources', errPrefix, from)

    diag.setLogger(new DiagConsoleLogger(), DiagLogLevel.INFO)

    this.otelSdk = new NodeSDK({
      resource: resourceFromAttributes({
        [ATTR_SERVICE_VERSION]: packageJson.version,
        [ATTR_SERVICE_NAME]: 'daytona-typescript-sdk',
      }),
      instrumentations: [
        new HttpInstrumentation({
          requireParentforOutgoingSpans: false,
        }),
      ],
      spanProcessors: [
        new BatchSpanProcessor({
          exporter: new OTLPTraceExporter({
            compression: CompressionAlgorithm.GZIP,
          }),
        }),
      ],
    })

    this.otelSdk.start()

    // Flush and shutdown OTEL on process exit
    process.on('SIGTERM', async () => {
      await this.otelSdk?.shutdown()
    })
  }

  async [Symbol.asyncDispose](): Promise<void> {
    this.eventSubscriptionManager.shutdown()
    this.eventDispatcher?.disconnect()

    if (!this.otelSdk) {
      return
    }

    await this.otelSdk.shutdown()
  }

  /**
   * Creates Sandboxes from specified or default snapshot. You can specify various parameters,
   * including language, image, environment variables, and volumes.
   *
   * @param {CreateSandboxFromSnapshotParams} [params] - Parameters for Sandbox creation from snapshot
   * @param {object} [options] - Options for the create operation
   * @param {number} [options.timeout] - Timeout in seconds (0 means no timeout, default is 60)
   * @returns {Promise<Sandbox>} The created Sandbox instance
   *
   * @example
   * const sandbox = await daytona.create();
   *
   * @example
   * // Create a custom sandbox
   * const params: CreateSandboxFromSnapshotParams = {
   *     language: 'typescript',
   *     snapshot: 'my-snapshot-id',
   *     envVars: {
   *         NODE_ENV: 'development',
   *         DEBUG: 'true'
   *     },
   *     autoStopInterval: 60,
   *     autoArchiveInterval: 60,
   *     autoDeleteInterval: 120
   * };
   * const sandbox = await daytona.create(params, { timeout: 100 });
   */
  public async create(params?: CreateSandboxFromSnapshotParams, options?: { timeout?: number }): Promise<Sandbox>
  /**
   * Creates Sandboxes from specified image available on some registry or declarative Daytona Image. You can specify various parameters,
   * including resources, language, image, environment variables, and volumes. Daytona creates snapshot from
   * provided image and uses it to create Sandbox.
   *
   * @param {CreateSandboxFromImageParams} [params] - Parameters for Sandbox creation from image
   * @param {object} [options] - Options for the create operation
   * @param {number} [options.timeout] - Timeout in seconds (0 means no timeout, default is 60)
   * @param {function} [options.onSnapshotCreateLogs] - Callback function to handle snapshot creation logs.
   * @returns {Promise<Sandbox>} The created Sandbox instance
   *
   * @example
   * const sandbox = await daytona.create({ image: 'debian:12.9' }, { timeout: 90, onSnapshotCreateLogs: console.log });
   *
   * @example
   * // Create a custom sandbox
   * const image = Image.base('alpine:3.18').pipInstall('numpy');
   * const params: CreateSandboxFromImageParams = {
   *     language: 'typescript',
   *     image,
   *     envVars: {
   *         NODE_ENV: 'development',
   *         DEBUG: 'true'
   *     },
   *     resources: {
   *         cpu: 2,
   *         memory: 4 // 4GB RAM
   *     },
   *     autoStopInterval: 60,
   *     autoArchiveInterval: 60,
   *     autoDeleteInterval: 120
   * };
   * const sandbox = await daytona.create(params, { timeout: 100, onSnapshotCreateLogs: console.log });
   */
  public async create(
    params?: CreateSandboxFromImageParams,
    options?: { onSnapshotCreateLogs?: (chunk: string) => void; timeout?: number },
  ): Promise<Sandbox>
  @WithInstrumentation()
  public async create(
    params?: CreateSandboxFromSnapshotParams | CreateSandboxFromImageParams,
    options: { onSnapshotCreateLogs?: (chunk: string) => void; timeout?: number } = { timeout: 60 },
  ): Promise<Sandbox> {
    const startTime = Date.now()

    options = typeof options === 'number' ? { timeout: options } : { ...options }
    if (options.timeout == undefined || options.timeout == null) {
      options.timeout = 60
    }

    if (params == null) {
      params = { language: 'python' }
    }
    if (!params.language) {
      params.language = 'python'
    }

    const labels = params.labels || {}
    if (params.language) {
      const validLanguages = Object.values(CodeLanguage) as string[]
      if (!validLanguages.includes(params.language)) {
        throw new DaytonaInvalidArgumentError(
          `Invalid ${CODE_TOOLBOX_LANGUAGE_LABEL}: ${params.language}. Supported languages: ${validLanguages.join(', ')}`,
        )
      }
      labels[CODE_TOOLBOX_LANGUAGE_LABEL] = params.language
    }

    if (options.timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    if (
      params.autoStopInterval !== undefined &&
      (!Number.isInteger(params.autoStopInterval) || params.autoStopInterval < 0)
    ) {
      throw new DaytonaInvalidArgumentError('autoStopInterval must be a non-negative integer')
    }

    if (
      params.autoPauseInterval !== undefined &&
      (!Number.isInteger(params.autoPauseInterval) || params.autoPauseInterval < 0)
    ) {
      throw new DaytonaInvalidArgumentError('autoPauseInterval must be a non-negative integer')
    }

    if (params.autoStopInterval && params.autoPauseInterval) {
      throw new DaytonaInvalidArgumentError(
        'autoStopInterval and autoPauseInterval are mutually exclusive. Set at most one of them to a non-zero value',
      )
    }

    if (params.autoPauseInterval && (params.ephemeral || params.autoDeleteInterval === 0)) {
      throw new DaytonaInvalidArgumentError(
        'Ephemeral sandboxes cannot have auto-pause enabled. Set autoPauseInterval to 0',
      )
    }

    if (params.ephemeral) {
      if (params.autoDeleteInterval !== undefined && params.autoDeleteInterval !== 0) {
        console.warn(
          "'ephemeral' and 'autoDeleteInterval' cannot be used together. If ephemeral is true, autoDeleteInterval will be ignored and set to 0.",
        )
      }
      params.autoDeleteInterval = 0
    }

    if (
      params.autoArchiveInterval !== undefined &&
      (!Number.isInteger(params.autoArchiveInterval) || params.autoArchiveInterval < 0)
    ) {
      throw new DaytonaInvalidArgumentError('autoArchiveInterval must be a non-negative integer')
    }

    if (params.ttlMinutes !== undefined && (!Number.isInteger(params.ttlMinutes) || params.ttlMinutes < 0)) {
      throw new DaytonaInvalidArgumentError('ttlMinutes must be a non-negative integer')
    }

    if (params.queueTimeout !== undefined && (!Number.isInteger(params.queueTimeout) || params.queueTimeout < 1)) {
      throw new DaytonaInvalidArgumentError('queueTimeout must be a positive integer')
    }

    // Set only after POST /sandbox returns. The catch below reads it when a
    // later timeout discards the Sandbox object the caller would have received.
    let createdSandboxId: string | undefined

    try {
      const regionId = params.target || this.target
      let buildInfo: any | undefined
      let snapshot: string | undefined
      let resources: CreateSandboxResources | undefined

      if ('snapshot' in params) {
        snapshot = params.snapshot
      }

      if ('image' in params) {
        if (typeof params.image === 'string') {
          buildInfo = {
            dockerfileContent: Image.base(params.image).dockerfile,
          }
        } else if (params.image instanceof Image) {
          const contextHashes = await SnapshotService.processImageContext(
            this.objectStorageApi,
            params.image,
            this.getBuildContextUploadAccess,
            regionId,
          )
          buildInfo = {
            contextHashes,
            dockerfileContent: params.image.dockerfile,
          }
        }
      }

      if ('resources' in params) {
        resources = params.resources
      }

      const response = await this.sandboxApi.createSandbox(
        {
          name: params.name,
          snapshot: snapshot,
          buildInfo,
          user: params.user,
          env: params.envVars || {},
          labels: labels,
          public: params.public,
          target: regionId,
          cpu: resources?.cpu,
          cpuPerNode: resources?.cpuPerNode,
          gpu: resources?.gpu,
          gpuType:
            resources?.gpuType === undefined
              ? undefined
              : Array.isArray(resources.gpuType)
                ? resources.gpuType
                : [resources.gpuType],
          spot: params.spot,
          memory: resources?.memory,
          memoryPerNode: resources?.memoryPerNode,
          disk: resources?.disk,
          diskPerNode: resources?.diskPerNode,
          autoStopInterval: params.autoStopInterval,
          autoPauseInterval: params.autoPauseInterval,
          autoArchiveInterval: params.autoArchiveInterval,
          autoDeleteInterval: params.autoDeleteInterval,
          ttlMinutes: params.ttlMinutes,
          queueTimeout: params.queueTimeout,
          volumes: params.volumes,
          kvm: params.kvm,
          networkBlockAll: params.networkBlockAll,
          networkAllowList: params.networkAllowList,
          domainAllowList: params.domainAllowList,
          outboundProxyUrl: params.outboundProxyUrl,
          otelEndpointOverride: params.otelEndpointOverride,
          linkedSandbox: params.linkedSandbox,
          secrets: params.secrets
            ? Object.entries(params.secrets).map(([envVar, secretName]) => ({ [envVar]: secretName }))
            : undefined,
        },
        undefined,
        {
          timeout: options.timeout * 1000,
        },
      )

      let sandboxInstance = response.data
      createdSandboxId = sandboxInstance.id

      if (sandboxInstance.state === SandboxState.PENDING_BUILD && options.onSnapshotCreateLogs) {
        const terminalStates: SandboxState[] = [
          SandboxState.STARTED,
          SandboxState.STARTING,
          SandboxState.ERROR,
          SandboxState.BUILD_FAILED,
          SandboxState.DESTROYED,
        ]

        while (sandboxInstance.state === SandboxState.PENDING_BUILD) {
          if (options.timeout) {
            const elapsed = (Date.now() - startTime) / 1000
            if (elapsed > options.timeout) {
              throw new DaytonaTimeoutError(
                `Sandbox build has been pending for more than ${options.timeout} seconds. Please check the sandbox state again later.`,
              )
            }
          }
          await new Promise((resolve) => setTimeout(resolve, 1000))
          sandboxInstance = (await this.sandboxApi.getSandbox(sandboxInstance.id)).data
        }

        try {
          const response = await this.sandboxApi.getBuildLogsUrl(sandboxInstance.id)
          const url = buildLogsFollowUrl(response.data.url, this.apiUrl, sandboxInstance.id)

          await processStreamingResponse(
            () => fetchBuildLogs(url, this.clientConfig.baseOptions.headers),
            (chunk) => options.onSnapshotCreateLogs?.(chunk.trimEnd()),
            async () => {
              sandboxInstance = (await this.sandboxApi.getSandbox(sandboxInstance.id)).data
              return sandboxInstance.state !== undefined && terminalStates.includes(sandboxInstance.state)
            },
          )
        } catch (streamError) {
          const refreshed = await this.sandboxApi.getSandbox(sandboxInstance.id).catch(() => undefined)
          if (!refreshed || !Daytona.isDestroyedByLifecycle(refreshed.data)) {
            throw streamError
          }
          sandboxInstance = refreshed.data
        }
      }

      const sandbox = new Sandbox(
        await this.ensureToolboxProxyUrl(sandboxInstance),
        new Configuration(structuredClone(this.clientConfig)),
        Daytona.createAxiosInstance(this.requestTimeoutMs),
        this.sandboxApi,
        this.getAnalyticsApiUrl,
        this.eventSubscriptionManager,
        this.requestTimeoutMs,
      )

      if (sandbox.state !== 'started') {
        const timeElapsed = Date.now() - startTime
        await sandbox.waitUntilStarted(
          options.timeout ? Math.max(0.001, options.timeout - timeElapsed / 1000) : options.timeout,
        )
      }

      return sandbox
    } catch (error) {
      if (error instanceof DaytonaTimeoutError && !(error instanceof DaytonaQueueTimeoutError)) {
        let message = `Failed to create and start sandbox within ${options.timeout} seconds. Operation timed out.`
        if (createdSandboxId) {
          message +=
            ` Sandbox ${createdSandboxId} was created before the timeout and may still be starting.` +
            ` Use get('${createdSandboxId}') to check on it, and pass the returned Sandbox to delete() to remove it.`
        }
        const timeoutError = new DaytonaTimeoutError(message, error.statusCode, error.headers, error.code, error.source)
        timeoutError.sandboxId = createdSandboxId
        throw timeoutError
      }

      throw error
    }
  }

  /**
   * Gets a Sandbox by its ID or name.
   *
   * @param {string} sandboxIdOrName - The ID or name of the Sandbox to retrieve
   * @returns {Promise<Sandbox>} The Sandbox
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id-or-name');
   * console.log(`Sandbox state: ${sandbox.state}`);
   */
  @WithInstrumentation()
  public async get(sandboxIdOrName: string): Promise<Sandbox> {
    const response = await this.sandboxApi.getSandbox(sandboxIdOrName)
    const sandboxInstance = await this.ensureToolboxProxyUrl(response.data)

    return new Sandbox(
      sandboxInstance,
      structuredClone(this.clientConfig),
      Daytona.createAxiosInstance(this.requestTimeoutMs),
      this.sandboxApi,
      this.getAnalyticsApiUrl,
      this.eventSubscriptionManager,
      this.requestTimeoutMs,
    )
  }

  /**
   * Returns an async iterator over the Sandboxes matching the given query, fetching pages as it goes.
   * The result is not an array or a Promise: consume it with `for await`, or collect it into an array
   * with `Array.fromAsync` (Node.js 22+) or a `for await` loop.
   *
   * Before 0.180.0 this method returned `Promise<PaginatedSandboxes>` and took `(labels, page, limit)`;
   * code that awaits it and reads `.items` must iterate instead.
   *
   * The iterator makes one additional request for each sandbox with more than 8 GPUs to fetch its nodes. A gang deleted
   * between listing and fetching its node details is skipped.
   *
   * @param {ListSandboxesQuery} [query] - Optional filters, sorting, and per-page size.
   * @returns {AsyncIterableIterator<Sandbox>}
   *
   * @example
   * for await (const sandbox of daytona.list({ labels: { env: 'dev' } })) {
   *   console.log(sandbox.id)
   * }
   *
   * @example
   * // Collect every matching Sandbox into an array
   * const sandboxes = await Array.fromAsync(daytona.list({ labels: { env: 'dev' } })) // Node.js 22+
   *
   * // Without Array.fromAsync
   * const all: Sandbox[] = []
   * for await (const sandbox of daytona.list()) all.push(sandbox)
   */
  public list(query?: ListSandboxesQuery): AsyncIterableIterator<Sandbox> {
    const { sandboxApi, clientConfig, eventSubscriptionManager, requestTimeoutMs } = this
    const getAnalyticsApiUrl = this.getAnalyticsApiUrl
    const ensureToolboxProxyUrl = this.ensureToolboxProxyUrl.bind(this)
    const tracer = trace.getTracer('daytona-typescript-sdk')

    async function* generator(): AsyncGenerator<Sandbox> {
      let cursor: string | undefined = undefined
      let firstPage = true

      while (true) {
        // Stop only when we've fetched at least one page and there's no further cursor.
        if (!firstPage && !cursor) {
          break
        }

        const span = tracer.startSpan(
          'Daytona.list.fetchPage',
          {
            attributes: {
              component: 'Daytona',
              method: 'list',
            },
          },
          context.active(),
        )

        let response
        try {
          response = await context.with(trace.setSpan(context.active(), span), () =>
            sandboxApi.listSandboxes(
              undefined,
              cursor,
              query?.limit,
              query?.id,
              query?.name,
              query?.labels ? JSON.stringify(query.labels) : undefined,
              undefined,
              undefined,
              query?.states,
              query?.snapshots,
              query?.targets,
              undefined,
              query?.minCpu,
              query?.maxCpu,
              query?.minMemoryGib,
              query?.maxMemoryGib,
              query?.minDiskGib,
              query?.maxDiskGib,
              undefined,
              undefined,
              query?.isPublic,
              query?.isRecoverable,
              query?.createdAtAfter,
              query?.createdAtBefore,
              query?.lastActivityAfter,
              query?.lastActivityBefore,
              query?.autoDestroyAtAfter,
              query?.autoDestroyAtBefore,
              query?.sort,
              query?.order,
            ),
          )
          span.setStatus({ code: SpanStatusCode.OK })
        } catch (error) {
          span.setStatus({
            code: SpanStatusCode.ERROR,
            message: error instanceof Error ? error.message : String(error),
          })
          span.recordException(error instanceof Error ? error : new Error(String(error)))
          throw error
        } finally {
          span.end()
        }

        firstPage = false

        for (const sandbox of response.data.items) {
          // SandboxListItem deliberately stays lightweight and does not carry
          // internal member rows. This release uses whole 8-GPU nodes, so
          // gangs have more than 8 GPUs. Ordinary sandboxes need no extra GET.
          let sandboxWithNodes: SandboxDto | typeof sandbox
          try {
            sandboxWithNodes = sandbox.gpu > 8 ? (await sandboxApi.getSandbox(sandbox.id)).data : sandbox
          } catch (error) {
            // A listed gang may be deleted before its hydration GET.
            if (error instanceof DaytonaNotFoundError) continue
            throw error
          }
          // Sandbox ctor mutates clientConfig.basePath — clone per item.
          const hydratedSandbox = await ensureToolboxProxyUrl(sandboxWithNodes)
          yield new Sandbox(
            hydratedSandbox,
            structuredClone(clientConfig),
            Daytona.createAxiosInstance(requestTimeoutMs),
            sandboxApi,
            getAnalyticsApiUrl,
            eventSubscriptionManager,
            requestTimeoutMs,
          )
        }

        cursor = response.data.nextCursor ?? undefined
        if (!cursor) {
          break
        }
      }
    }

    return generator()
  }

  private static isDestroyedByLifecycle(sandbox: SandboxDto): boolean {
    return sandbox.state === SandboxState.DESTROYED && Boolean(sandbox.queueTimedOutAt || sandbox.spotEvictedAt)
  }

  private async ensureToolboxProxyUrl<T extends SandboxDto | SandboxListItemDto>(sandboxDto: T): Promise<T> {
    if (sandboxDto.toolboxProxyUrl) {
      return sandboxDto
    }

    const proxyUrl = await this.sandboxApi.getToolboxProxyUrl(sandboxDto.id)
    return {
      ...sandboxDto,
      toolboxProxyUrl: proxyUrl.data.url,
    }
  }

  /**
   * Starts a Sandbox and waits for it to be ready.
   *
   * Resuming a Windows or Linux VM Sandbox can take minutes, longer than the
   * default 60-second timeout. Pass a longer timeout for VM Sandboxes.
   *
   * @param {Sandbox} sandbox - The Sandbox to start
   * @param {number} [timeout] - Optional timeout in seconds (0 means no timeout)
   * @returns {Promise<void>}
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id');
   * await daytona.start(sandbox, 300);  // VM Sandboxes can take minutes to resume
   */
  @WithInstrumentation()
  public async start(sandbox: Sandbox, timeout?: number) {
    await sandbox.start(timeout)
  }

  /**
   * Stops a Sandbox.
   *
   * @param {Sandbox} sandbox - The Sandbox to stop
   * @returns {Promise<void>}
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id');
   * await daytona.stop(sandbox);
   */
  @WithInstrumentation()
  public async stop(sandbox: Sandbox) {
    await sandbox.stop()
  }

  /**
   * Forks a Sandbox, creating a new Sandbox with an identical filesystem.
   *
   * @param {Sandbox} sandbox - The Sandbox to fork
   * @param {ForkSandboxParams} [params] - Fork parameters
   * @param {string} [params.name] - Optional name for the forked Sandbox
   * @param {number} [timeout] - Timeout in seconds (0 means no timeout, default is 60)
   * @returns {Promise<Sandbox>} The forked Sandbox
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id');
   * const forked = await daytona.fork(sandbox, { name: 'my-fork' });
   * console.log(`Forked sandbox: ${forked.id}`);
   */
  @WithInstrumentation()
  public async fork(sandbox: Sandbox, params?: ForkSandboxParams, timeout = 60): Promise<Sandbox> {
    return await sandbox.fork(params, timeout)
  }

  /**
   * @deprecated Use `fork` instead. This method will be removed in a future version.
   * @see {@link Daytona.fork}
   */
  public async _experimental_fork(sandbox: Sandbox, params?: ForkSandboxParams, timeout = 60): Promise<Sandbox> {
    return this.fork(sandbox, params, timeout)
  }

  /**
   * Requests deletion of a Sandbox and returns without waiting for it to be destroyed, unless `wait` is true.
   *
   * With the default `wait = false`, the Sandbox can still be returned by `get()` and `list()` for a short
   * time after this resolves. Pass `wait = true` to resolve only once it reaches the 'destroyed' state.
   *
   * @param {Sandbox} sandbox - The Sandbox to delete
   * @param {number} timeout - Timeout in seconds (0 means no timeout, default is 60)
   * @param {boolean} wait - If true, wait until the Sandbox is destroyed (default is false)
   * @returns {Promise<void>}
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id');
   * await daytona.delete(sandbox); // Returns once the deletion request is accepted
   * // Or, to return once the Sandbox is destroyed:
   * // await daytona.delete(sandbox, 60, true);
   */
  @WithInstrumentation()
  public async delete(sandbox: Sandbox, timeout = 60, wait = false) {
    await sandbox.delete(timeout, wait)
  }

  /**
   * @hidden
   */
  public static createAxiosInstance(requestTimeoutMs?: number): AxiosInstance {
    const axiosInstance = axios.create({
      timeout: requestTimeoutMs ?? DEFAULT_REQUEST_TIMEOUT_MS,
      // Every request carries the caller's credential, so a redirect is never followed.
      maxRedirects: 0,
      // Some edge/worker runtimes reject the `cache: 'default'` that axios'
      // fetch adapter would otherwise apply, so set a mode they accept.
      // Ignored by the Node http adapter. API responses are not cacheable anyway.
      fetchOptions: { cache: 'no-store' },
      // Never axios' XMLHttpRequest adapter: it follows redirects whatever maxRedirects says. Node, Bun and
      // Deno use the http adapter; browsers and other runtimes the fetch adapter, which maxRedirects: 0 turns
      // into a manual-redirect fetch.
      adapter: withConnectionRetry(axios.getAdapter(['http', 'fetch'])),
    })

    // A browser answers the manual-redirect fetch that maxRedirects: 0 sends with an opaque
    // response whose status is 0, which axios settles as a success without calling
    // validateStatus. Only an unfollowed redirect gives status 0, so it is an error.
    axiosInstance.interceptors.response.use((response) => {
      if (response.status === 0) throw new DaytonaError(REDIRECT_NOT_FOLLOWED_MESSAGE)
      return response
    })

    // Request interceptor: Inject trace context into headers
    axiosInstance.interceptors.request.use(
      (requestConfig: InternalAxiosRequestConfig) => {
        // Get the current active context (which may contain an active span)
        const currentContext = context.active()

        // Inject trace context into HTTP headers using W3C Trace Context propagation
        // This adds headers like 'traceparent' and 'tracestate'
        propagation.inject(currentContext, requestConfig.headers)

        // Store the start time for duration calculation
        ;(requestConfig as any).metadata = { startTime: Date.now() }

        return requestConfig
      },
      (error) => {
        return Promise.reject(error)
      },
    )

    axiosInstance.interceptors.response.use(
      (response) => {
        return response
      },
      (error) => {
        if (error instanceof AxiosError) {
          throw createAxiosDaytonaError(error)
        }

        throw new DaytonaError(error instanceof Error ? error.message : String(error))
      },
    )

    axiosInstance.interceptors.response.use(
      (response) => {
        const startTime = (response.config as any).metadata?.startTime
        if (startTime) {
          const duration = Date.now() - startTime

          // Get the active span to add attributes
          const activeSpan = trace.getActiveSpan()
          // Only modify the span if it's still recording (not ended)
          if (activeSpan && activeSpan.isRecording()) {
            // Add response metadata to the span
            activeSpan.setAttributes({
              'http.response.status_code': response.status,
              'http.response.duration_ms': duration,
              // 'http.response.size_bytes': JSON.stringify(response.data).length,
            })
          }
        }

        return response
      },
      (error) => {
        const startTime = (error.config as any)?.metadata?.startTime
        if (startTime) {
          const duration = Date.now() - startTime

          // Get the active span to record the error
          const activeSpan = trace.getActiveSpan()
          // Only modify the span if it's still recording (not ended)
          if (activeSpan && activeSpan.isRecording()) {
            activeSpan.setStatus({
              code: SpanStatusCode.ERROR,
              message: error.message,
            })

            activeSpan.setAttributes({
              'http.response.duration_ms': duration,
              'error.type': error.name,
              'error.message': error.message,
            })

            if (error.response) {
              activeSpan.setAttribute('http.response.status_code', error.response.status)
            }

            // Record the exception on the span
            activeSpan.recordException(error)
          }
        }

        return Promise.reject(error)
      },
    )

    return axiosInstance
  }
}
