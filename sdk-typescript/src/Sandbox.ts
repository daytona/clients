/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { SandboxState, SandboxApi, SandboxBackupStateEnum, Configuration } from '@daytona/api-client'
import {
  TelemetryApi as AnalyticsTelemetryApi,
  Configuration as AnalyticsConfiguration,
} from '@daytona/analytics-api-client'
import type { ModelsMetricPoint } from '@daytona/analytics-api-client'
import type {
  Sandbox as SandboxDto,
  SandboxListItem as SandboxListItemDto,
  SandboxClass,
  SandboxDesiredState,
  GpuType,
  PortPreviewUrl,
  SandboxVolume,
  BuildInfo,
  SshAccessDto,
  SshAccessValidationDto,
  SignedPortPreviewUrl,
  ResizeSandbox,
  CreateSandboxSnapshot,
  UpdateSandboxNetworkSettings,
  SandboxListSortField,
  SandboxListSortDirection,
  MetricSeries,
  GangMembershipOperation,
} from '@daytona/api-client'
import { Daytona } from './Daytona'
import type { ForkSandboxParams, Resources } from './Daytona'
import {
  FileSystemApi,
  GitApi,
  ProcessApi,
  LspApi,
  InfoApi,
  SystemApi,
  ComputerUseApi,
  InterpreterApi,
  ServerApi,
} from '@daytona/toolbox-api-client'
import type { SystemMetrics } from '@daytona/toolbox-api-client'
import { FileSystem } from './FileSystem'
import { Git } from './Git'
import { Process } from './Process'
import { LspLanguageId, LspServer } from './LspServer'
import {
  DaytonaError,
  DaytonaInvalidArgumentError,
  DaytonaNotFoundError,
  DaytonaQueueTimeoutError,
  DaytonaSpotEvictedError,
  DaytonaTimeoutError,
} from './errors/DaytonaError'
import { CODE_TOOLBOX_LANGUAGE_LABEL } from './Daytona'
import { ComputerUse } from './ComputerUse'
import type { AxiosInstance } from 'axios'
import { CodeInterpreter } from './CodeInterpreter'
import { WithInstrumentation } from './utils/otel.decorator'
import { EventSubscriptionManager } from './utils/EventSubscriptionManager'
import { SUBSCRIPTION_REJECTED_EVENT } from './utils/EventDispatcher'
import { buildSignedFileUrl } from './utils/fileUrlSigning'
import {
  REFUSED_ANALYTICS_URL_MESSAGE,
  REFUSED_TOOLBOX_URL_MESSAGE,
  apiSuppliedUrlAllowed,
  apiUrlOf,
  ensureToolboxUrlAllowed,
  setToolboxUrlAllowed,
} from './utils/ApiSuppliedUrl'
import { WaitPollCadence, isRetryablePollError, retryAfterMs } from './utils/WaitPolling'
import { checkNodeRdma, SandboxNode } from './SandboxNode'
import type { ExecuteResponse } from './types/ExecuteResponse'

export interface NodeExecuteOptions {
  /** Execution limit per rank in seconds. Omitted or 0 disables it. */
  timeout?: number
}

/** CPU, memory, and disk allocated to one appended Sandbox node. */
export interface NodeResources {
  cpu: number
  memory: number
  disk: number
}

export interface SandboxNodeProcess {
  /** Execute on every node in parallel and return buffered output by rank. Use per-node sessions for live output. */
  executeCommand(command: string, options?: NodeExecuteOptions): Promise<Record<number, ExecuteResponse>>
}

export interface SandboxNodeFileSystem {
  /** Upload the same file to every current node in parallel. Successful uploads are not rolled back. */
  uploadFile(src: string | Buffer, dst: string, timeout?: number): Promise<void>
}

export interface SandboxNodeCollection extends ReadonlyArray<SandboxNode> {
  readonly process: SandboxNodeProcess
  readonly fs: SandboxNodeFileSystem
  /** Append one rank for each resource specification and wait for completion. */
  add(nodes: ReadonlyArray<NodeResources>, timeout?: number): Promise<GangMembershipOperation>
  /** Release the highest ranks and wait for completion. */
  release(count?: number, timeout?: number): Promise<GangMembershipOperation>
  /** Replace a degraded rank and wait for completion. */
  replace(rank: number, timeout?: number): Promise<GangMembershipOperation>
}

interface SandboxNodeCollectionCallbacks {
  add(nodes: ReadonlyArray<NodeResources>, timeout?: number): Promise<GangMembershipOperation>
  release(count?: number, timeout?: number): Promise<GangMembershipOperation>
  replace(rank: number, timeout?: number): Promise<GangMembershipOperation>
}

function snapshotNodes(nodes: ReadonlyArray<SandboxNode>): SandboxNode[] {
  if (nodes.length === 0) throw new DaytonaError('Node membership is unavailable. Call refreshData() and retry.')
  return [...nodes]
}

async function executeOnNodes(
  nodes: ReadonlyArray<SandboxNode>,
  command: string,
  options: NodeExecuteOptions = {},
): Promise<Record<number, ExecuteResponse>> {
  if (options.timeout !== undefined && (!Number.isSafeInteger(options.timeout) || options.timeout < 0)) {
    throw new DaytonaInvalidArgumentError('timeout must be a non-negative integer')
  }
  const snapshot = snapshotNodes(nodes)
  const outcomes = await Promise.allSettled(
    snapshot.map(async (node): Promise<ExecuteResponse> => {
      if (snapshot.length > 1) await checkNodeRdma(node)
      return options.timeout === undefined
        ? node.process.executeCommand(command)
        : node.process.executeCommand(command, undefined, undefined, options.timeout)
    }),
  )
  const results: Record<number, ExecuteResponse> = {}
  const failures: Record<number, unknown> = {}
  outcomes.forEach((outcome, index) => {
    const rank = snapshot[index].rank
    if (outcome.status === 'fulfilled') results[rank] = outcome.value
    else failures[rank] = outcome.reason
  })
  const failed = Object.entries(failures)
  if (failed.length) {
    const first = failed[0][1]
    if (snapshot.length === 1 && first instanceof Error) {
      throw Object.assign(first, { nodeFailures: failures, nodeResults: results })
    }
    const details = failed.map(([rank, reason]) => `rank ${rank}: ${String(reason)}`).join('; ')
    const ErrorType = failed.every(([, reason]) => reason instanceof DaytonaTimeoutError)
      ? DaytonaTimeoutError
      : DaytonaError
    const error = new ErrorType(`Command failed on ${details}`)
    error.nodeResults = results
    error.nodeFailures = failures
    error.cause = first
    throw error
  }
  return results
}

async function uploadToNodes(
  nodes: ReadonlyArray<SandboxNode>,
  src: string | Buffer,
  dst: string,
  timeout = 30 * 60,
): Promise<void> {
  const snapshot = snapshotNodes(nodes)
  const results = await Promise.allSettled(
    snapshot.map((node) =>
      // Narrow the union for FileSystem's path and buffer overloads.
      typeof src === 'string' ? node.fs.uploadFile(src, dst, timeout) : node.fs.uploadFile(src, dst, timeout),
    ),
  )
  const failures = results.flatMap((result, index) =>
    result.status === 'rejected' ? [{ rank: snapshot[index].rank, error: result.reason }] : [],
  )
  if (failures.length) {
    const ranks = failures.map(({ rank }) => rank).sort((left, right) => left - right)
    const details = failures
      .sort((left, right) => left.rank - right.rank)
      .map(({ rank, error }) => `rank ${rank}: ${error instanceof Error ? error.message : String(error)}`)
      .join('; ')
    throw new DaytonaError(`Failed to upload file to node ranks [${ranks.join(', ')}]: ${details}`)
  }
}

function createSandboxNodeCollection(callbacks: SandboxNodeCollectionCallbacks): SandboxNodeCollection {
  const nodes: SandboxNode[] = []
  Object.defineProperties(nodes, {
    process: {
      value: {
        executeCommand: (command: string, options?: NodeExecuteOptions) => executeOnNodes(nodes, command, options),
      },
    },
    fs: {
      value: {
        uploadFile: (src: string | Buffer, dst: string, timeout?: number) => uploadToNodes(nodes, src, dst, timeout),
      },
    },
    add: { value: callbacks.add },
    release: { value: callbacks.release },
    replace: { value: callbacks.replace },
  })
  return nodes as unknown as SandboxNodeCollection
}

/**
 * A state subscription taken before an operation's request and handed to the operation's wait.
 * The wait may skip its first read when the subscription was live before the request was sent.
 */
type PreparedStateWait = {
  subId: string
  live: boolean
  stateEventCount: number
  connectionEpoch: number
  // Set once the cached state comes from the operation's response or a successful read taken after
  // subscribing; without it the wait must read first.
  hasFreshState: boolean
}

// Older servers may return an empty body from lifecycle operations.
function isSandboxDto(data: unknown): data is SandboxDto {
  if (typeof data !== 'object' || data === null) return false
  const state = (data as { state?: unknown }).state
  return typeof state === 'string' && state !== ''
}

/**
 * Represents a Daytona Sandbox.
 *
 * @property {FileSystem} fs - File system operations interface
 * @property {Git} git - Git operations interface
 * @property {Process} process - Process execution interface
 * @property {CodeInterpreter} codeInterpreter - Stateful interpreter interface for executing code.
 *   Currently supports only Python. For other languages, use the `process.codeRun` method.
 * @property {ComputerUse} computerUse - Computer use operations interface for desktop automation
 * @property {string} id - Unique identifier for the Sandbox
 * @property {string} organizationId - Organization ID of the Sandbox
 * @property {string} [snapshot] - Daytona snapshot used to create the Sandbox
 * @property {string} user - OS user running in the Sandbox
 * @property {Record<string, string>} [env] - Environment variables set in the Sandbox
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {Record<string, string>} labels - Custom labels attached to the Sandbox
 * @property {boolean} public - Whether the Sandbox is publicly accessible
 * @property {string} target - Target location of the runner where the Sandbox runs
 * @property {number} cpu - Number of CPUs allocated to the Sandbox
 * @property {number} gpu - Number of GPUs allocated to the Sandbox
 * @property {boolean} [spot] - Whether this is a spot GPU Sandbox. Spot Sandboxes may be instantly terminated to free
 * capacity for on-demand GPU Sandboxes
 * @property {string} [spotEvictedAt] - When the Sandbox was evicted by spot preemption
 * @property {number | null} [queueTimeout] - Minutes the sandbox was allowed to wait for runner assignment before the API destroyed it. Null when no per-sandbox queue timeout was recorded.
 * @property {GpuType} [gpuType] - The GPU type assigned to the Sandbox
 * @property {number} memory - Amount of memory allocated to the Sandbox in GiB
 * @property {number} disk - Amount of disk space allocated to the Sandbox in GiB
 * @property {SandboxState} state - Current state of the Sandbox (e.g., "started", "stopped")
 * @property {SandboxDesiredState} [desiredState] - The state the system is driving the Sandbox toward
 * @property {string} [errorReason] - Error message if Sandbox is in error state
 * @property {boolean} [recoverable] - Whether the Sandbox error is recoverable.
 * @property {SandboxBackupStateEnum} [backupState] - Current state of Sandbox backup
 * @property {string} [backupCreatedAt] - When the backup was created (not returned by list results;
 * call `refreshData()` on each item to populate)
 * @property {number} [autoStopInterval] - Auto-stop interval in minutes
 * @property {number} [autoPauseInterval] - Auto-pause interval in minutes
 * @property {number} [autoArchiveInterval] - Auto-archive interval in minutes
 * @property {number} [autoDeleteInterval] - Auto-delete interval in minutes
 * @property {string} [autoDestroyAt] - When the Sandbox will be automatically destroyed (only set when a TTL is configured)
 * @property {string} [queueTimedOutAt] - When the Sandbox was destroyed by the API after exceeding its queue timeout
 * @property {Array<SandboxVolume>} [volumes] - Volumes attached to the Sandbox (not returned by
 * list results; call `refreshData()` on each item to populate)
 * @property {BuildInfo} [buildInfo] - Build information for the Sandbox if it was created from dynamic build
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {string} [createdAt] - When the Sandbox was created
 * @property {string} [updatedAt] - When the Sandbox was last updated
 * @property {string} [lastActivityAt] - When the Sandbox last had activity
 * @property {boolean} [kvm] - Whether the sandbox exposes KVM (/dev/kvm) to its guest.
 * @property {boolean} [networkBlockAll] - Whether to block all network access for the Sandbox
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {string} [networkAllowList] - Comma-separated list of allowed CIDR network addresses for the Sandbox
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {string} [domainAllowList] - Comma-separated list of allowed domains for the Sandbox
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {string} [outboundProxyUrl] - Outbound proxy URL to route the Sandbox HTTP(S) traffic through. Applied via the HTTP(S)_PROXY environment variables (convenience routing, not a security boundary on its own); combine with domainAllowList for unbypassable network-layer enforcement.
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {string} [linkedSandboxId] - ID of the Sandbox this Sandbox is linked to. When set, the Sandbox is co-located on the same runner as the linked Sandbox.
 * (not returned by list results; call `refreshData()` on each item to populate)
 * @property {SandboxClass} [sandboxClass] - The class of the Sandbox (e.g., "linux-vm", "container")
 * @property {string} [warmPoolId] - ID of the warm pool this Sandbox waits in; set only while it is an unclaimed member
 * @property {string} [daemonVersion] - The version of the daemon running in the Sandbox
 * @property {string} [otelEndpointOverride] - OTel collector endpoint override for the Sandbox. When set, sandbox OTel
 * data is sent to this endpoint instead of the default collector and is not available in the Daytona analytics API or
 * dashboard. (not returned by list results; call `refreshData()` on each item to populate)
 *
 * @class
 */
export class Sandbox {
  public readonly fs: FileSystem
  public readonly git: Git
  public readonly process: Process
  public readonly computerUse: ComputerUse
  public readonly codeInterpreter: CodeInterpreter
  /** Live physical members in rank order, including the head at index 0. */
  public readonly nodes: SandboxNodeCollection
  /** Derived physical node count. */
  public nodeCount = 1
  public topologyGeneration?: number
  // A sparse refresh can update metadata while retaining the previous members.
  private membershipGeneration?: number
  public degraded?: boolean

  public id!: string
  public name!: string
  public organizationId!: string
  public snapshot?: string
  public user!: string
  public env?: Record<string, string>
  public labels!: Record<string, string>
  public public!: boolean
  public target!: string
  public cpu!: number
  public gpu!: number
  public spot?: boolean
  public spotEvictedAt?: string
  public queueTimeout?: number | null
  public gpuType?: GpuType
  public memory!: number
  public disk!: number
  public state?: SandboxState
  public desiredState?: SandboxDesiredState
  public errorReason?: string
  public recoverable?: boolean
  public backupState?: SandboxBackupStateEnum
  public backupCreatedAt?: string
  public autoStopInterval?: number
  public autoPauseInterval?: number
  public autoArchiveInterval?: number
  public autoDeleteInterval?: number
  public autoDestroyAt?: string
  public queueTimedOutAt?: string
  public volumes?: Array<SandboxVolume>
  public buildInfo?: BuildInfo
  public createdAt?: string
  public updatedAt?: string
  public lastActivityAt?: string
  /** Whether the sandbox exposes KVM (/dev/kvm) to its guest. */
  public kvm?: boolean
  public networkBlockAll?: boolean
  public networkAllowList?: string
  public domainAllowList?: string
  public outboundProxyUrl?: string
  public otelEndpointOverride?: string
  public linkedSandboxId?: string
  public sandboxClass?: SandboxClass
  public warmPoolId?: string
  public daemonVersion?: string
  public toolboxProxyUrl: string

  private infoApi: InfoApi
  private serverApi: ServerApi
  private systemApi: SystemApi
  private readonly stateWaiters: Array<{
    targetStates: Set<SandboxState>
    errorStates: Set<SandboxState>
    resolve: (state: SandboxState) => void
    reject: (err: Error) => void
  }> = []
  private readonly stateWaiterErrorMessageFns = new WeakMap<
    (typeof this.stateWaiters)[number],
    (state: string) => string
  >()
  private signingKey: string | null = null
  private signingKeyFetchedAt = 0
  // Counts state events seen for this sandbox, so a wait can tell whether one raced its operation's response.
  private stateEventCount = 0
  // Waits on this sandbox, woken to read at once when the gateway rejects its subscription.
  private readonly subscriptionRejectedWakers = new Set<() => void>()

  /**
   * Creates a new Sandbox instance.
   *
   * Internal: obtain sandboxes via {@link Daytona.create}, {@link Daytona.get}, or
   * {@link Daytona.list} rather than constructing directly.
   *
   * @param {SandboxDto} sandboxDto - The API Sandbox instance
   * @param {SandboxApi} sandboxApi - API client for Sandbox operations
   * @param {InfoApi} infoApi - API client for info operations
   * @param {EventSubscriptionManager} subscriptionManager - Event subscription manager used while waiting for state changes
   */
  constructor(
    sandboxDto: SandboxDto | SandboxListItemDto,
    private readonly clientConfig: Configuration,
    private readonly axiosInstance: AxiosInstance,
    private readonly sandboxApi: SandboxApi,
    private readonly getAnalyticsApiUrl: () => Promise<string | undefined>,
    private readonly subscriptionManager: EventSubscriptionManager,
    private readonly requestTimeoutMs?: number,
  ) {
    this.nodes = createSandboxNodeCollection({
      add: (nodes, timeout) => this.addNodes(nodes, timeout),
      release: (count, timeout) => this.releaseNodes(count, timeout),
      replace: (rank, timeout) => this.replaceNode(rank, timeout),
    })
    this.axiosInstance?.interceptors?.request.use((config) => {
      ensureToolboxUrlAllowed(this.clientConfig)
      return config
    })
    this.processSandboxDto(sandboxDto)

    const getPreviewToken = async () => (await this.getPreviewLink(1)).token

    this.fs = new FileSystem(this.clientConfig, new FileSystemApi(this.clientConfig, '', this.axiosInstance))
    this.git = new Git(new GitApi(this.clientConfig, '', this.axiosInstance))
    const language = sandboxDto.labels?.[CODE_TOOLBOX_LANGUAGE_LABEL]
    this.process = new Process(
      this.clientConfig,
      new ProcessApi(this.clientConfig, '', this.axiosInstance),
      getPreviewToken,
      language,
      this.requestTimeoutMs,
    )
    this.codeInterpreter = new CodeInterpreter(
      this.clientConfig,
      new InterpreterApi(this.clientConfig, '', this.axiosInstance),
      getPreviewToken,
    )
    this.computerUse = new ComputerUse(new ComputerUseApi(this.clientConfig, '', this.axiosInstance))
    this.infoApi = new InfoApi(this.clientConfig, '', this.axiosInstance)
    this.serverApi = new ServerApi(this.clientConfig, '', this.axiosInstance)
    this.systemApi = new SystemApi(this.clientConfig, '', this.axiosInstance)

    this.processNodes(sandboxDto)
  }

  private validateNodeOperationTimeout(timeout: number): void {
    if (!Number.isFinite(timeout) || timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a finite non-negative number')
    }
  }

  private nodeOperationRequestOptions(timeout: number, deadline?: number) {
    let requestTimeout = this.requestTimeoutMs
    if (deadline !== undefined) {
      const remaining = deadline - Date.now()
      if (remaining <= 0) throw new DaytonaTimeoutError(`Node operation exceeded timeout of ${timeout} seconds`)
      requestTimeout =
        requestTimeout !== undefined && requestTimeout > 0 ? Math.min(requestTimeout, remaining) : remaining
    }
    return requestTimeout === undefined
      ? undefined
      : { timeout: requestTimeout === 0 ? 0 : Math.max(1, Math.floor(requestTimeout)) }
  }

  private currentTopologyGeneration(): number {
    if (this.membershipGeneration === undefined) {
      throw new DaytonaError('Sandbox does not expose a topology generation; elastic node operations are unavailable')
    }
    return this.membershipGeneration
  }

  private async waitForNodeOperation(
    operation: GangMembershipOperation,
    timeout: number,
    deadline?: number,
  ): Promise<GangMembershipOperation> {
    try {
      while (operation.status !== 'COMPLETED' && operation.status !== 'FAILED') {
        this.nodeOperationRequestOptions(timeout, deadline)
        const delay = deadline === undefined ? 1000 : Math.min(1000, Math.max(1, deadline - Date.now()))
        await new Promise((resolve) => setTimeout(resolve, delay))
        const response = await this.sandboxApi.getGangMembershipOperation(
          this.id,
          operation.id,
          undefined,
          this.nodeOperationRequestOptions(timeout, deadline),
        )
        operation = response.data
      }
    } catch (cause) {
      const error = cause instanceof Error ? cause : new DaytonaError(String(cause))
      throw Object.assign(error, { operationId: operation.id })
    }
    if (operation.status === 'FAILED') {
      const error = new DaytonaError(operation.errorReason ?? `Node ${operation.type.toLowerCase()} operation failed`)
      error.operationId = operation.id
      throw error
    }
    // A local refresh failure cannot change the terminal server outcome.
    try {
      const response = await this.sandboxApi.getSandbox(
        this.id,
        undefined,
        undefined,
        this.nodeOperationRequestOptions(timeout, deadline),
      )
      this.processSandboxDto(response.data)
    } catch {
      // The next refresh can recover the cached handles.
    }
    return operation
  }

  private async addNodes(nodes: ReadonlyArray<NodeResources>, timeout = 600): Promise<GangMembershipOperation> {
    this.validateNodeOperationTimeout(timeout)
    const deadline = timeout === 0 ? undefined : Date.now() + timeout * 1000
    const response = await this.sandboxApi.addSandboxNodes(
      this.id,
      {
        expectedGeneration: this.currentTopologyGeneration(),
        nodes: nodes.map((node) => ({ ...node })),
      },
      undefined,
      this.nodeOperationRequestOptions(timeout, deadline),
    )
    return this.waitForNodeOperation(response.data, timeout, deadline)
  }

  private async releaseNodes(count = 1, timeout = 600): Promise<GangMembershipOperation> {
    this.validateNodeOperationTimeout(timeout)
    const deadline = timeout === 0 ? undefined : Date.now() + timeout * 1000
    const response = await this.sandboxApi.removeSandboxNodes(
      this.id,
      { expectedGeneration: this.currentTopologyGeneration(), count },
      undefined,
      this.nodeOperationRequestOptions(timeout, deadline),
    )
    return this.waitForNodeOperation(response.data, timeout, deadline)
  }

  private async replaceNode(rank: number, timeout = 600): Promise<GangMembershipOperation> {
    this.validateNodeOperationTimeout(timeout)
    const deadline = timeout === 0 ? undefined : Date.now() + timeout * 1000
    const response = await this.sandboxApi.replaceSandboxNode(
      this.id,
      String(rank),
      { expectedGeneration: this.currentTopologyGeneration() },
      undefined,
      this.nodeOperationRequestOptions(timeout, deadline),
    )
    return this.waitForNodeOperation(response.data, timeout, deadline)
  }

  /**
   * Gets the user's home directory path for the logged in user inside the Sandbox.
   *
   * @returns {Promise<string | undefined>} The absolute path to the Sandbox user's home directory for the logged in user
   *
   * @example
   * const userHomeDir = await sandbox.getUserHomeDir();
   * console.log(`Sandbox user home: ${userHomeDir}`);
   */
  @WithInstrumentation()
  public async getUserHomeDir(): Promise<string | undefined> {
    const response = await this.infoApi.getUserHomeDir()
    return response.data.dir
  }

  /**
   * Gets the most recent resource usage sample directly from the sandbox daemon.
   *
   * Unlike {@link getMetrics}, which returns aggregated historical samples, this returns the
   * single current reading without going through the telemetry backend, so it is the reliable
   * call for the current CPU, memory and disk usage of a running sandbox.
   *
   * @returns The current resource usage sample for the sandbox.
   *
   * @example
   * const m = await sandbox.getMetricsLatest()
   * console.log(`CPU: ${m.cpuUsedPct}%, mem: ${m.memUsed}/${m.memTotal}`)
   */
  @WithInstrumentation()
  public async getMetricsLatest(): Promise<SandboxMetrics> {
    const response = await this.systemApi.getSystemMetrics()
    return sandboxMetricsFromSystemMetrics(response.data)
  }

  /**
   * Gets historical time-series resource usage metrics for the Sandbox.
   *
   * When the deployment runs a dedicated Analytics API, metrics are fetched from it directly;
   * otherwise they are fetched through the control-plane telemetry proxy. For the current usage of
   * a running Sandbox, use {@link getMetricsLatest}, which reads the live sample from the Sandbox
   * daemon and does not go through the Analytics API.
   *
   * @param {Date} [start] - Start of the time range. Defaults to the Sandbox creation time.
   * @param {Date} [end] - End of the time range. Defaults to the current time.
   * @returns Time-ordered usage samples over the requested range.
   * @throws {DaytonaNotFoundError} - `DaytonaNotFoundError` - If the Sandbox was not found, for example because it has been deleted. Retrying does not help.
   * @throws {DaytonaRateLimitError} - `DaytonaRateLimitError` - If the request was rate limited, for example its access check on a burst of first calls across many Sandboxes. Retry after the delay in the `retry-after` response header (`error.headers`).
   * @throws {DaytonaAuthenticationError} - `DaytonaAuthenticationError` - If the API key or token was not accepted.
   *
   * @example
   * const samples = await sandbox.getMetrics()
   * for (const s of samples) {
   *   console.log(`${s.timestamp.toISOString()} CPU: ${s.cpuUsedPct}% mem: ${s.memUsed}/${s.memTotal}`)
   * }
   */
  @WithInstrumentation()
  public async getMetrics(start?: Date, end?: Date): Promise<SandboxMetrics[]> {
    const to = end ?? new Date()
    const from = start ?? (this.createdAt ? new Date(this.createdAt) : to)

    const analyticsApiUrl = await this.getAnalyticsApiUrl()
    if (analyticsApiUrl) {
      if (!apiSuppliedUrlAllowed(analyticsApiUrl, apiUrlOf(this.sandboxApi))) {
        throw new DaytonaError(REFUSED_ANALYTICS_URL_MESSAGE)
      }
      const response = await this.buildAnalyticsTelemetryApi(
        analyticsApiUrl,
      ).organizationOrganizationIdSandboxSandboxIdTelemetryMetricsGet(
        this.organizationId,
        this.id,
        from.toISOString(),
        to.toISOString(),
        SANDBOX_METRIC_NAMES.join(','),
      )
      return pivotSandboxMetricPoints(response.data)
    }

    const response = await this.sandboxApi.getSandboxMetrics(this.id, from, to, undefined, SANDBOX_METRIC_NAMES)
    return pivotSandboxMetrics(response.data.series)
  }

  private buildAnalyticsTelemetryApi(analyticsApiUrl: string): AnalyticsTelemetryApi {
    const analyticsConfig = new AnalyticsConfiguration({
      basePath: analyticsApiUrl,
      apiKey: this.clientConfig.baseOptions?.headers?.Authorization,
    })
    return new AnalyticsTelemetryApi(analyticsConfig, undefined, Daytona.createAxiosInstance(this.requestTimeoutMs))
  }

  /**
   * @deprecated Use `getUserHomeDir` instead. This method will be removed in a future version.
   */
  @WithInstrumentation()
  public async getUserRootDir(): Promise<string | undefined> {
    return this.getUserHomeDir()
  }

  /**
   * Gets the working directory path inside the Sandbox.
   *
   * @returns {Promise<string | undefined>} The absolute path to the Sandbox working directory. Uses the WORKDIR specified
   * in the Dockerfile if present, or falling back to the user's home directory if not.
   *
   * @example
   * const workDir = await sandbox.getWorkDir();
   * console.log(`Sandbox working directory: ${workDir}`);
   */
  @WithInstrumentation()
  public async getWorkDir(): Promise<string | undefined> {
    const response = await this.infoApi.getWorkDir()
    return response.data.dir
  }

  /**
   * Creates a new Language Server Protocol (LSP) server instance.
   *
   * The LSP server provides language-specific features like code completion,
   * diagnostics, and more.
   *
   * @param {LspLanguageId} languageId - The language server type (e.g., "typescript")
   * @param {string} pathToProject - Path to the project root directory. Relative paths are resolved based on the sandbox working directory.
   * @returns {LspServer} A new LSP server instance configured for the specified language
   *
   * @example
   * const lsp = await sandbox.createLspServer('typescript', 'workspace/project');
   */
  @WithInstrumentation()
  public async createLspServer(languageId: LspLanguageId | string, pathToProject: string): Promise<LspServer> {
    return new LspServer(
      languageId as LspLanguageId,
      pathToProject,
      new LspApi(this.clientConfig, '', this.axiosInstance),
    )
  }

  /**
   * Sets labels for the Sandbox.
   *
   * Labels are key-value pairs that can be used to organize and identify Sandboxes.
   *
   * @param {Record<string, string>} labels - Dictionary of key-value pairs representing Sandbox labels
   * @returns {Promise<void>}
   *
   * @example
   * // Set sandbox labels
   * await sandbox.setLabels({
   *   project: 'my-project',
   *   environment: 'development',
   *   team: 'backend'
   * });
   */
  @WithInstrumentation()
  public async setLabels(labels: Record<string, string>): Promise<Record<string, string>> {
    this.labels = (await this.sandboxApi.replaceLabels(this.id, { labels })).data.labels
    return this.labels
  }

  /**
   * Start the Sandbox.
   *
   * This method starts the Sandbox and waits for it to be ready.
   * Resuming a Windows or Linux VM Sandbox can take minutes, longer than the
   * default 60-second timeout. Pass a longer timeout for VM Sandboxes.
   *
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If Sandbox fails to start or times out
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox');
   * await sandbox.start(300);  // VM Sandboxes can take minutes to resume
   * console.log('Sandbox started successfully');
   */
  @WithInstrumentation()
  public async start(timeout = 60): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    const startTime = Date.now()
    const response = await this.sandboxApi.startSandbox(this.id, undefined, { timeout: timeout * 1000 })
    this.processSandboxDto(response.data)
    const timeElapsed = Date.now() - startTime
    await this.waitUntilStarted(timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout)
  }

  /**
   * Recover the Sandbox from a recoverable error and wait for it to be ready.
   *
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If Sandbox fails to recover or times out
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id');
   * await sandbox.recover();
   * console.log('Sandbox recovered successfully');
   */
  public async recover(timeout = 60): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    const startTime = Date.now()
    const response = await this.sandboxApi.recoverSandbox(this.id, undefined, undefined, { timeout: timeout * 1000 })
    this.processSandboxDto(response.data)
    const timeElapsed = Date.now() - startTime
    await this.waitUntilStarted(timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout)
  }

  /**
   * Stops the Sandbox.
   *
   * This method stops the Sandbox and waits for it to be fully stopped.
   * For a multi-node GPU Sandbox, this irreversibly destroys the complete
   * gang and all ephemeral local data; it cannot be started again.
   *
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @param {boolean} [force] - If true, uses SIGKILL instead of SIGTERM. Defaults to false.
   * @returns {Promise<void>}
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox-id');
   * await sandbox.stop();
   * console.log('Sandbox stopped successfully');
   */
  @WithInstrumentation()
  public async stop(timeout = 60, force = false): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }
    const startTime = Date.now()
    const prepared = this.prepareStateWait()
    try {
      const response = await this.sandboxApi.stopSandbox(this.id, undefined, force, { timeout: timeout * 1000 })
      if (isSandboxDto(response.data)) {
        this.processSandboxDto(response.data)
        prepared.hasFreshState = true
      } else {
        prepared.hasFreshState = await this.refreshDataSafe()
      }
      const timeElapsed = Date.now() - startTime
      await this.waitForStopped(timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout, prepared)
    } finally {
      this.releasePreparedStateWait(prepared)
    }
  }

  /**
   * Forks the Sandbox, creating a new Sandbox with an identical filesystem.
   *
   * The forked Sandbox is a copy-on-write clone of the original. It starts
   * with the same disk contents but operates independently from that point on.
   *
   * @param {ForkSandboxParams} [params] - Fork parameters
   * @param {string} [params.name] - Optional name for the forked Sandbox. If not provided, a unique name will be generated.
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @returns {Promise<Sandbox>} The forked Sandbox.
   * @throws {DaytonaInvalidArgumentError} - If timeout is a negative number
   * @throws {DaytonaError} - If the fork operation fails or times out
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox');
   * const forked = await sandbox.fork({ name: 'my-fork' });
   * console.log(`Forked sandbox: ${forked.id}`);
   */
  @WithInstrumentation()
  public async fork(params?: ForkSandboxParams, timeout = 60): Promise<Sandbox> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    const startTime = Date.now()
    const response = await this.sandboxApi.forkSandbox(this.id, { name: params?.name }, undefined, {
      timeout: timeout * 1000,
    })
    const sandboxDto = response.data

    const sandboxWithProxyUrl = sandboxDto.toolboxProxyUrl
      ? sandboxDto
      : {
          ...sandboxDto,
          toolboxProxyUrl: (await this.sandboxApi.getToolboxProxyUrl(sandboxDto.id)).data.url,
        }

    const forkedSandbox = new Sandbox(
      sandboxWithProxyUrl,
      structuredClone(this.clientConfig),
      Daytona.createAxiosInstance(this.requestTimeoutMs),
      this.sandboxApi,
      this.getAnalyticsApiUrl,
      this.subscriptionManager,
      this.requestTimeoutMs,
    )

    // The fork's id is only known from the response, so subscribe right after it. The fork endpoint
    // returns before the new sandbox starts, so the transition still arrives as an event.
    let prepared: PreparedStateWait | undefined
    if (forkedSandbox.state !== SandboxState.STARTED) {
      prepared = forkedSandbox.prepareStateWait()
      // Fetching a missing proxy URL (older servers) widens the gap before the subscription; read first then.
      prepared.hasFreshState = isSandboxDto(sandboxDto) && !!sandboxDto.toolboxProxyUrl
    }
    try {
      const timeElapsed = Date.now() - startTime
      const remainingTimeout = timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout
      await forkedSandbox.waitForStarted(remainingTimeout, prepared)
    } finally {
      forkedSandbox.releasePreparedStateWait(prepared)
    }
    return forkedSandbox
  }

  /**
   * @deprecated Use `fork` instead. This method will be removed in a future version.
   * @see {@link Sandbox.fork}
   */
  public async _experimental_fork(params?: ForkSandboxParams, timeout = 60): Promise<Sandbox> {
    return this.fork(params, timeout)
  }

  /**
   * Creates a snapshot from the current state of the Sandbox.
   *
   * The snapshot captures the Sandbox's filesystem and can be used to create new
   * Sandboxes. With `includeMemory`, it also captures the Sandbox's memory.
   * The Sandbox temporarily enters the 'snapshotting' state and returns to
   * its previous state when complete.
   *
   * Memory snapshots require a running Windows or Linux VM Sandbox without a GPU.
   * Container Sandboxes do not support memory snapshots. For a filesystem-only
   * snapshot (the default), a VM Sandbox generally has to be stopped first.
   *
   * @param {string} name - Name for the new snapshot
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @param {boolean} [includeMemory] - Whether to also capture the Sandbox's memory. Defaults to false.
   * @returns {Promise<void>}
   * @throws {DaytonaInvalidArgumentError} - If timeout is a negative number
   * @throws {DaytonaError} - If the snapshot operation fails or times out
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox');
   * await sandbox.createSnapshot('my-snapshot');
   * console.log('Snapshot created successfully');
   *
   * @example
   * // Running VM Sandbox, with memory
   * await sandbox.createSnapshot('my-memory-snapshot', 300, true);
   */
  @WithInstrumentation()
  public async createSnapshot(name: string, timeout = 60, includeMemory = false): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    const startTime = Date.now()
    const req: CreateSandboxSnapshot = { name, includeMemory }
    const response = await this.sandboxApi.createSandboxSnapshot(this.id, req, undefined, {
      timeout: timeout * 1000,
    })

    this.processSandboxDto(response.data)

    const timeElapsed = Date.now() - startTime
    const remainingTimeout = timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout
    await this.waitForSnapshotComplete(remainingTimeout)
  }

  /**
   * @param {string} name - Name for the new snapshot
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @deprecated Use `createSnapshot` instead. This method will be removed in a future version.
   * @see {@link Sandbox.createSnapshot}
   */
  public async _experimental_createSnapshot(name: string, timeout = 60): Promise<void> {
    return this.createSnapshot(name, timeout)
  }

  private async waitForSnapshotComplete(timeout: number) {
    const errorStates = [SandboxState.ERROR, SandboxState.BUILD_FAILED]
    const excludeStates = new Set<string>([SandboxState.SNAPSHOTTING, ...errorStates])
    const targetStates = Object.values(SandboxState).filter((s) => !excludeStates.has(s))

    return this.waitForState(
      targetStates,
      errorStates,
      timeout,
      'Sandbox snapshot did not complete within the timeout period',
      (state) => `Sandbox ${this.id} snapshot failed with state: ${state}, error reason: ${this.errorReason}`,
    )
  }

  /**
   * Pauses the Sandbox, freezing all running processes.
   *
   * The Sandbox will enter a 'pausing' state and transition to 'paused' when
   * complete. While paused, the Sandbox retains its state in memory but does
   * not consume CPU cycles.
   *
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @returns {Promise<void>}
   * @throws {DaytonaInvalidArgumentError} - If timeout is a negative number
   * @throws {DaytonaError} - If the pause operation fails or times out
   *
   * @example
   * const sandbox = await daytona.get('my-sandbox');
   * await sandbox.pause();
   * console.log('Sandbox paused successfully');
   */
  @WithInstrumentation()
  public async pause(timeout = 60): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    const startTime = Date.now()
    const prepared = this.prepareStateWait()
    try {
      const response = await this.sandboxApi.pauseSandbox(this.id, undefined, {
        timeout: timeout * 1000,
      })

      if (isSandboxDto(response.data)) {
        this.processSandboxDto(response.data)
      } else {
        await this.refreshData()
      }
      prepared.hasFreshState = true

      const timeElapsed = Date.now() - startTime
      const remainingTimeout = timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout
      // Main's contract: pause completes when the sandbox has *left* PAUSING
      // (paused, stopped, archived, ...), not only on exactly PAUSED.
      const errorStates = [SandboxState.ERROR, SandboxState.BUILD_FAILED]
      const excludeStates = new Set<string>([SandboxState.PAUSING, ...errorStates])
      const targetStates = Object.values(SandboxState).filter((s) => !excludeStates.has(s))
      await this.waitForState(
        targetStates,
        errorStates,
        remainingTimeout,
        'Sandbox failed to become paused within the timeout period',
        (state) => `Sandbox ${this.id} pause failed with state: ${state}, error reason: ${this.errorReason}`,
        false,
        prepared,
      )
    } finally {
      this.releasePreparedStateWait(prepared)
    }
  }

  /**
   * Requests deletion of the Sandbox and returns without waiting for it to be destroyed, unless `wait` is true.
   *
   * By default this returns as soon as the deletion request is accepted, so the Sandbox can still be
   * returned by `get()` and `list()` for a short time. Pass `wait = true` to block until the Sandbox
   * reaches the 'destroyed' state.
   *
   * @param {number} [timeout] - Timeout in seconds for the request — and, when
   *                            `wait` is true, for reaching 'destroyed'. 0 means no timeout.
   *                            Defaults to 60-second timeout.
   * @param {boolean} [wait] - If true, wait until the Sandbox is destroyed. Defaults to false.
   * @returns {Promise<void>}
   *
   * @example
   * const daytona = new Daytona()
   * const sandbox = await daytona.create()
   * // ... use sandbox ...
   * await sandbox.delete() // Returns once the deletion request is accepted
   * // Or, to return once the Sandbox is destroyed:
   * // await sandbox.delete(60, true)
   */
  @WithInstrumentation()
  public async delete(timeout = 60, wait = false): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    const startTime = Date.now()
    const prepared = wait ? this.prepareStateWait() : undefined
    try {
      const response = await this.sandboxApi.deleteSandbox(this.id, undefined, { timeout: timeout * 1000 })
      if (response.data) {
        this.processSandboxDto(response.data)
      }
      if (prepared) {
        prepared.hasFreshState = isSandboxDto(response.data)
      }

      if (wait && this.state !== SandboxState.DESTROYED) {
        const timeElapsed = Date.now() - startTime
        await this.waitForState(
          [SandboxState.DESTROYED],
          [SandboxState.ERROR, SandboxState.BUILD_FAILED],
          timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout,
          'Sandbox failed to be destroyed within the timeout period',
          (state) => `Sandbox ${this.id} failed to delete with state: ${state}, error reason: ${this.errorReason}`,
          true,
          prepared,
        )
      }
    } finally {
      this.releasePreparedStateWait(prepared)
    }
  }

  /**
   * Waits for the Sandbox to reach the 'started' state.
   *
   * This method polls the Sandbox status until it reaches the 'started' state
   * or encounters an error.
   *
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                               Defaults to 60 seconds.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If the sandbox ends up in an error state or fails to start within the timeout period.
   */
  public async waitUntilStarted(timeout = 60) {
    return this.waitForStarted(timeout)
  }

  // Records under the public wait's span and metric names, so operations that wait keep the same telemetry.
  @WithInstrumentation({ name: 'Sandbox.waitUntilStarted', labels: { method: 'waitUntilStarted' } })
  private async waitForStarted(timeout: number, prepared?: PreparedStateWait): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    if (this.state === SandboxState.STARTED) {
      return
    }

    const destroyedLifecycleError = this.getDestroyedLifecycleError(new Set([SandboxState.STARTED]))
    if (destroyedLifecycleError) {
      throw destroyedLifecycleError
    }

    return this.waitForState(
      [SandboxState.STARTED],
      [SandboxState.ERROR, SandboxState.BUILD_FAILED],
      timeout,
      'Sandbox failed to become ready within the timeout period',
      (state) => `Sandbox ${this.id} failed to start with status: ${state}, error reason: ${this.errorReason}`,
      false,
      prepared,
    )
  }

  /**
   * Wait for Sandbox to reach 'stopped' state.
   *
   * This method polls the Sandbox status until it reaches the 'stopped' state
   * or encounters an error.
   *
   * @param {number} [timeout] - Maximum time to wait in seconds. 0 means no timeout.
   *                               Defaults to 60 seconds.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If the sandbox fails to stop within the timeout period.
   */
  public async waitUntilStopped(timeout = 60) {
    return this.waitForStopped(timeout)
  }

  // Records under the public wait's span and metric names, so operations that wait keep the same telemetry.
  @WithInstrumentation({ name: 'Sandbox.waitUntilStopped', labels: { method: 'waitUntilStopped' } })
  private async waitForStopped(timeout: number, prepared?: PreparedStateWait): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    // Treat destroyed as stopped to cover ephemeral sandboxes that are automatically deleted after stopping
    if (this.state === SandboxState.STOPPED || this.state === SandboxState.DESTROYED) {
      return
    }

    return this.waitForState(
      [SandboxState.STOPPED, SandboxState.DESTROYED],
      [SandboxState.ERROR, SandboxState.BUILD_FAILED],
      timeout,
      'Sandbox failed to become stopped within the timeout period',
      (state) => `Sandbox failed to stop with status: ${state}, error reason: ${this.errorReason}`,
      true,
      prepared,
    )
  }

  /**
   * Refreshes the Sandbox data from the API.
   *
   * @returns {Promise<void>}
   *
   * @example
   * await sandbox.refreshData();
   * console.log(`Sandbox ${sandbox.id}:`);
   * console.log(`State: ${sandbox.state}`);
   * console.log(`Resources: ${sandbox.cpu} CPU, ${sandbox.memory} GiB RAM`);
   */
  @WithInstrumentation()
  public async refreshData(): Promise<void> {
    const response = await this.sandboxApi.getSandbox(this.id)
    this.processSandboxDto(response.data)
  }

  /**
   * Refreshes the sandbox activity to reset the timer for automated lifecycle management actions.
   *
   * This method updates the sandbox's last activity timestamp without changing its state.
   * It is useful for keeping long-running sessions alive while there is still user activity.
   *
   * @returns {Promise<void>}
   *
   * @example
   * // Keep sandbox activity alive
   * await sandbox.refreshActivity();
   */
  public async refreshActivity(): Promise<void> {
    await this.sandboxApi.updateLastActivity(this.id)
  }

  /**
   * Set the auto-stop interval for the Sandbox.
   *
   * The Sandbox will automatically stop after being idle (no new events) for the specified interval.
   * Events include any state changes or interactions with the Sandbox through the sdk.
   * Interactions using Sandbox Previews are not included.
   *
   * @param {number} interval - Number of minutes of inactivity before auto-stopping.
   *                           Set to 0 to disable auto-stop. Default is 15 minutes.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If interval is not a non-negative integer
   *
   * @example
   * // Auto-stop after 1 hour
   * await sandbox.setAutostopInterval(60);
   * // Or disable auto-stop
   * await sandbox.setAutostopInterval(0);
   */
  @WithInstrumentation()
  public async setAutostopInterval(interval: number): Promise<void> {
    if (!Number.isInteger(interval) || interval < 0) {
      throw new DaytonaInvalidArgumentError('autoStopInterval must be a non-negative integer')
    }

    await this.sandboxApi.setAutostopInterval(this.id, interval)
    this.autoStopInterval = interval
  }

  /**
   * Sets whether the Sandbox's preview URLs are publicly accessible.
   *
   * When public, preview URLs (see `getPreviewLink`) can be opened without a preview token or API key.
   * When private, every preview request must authenticate.
   *
   * @param {boolean} isPublic - `true` to make preview URLs public, `false` to make them private.
   * @returns {Promise<void>}
   *
   * @example
   * await sandbox.setPublic(true);
   * const preview = await sandbox.getPreviewLink(3000);
   * // preview.url can now be opened without credentials
   */
  @WithInstrumentation()
  public async setPublic(isPublic: boolean): Promise<void> {
    await this.sandboxApi.updatePublicStatus(this.id, isPublic)
    this.public = isPublic
  }

  /**
   * Set the auto-pause interval for the Sandbox.
   *
   * The Sandbox will automatically pause after being idle (no new events) for the specified interval.
   * Events include any state changes or interactions with the Sandbox through the sdk.
   * Interactions using Sandbox Previews are not included.
   *
   * Only supported for sandbox classes that support pausing. At most one of the auto-stop
   * and auto-pause intervals may be non-zero, so disable auto-stop first by setting its
   * interval to 0.
   *
   * @param {number} interval - Number of minutes of inactivity before auto-pausing.
   *                           Set to 0 to disable auto-pause. For pause-supporting sandbox
   *                           classes, creation defaults to 60 minutes when neither interval is provided.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If interval is not a non-negative integer
   *
   * @example
   * // Auto-pause after 1 hour
   * await sandbox.setAutoPauseInterval(60);
   * // Or disable auto-pause
   * await sandbox.setAutoPauseInterval(0);
   */
  @WithInstrumentation()
  public async setAutoPauseInterval(interval: number): Promise<void> {
    if (!Number.isInteger(interval) || interval < 0) {
      throw new DaytonaInvalidArgumentError('autoPauseInterval must be a non-negative integer')
    }

    await this.sandboxApi.setAutoPauseInterval(this.id, interval)
    this.autoPauseInterval = interval
  }

  /**
   * Set the TTL (maximum time to live) for the Sandbox.
   *
   * The Sandbox will be destroyed once the TTL elapses, counted as wall-clock time regardless of the
   * Sandbox state - even if it is stopped, paused, or archived. Calling this method re-anchors the
   * deadline from the current time. On a multi-node head, expiry destroys every member and all
   * ephemeral local data. Call `refreshData()` afterwards to read the updated `autoDestroyAt`.
   *
   * @param {number} ttlMinutes - Number of minutes from now after which the Sandbox will be destroyed.
   *                           Set to 0 to disable the TTL.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If ttlMinutes is not a non-negative integer
   *
   * @example
   * // Destroy the Sandbox 1 hour from now
   * await sandbox.setTtl(60);
   * // Or disable the TTL
   * await sandbox.setTtl(0);
   */
  @WithInstrumentation()
  public async setTtl(ttlMinutes: number): Promise<void> {
    if (!Number.isInteger(ttlMinutes) || ttlMinutes < 0) {
      throw new DaytonaInvalidArgumentError('ttlMinutes must be a non-negative integer')
    }

    await this.sandboxApi.setTtl(this.id, ttlMinutes)
  }

  /**
   * Set the auto-archive interval for the Sandbox.
   *
   * The Sandbox will automatically archive after being continuously stopped for the specified interval.
   *
   * @param {number} interval - Number of minutes after which a continuously stopped Sandbox will be auto-archived.
   *                           Set to 0 for the maximum interval. Default is 7 days.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - `DaytonaError` - If interval is not a non-negative integer
   *
   * @example
   * // Auto-archive after 1 hour
   * await sandbox.setAutoArchiveInterval(60);
   * // Or use the maximum interval
   * await sandbox.setAutoArchiveInterval(0);
   */
  @WithInstrumentation()
  public async setAutoArchiveInterval(interval: number): Promise<void> {
    if (!Number.isInteger(interval) || interval < 0) {
      throw new DaytonaInvalidArgumentError('autoArchiveInterval must be a non-negative integer')
    }
    await this.sandboxApi.setAutoArchiveInterval(this.id, interval)
    this.autoArchiveInterval = interval
  }

  /**
   * Set the auto-delete interval for the Sandbox.
   *
   * The Sandbox will automatically delete after being continuously stopped for the specified interval.
   *
   * @param {number} interval - Number of minutes after which a continuously stopped Sandbox will be auto-deleted.
   *                           Set to negative value to disable auto-delete. Set to 0 to delete immediately upon stopping.
   *                           By default, auto-delete is disabled.
   * @returns {Promise<void>}
   *
   * @example
   * // Auto-delete after 1 hour
   * await sandbox.setAutoDeleteInterval(60);
   * // Or delete immediately upon stopping
   * await sandbox.setAutoDeleteInterval(0);
   * // Or disable auto-delete
   * await sandbox.setAutoDeleteInterval(-1);
   */
  @WithInstrumentation()
  public async setAutoDeleteInterval(interval: number): Promise<void> {
    await this.sandboxApi.setAutoDeleteInterval(this.id, interval)
    this.autoDeleteInterval = interval
  }

  /**
   * Updates outbound network policy for this sandbox on the runner (for example block all traffic,
   * restore general internet access, or apply a CIDR allow list) without stopping the sandbox, and/or replaces or
   * removes its outbound proxy URL.
   *
   * For `networkBlockAll` / `networkAllowList` / `domainAllowList` this maps to the same mechanism as creating a
   * sandbox with them: the runner applies iptables rules to the sandbox container.
   *
   * @param {UpdateSandboxNetworkSettings} settings - At least one of `networkBlockAll`, `networkAllowList`,
   *   `domainAllowList` or `outboundProxyUrl` must be set.
   *   Set `networkBlockAll` to `false` to restore outbound access after a block (and clear a stored allow list).
   *   Set `outboundProxyUrl` to a new URL to replace the proxy of a sandbox created with one, for example to rotate
   *   its credentials, or to an empty string to remove it (the sandbox then egresses directly). Removal is permanent
   *   for the sandbox, so to switch proxies pass the new URL instead. A proxy cannot be added to a sandbox created
   *   without one. On supported runners a running sandbox switches without a restart; otherwise, and for a stopped
   *   or archived sandbox, the new URL is used from the next start. It can be combined with the other settings; such
   *   a call is not atomic: if it fails, the other settings may or may not have been applied. Retrying the same call
   *   is safe.
   *   A blank (whitespace-only) value is refused. While the runner applies the new URL, other changes to the sandbox
   *   may be refused with a conflict (409); retry them.
   *
   * @example
   * // Pause internet (outbound blocked)
   * await sandbox.updateNetworkSettings({ networkBlockAll: true });
   * // Resume internet
   * await sandbox.updateNetworkSettings({ networkBlockAll: false });
   * // Allow only specific domains
   * await sandbox.updateNetworkSettings({ domainAllowList: 'example.com,*.daytona.io' });
   * // Rotate the proxy credentials
   * await sandbox.updateNetworkSettings({ outboundProxyUrl: 'http://user:new-pass@proxy.example.com:3128' });
   */
  @WithInstrumentation()
  public async updateNetworkSettings(settings: UpdateSandboxNetworkSettings): Promise<void> {
    if (
      settings.networkBlockAll === undefined &&
      settings.networkAllowList === undefined &&
      settings.domainAllowList === undefined &&
      settings.outboundProxyUrl === undefined
    ) {
      throw new DaytonaInvalidArgumentError(
        'At least one of networkBlockAll, networkAllowList, domainAllowList or outboundProxyUrl must be set',
      )
    }
    const response = await this.sandboxApi.updateNetworkSettings(this.id, settings)
    this.processSandboxDto(response.data)
  }

  /**
   * Replaces the set of vault secrets mounted in the Sandbox.
   *
   * Each key is an environment variable name and each value is the name of an existing
   * organization Secret to mount under that name. The provided map replaces the previously
   * mounted set — pass an empty object to detach all secrets.
   *
   * The Sandbox receives placeholders, substituted only in HTTPS request headers to allowed
   * hosts. Secrets created with omitted or empty `hosts` permit any HTTPS destination. Set a
   * narrow list of exact provider hostnames for every Secret. See {@link Secret} for supported
   * transports and host restrictions. Provision Secrets from a trusted host or the dashboard
   * before mounting their names.
   *
   * Live environment updates are best-effort. If the runner cannot apply an update, restart
   * the Sandbox to apply the persisted changes.
   * Newly attached env vars only become visible to processes spawned after the update;
   * already-running processes keep their environment. A Sandbox created without any secrets
   * must be restarted for newly attached secrets to work.
   *
   * @param {Record<string, string>} secrets - Map of environment variable name to the name of an
   *   existing organization Secret. Every referenced Secret name must already exist in the organization.
   * @returns {Promise<void>}
   *
   * @example
   * // Mount existing Secrets for HTTPS-header authentication
   * await sandbox.updateSecrets({
   *   ANTHROPIC_API_KEY: 'anthropic-prod',
   *   OPENAI_API_KEY: 'openai-prod',
   * });
   * // Detach all secrets
   * await sandbox.updateSecrets({});
   */
  @WithInstrumentation()
  public async updateSecrets(secrets: Record<string, string>): Promise<void> {
    const response = await this.sandboxApi.updateSandboxSecrets(this.id, {
      secrets: Object.entries(secrets).map(([envVar, secretName]) => ({ [envVar]: secretName })),
    })
    this.processSandboxDto(response.data)
  }

  /**
   * Updates the Sandbox daemon's process environment.
   *
   * Variables in `env` are set (added or overwritten) and variables listed in `options.unset`
   * are removed. Newly spawned processes, sessions and PTYs inherit the change; already-running
   * processes keep their environment.
   *
   * @param {Record<string, string>} env - Map of environment variable names to values to set.
   * @param {object} [options] - Optional settings.
   * @param {string[]} [options.unset] - Names of environment variables to remove before `env` is applied.
   * @returns {Promise<void>}
   *
   * @example
   * // Set a variable and remove another
   * await sandbox.updateEnv({ NODE_ENV: 'production' }, { unset: ['DEBUG'] });
   */
  @WithInstrumentation()
  public async updateEnv(env: Record<string, string>, options?: { unset?: string[] }): Promise<void> {
    await this.serverApi.updateEnv({
      set: env,
      unset: options?.unset,
    })
  }

  /**
   * Retrieves the preview link for the sandbox at the specified port. If the port is closed,
   * it will be opened automatically. For private sandboxes, a token is included to grant access
   * to the URL.
   *
   * For a private sandbox, requests to `url` must authenticate, otherwise they are answered with
   * `401 Unauthorized`. Send the returned `token` in the `X-Daytona-Preview-Token` header, or send
   * your Daytona API key as `Authorization: Bearer <api key>`. To get a URL that works without extra
   * headers (for example to open it in a browser or share it), use `getSignedPreviewUrl` instead.
   * Public sandboxes need no credentials.
   *
   * @param {number} port - The port to open the preview link on.
   * @returns {PortPreviewUrl} The response object for the preview link, which includes the `url`
   * and the `token` (to access private sandboxes).
   *
   * @example
   * const previewLink = await sandbox.getPreviewLink(3000);
   * console.log(`Preview URL: ${previewLink.url}`);
   * console.log(`Token: ${previewLink.token}`);
   *
   * // Fetch the private preview from outside the sandbox
   * const response = await fetch(previewLink.url, {
   *   headers: { 'X-Daytona-Preview-Token': previewLink.token },
   * });
   */
  @WithInstrumentation()
  public async getPreviewLink(port: number): Promise<PortPreviewUrl> {
    return (await this.sandboxApi.getPortPreviewUrl(this.id, port)).data
  }

  /**
   * Creates a pre-signed URL for downloading a file from the Sandbox.
   *
   * The URL works with any HTTP client without auth headers and stays valid across
   * sandbox restarts (downloads succeed only while the sandbox is running). The signing
   * key is cached locally for up to 15 seconds; if the key was rotated from another
   * client, URLs may be rejected until the cache refreshes.
   *
   * @example
   * ```typescript
   * const url = await sandbox.downloadUrl('/home/user/report.pdf')
   * // curl "$url" -o report.pdf
   * ```
   *
   * @param path - Path to the file in the Sandbox.
   * @param ttlSeconds - How long the URL stays valid, in seconds. Defaults to 3600. Zero or negative means the URL never expires.
   * @returns Pre-signed download URL.
   */
  @WithInstrumentation()
  public async downloadUrl(path: string, ttlSeconds?: number): Promise<string> {
    if (this.toolboxProxyUrl && !apiSuppliedUrlAllowed(this.toolboxProxyUrl, apiUrlOf(this.sandboxApi))) {
      throw new DaytonaError(REFUSED_TOOLBOX_URL_MESSAGE)
    }
    return buildSignedFileUrl(
      this.toolboxProxyUrl,
      this.id,
      '/files/download',
      'GET',
      path,
      await this.ensureSigningKey(),
      ttlSeconds,
    )
  }

  /**
   * Creates a pre-signed URL for uploading a file to the Sandbox.
   *
   * Send a POST request with the file as multipart/form-data. The URL works with any
   * HTTP client without auth headers. The signing key is cached locally for up to
   * 15 seconds; if the key was rotated from another client, URLs may be rejected
   * until the cache refreshes.
   *
   * @example
   * ```typescript
   * const url = await sandbox.uploadUrl('/home/user/data.bin')
   * // curl -X POST -F "file=@local.bin" "$url"
   * ```
   *
   * @param path - Destination path for the uploaded file in the Sandbox.
   * @param ttlSeconds - How long the URL stays valid, in seconds. Defaults to 3600. Zero or negative means the URL never expires.
   * @returns Pre-signed upload URL.
   */
  @WithInstrumentation()
  public async uploadUrl(path: string, ttlSeconds?: number): Promise<string> {
    if (this.toolboxProxyUrl && !apiSuppliedUrlAllowed(this.toolboxProxyUrl, apiUrlOf(this.sandboxApi))) {
      throw new DaytonaError(REFUSED_TOOLBOX_URL_MESSAGE)
    }
    return buildSignedFileUrl(
      this.toolboxProxyUrl,
      this.id,
      '/files/upload-v2',
      'POST',
      path,
      await this.ensureSigningKey(),
      ttlSeconds,
    )
  }

  /**
   * Rotates the sandbox signing key, invalidating all previously signed URLs.
   */
  @WithInstrumentation()
  public async rotateSigningKey(): Promise<void> {
    const signingKey = (await this.sandboxApi.rotateSigningKey(this.id)).data
    this.signingKey = signingKey
    this.signingKeyFetchedAt = Date.now() / 1000
  }

  /**
   * Retrieves a signed preview url for the sandbox at the specified port.
   *
   * The access token is embedded in the returned URL, so it can be used without any headers, for
   * example in a browser or by another service. The URL stops working when it expires (after 60
   * seconds unless `expiresInSeconds` is set) or when it is expired with `expireSignedPreviewUrl`.
   *
   * @param {number} port - The port to open the preview link on.
   * @param {number} [expiresInSeconds] - The number of seconds the signed preview url will be valid for. Defaults to 60 seconds;
   * set a longer value for links that need to stay usable, e.g. `3600` for one hour.
   * @returns {Promise<SignedPortPreviewUrl>} The response object for the signed preview url.
   *
   * @example
   * const signed = await sandbox.getSignedPreviewUrl(3000, 3600);
   * console.log(`Preview URL (valid for one hour): ${signed.url}`);
   */
  public async getSignedPreviewUrl(port: number, expiresInSeconds?: number): Promise<SignedPortPreviewUrl> {
    return (await this.sandboxApi.getSignedPortPreviewUrl(this.id, port, undefined, expiresInSeconds)).data
  }

  /**
   * Expires a signed preview url for the sandbox at the specified port.
   *
   * @param {number} port - The port to expire the signed preview url on.
   * @param {string} token - The token to expire the signed preview url on.
   * @returns {Promise<void>}
   */
  public async expireSignedPreviewUrl(port: number, token: string): Promise<void> {
    await this.sandboxApi.expireSignedPortPreviewUrl(this.id, port, token)
  }

  /**
   * Archives the sandbox, making it inactive and preserving its state. When sandboxes are archived, the entire filesystem
   * state is moved to cost-effective object storage, making it possible to keep sandboxes available for an extended period.
   * The tradeoff between archived and stopped states is that starting an archived sandbox takes more time, depending on its size.
   * Sandbox must be stopped before archiving.
   */
  @WithInstrumentation()
  public async archive(): Promise<void> {
    const response = await this.sandboxApi.archiveSandbox(this.id)
    if (isSandboxDto(response.data)) {
      this.processSandboxDto(response.data)
    } else {
      await this.refreshData()
    }
  }

  /**
   * Resizes the Sandbox resources.
   *
   * Changes the CPU, memory, or disk allocation. Hot resize (on a running Sandbox) accepts
   * only CPU and memory increases. Disk resize requires a stopped Sandbox; disk can only
   * grow. GPU is not resizable — to change GPU, create a new Sandbox.
   *
   * @param resources - New resource configuration (cpu, memory, disk only). Only specified fields are updated.
   * @param [timeout=60] - Timeout in seconds for the resize operation. 0 means no timeout.
   * @throws {DaytonaError} If hot-resize constraints are violated, disk resize is attempted on
   *   a running Sandbox, disk decrease is attempted, no fields are provided, or the operation times out.
   *
   * @example
   * await sandbox.resize({ cpu: 4, memory: 8 })
   *
   * @example
   * await sandbox.stop()
   * await sandbox.resize({ cpu: 2, memory: 4, disk: 30 })
   */
  @WithInstrumentation()
  public async resize(resources: Pick<Resources, 'cpu' | 'memory' | 'disk'>, timeout = 60): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }
    if ('gpu' in resources || 'gpuType' in resources) {
      throw new DaytonaInvalidArgumentError(
        'Resize does not support changes to gpu or gpuType — to change GPU, create a new Sandbox',
      )
    }

    const startTime = Date.now()
    const resizeRequest: ResizeSandbox = {
      cpu: resources.cpu,
      memory: resources.memory,
      disk: resources.disk,
    }
    const prepared = this.prepareStateWait()
    try {
      const response = await this.sandboxApi.resizeSandbox(this.id, resizeRequest, this.organizationId, {
        timeout: timeout * 1000,
      })
      if (isSandboxDto(response.data)) {
        this.processSandboxDto(response.data)
      } else {
        await this.refreshData()
      }
      prepared.hasFreshState = true
      const timeElapsed = Date.now() - startTime
      await this.waitForResize(timeout ? Math.max(0.001, timeout - timeElapsed / 1000) : timeout, prepared)
    } finally {
      this.releasePreparedStateWait(prepared)
    }
  }

  /**
   * Waits for the Sandbox resize operation to complete.
   *
   * This method polls the Sandbox status until the state is no longer 'resizing'.
   *
   * @param {number} [timeout=60] - Maximum time to wait in seconds. 0 means no timeout.
   * @returns {Promise<void>}
   * @throws {DaytonaError} - If the sandbox ends up in an error state or resize times out.
   */
  public async waitForResizeComplete(timeout = 60): Promise<void> {
    return this.waitForResize(timeout)
  }

  // Records under the public wait's span and metric names, so operations that wait keep the same telemetry.
  @WithInstrumentation({ name: 'Sandbox.waitForResizeComplete', labels: { method: 'waitForResizeComplete' } })
  private async waitForResize(timeout: number, prepared?: PreparedStateWait): Promise<void> {
    if (timeout < 0) {
      throw new DaytonaInvalidArgumentError('Timeout must be a non-negative number')
    }

    if (this.state !== SandboxState.RESIZING) {
      return
    }

    const errorStates = [SandboxState.ERROR, SandboxState.BUILD_FAILED]
    const excludeStates = new Set<string>([SandboxState.RESIZING, ...errorStates])
    const targetStates = Object.values(SandboxState).filter((s) => !excludeStates.has(s))

    return this.waitForState(
      targetStates,
      errorStates,
      timeout,
      'Sandbox resize did not complete within the timeout period',
      (state) => `Sandbox ${this.id} resize failed with state: ${state}, error reason: ${this.errorReason}`,
      false,
      prepared,
    )
  }

  /**
   * Creates an SSH access token for the sandbox.
   *
   * @param {number} expiresInMinutes - The number of minutes the SSH access token will be valid for.
   * @returns {Promise<SshAccessDto>} The SSH access token.
   */
  @WithInstrumentation()
  public async createSshAccess(expiresInMinutes?: number): Promise<SshAccessDto> {
    return (await this.sandboxApi.createSshAccess(this.id, undefined, expiresInMinutes)).data
  }

  /**
   * Revokes an SSH access token for the sandbox.
   *
   * @param {string} token - The token to revoke.
   * @returns {Promise<void>}
   */
  @WithInstrumentation()
  public async revokeSshAccess(token: string): Promise<void> {
    await this.sandboxApi.revokeSshAccess(this.id, undefined, token)
  }

  /**
   * Validates an SSH access token for the sandbox.
   *
   * @param {string} token - The token to validate.
   * @returns {Promise<SshAccessValidationDto>} The SSH access validation result.
   */
  @WithInstrumentation()
  public async validateSshAccess(token: string): Promise<SshAccessValidationDto> {
    return (await this.sandboxApi.validateSshAccess(token)).data
  }

  /**
   * Subscribes to state events for this sandbox for the duration of one wait.
   * Returns an empty id when events are unavailable (polling mode or client closed).
   */
  private subscribeToStateEvents(): string {
    try {
      return this.subscriptionManager.subscribe(this.id, this.handleEvent.bind(this), ['sandbox.state.updated'])
    } catch {
      return ''
    }
  }

  /**
   * Takes the state subscription for an operation's wait: before the operation's request when the
   * sandbox id is known, so every state change after the request arrives as an event.
   */
  private prepareStateWait(): PreparedStateWait {
    // Baseline first: any event or reconnect from the subscribe on then changes it, so the wait reads first.
    const stateEventCount = this.stateEventCount
    const connectionEpoch = this.subscriptionManager.connectionEpoch
    const subId = this.subscribeToStateEvents()
    return {
      subId,
      live: subId !== '' && this.subscriptionManager.isEventBacked(this.id),
      stateEventCount,
      connectionEpoch,
      hasFreshState: false,
    }
  }

  /** Releases a prepared subscription the wait did not take over (request failed, or no wait was needed). */
  private releasePreparedStateWait(prepared?: PreparedStateWait): void {
    if (prepared?.subId) {
      this.subscriptionManager.unsubscribe(prepared.subId)
      prepared.subId = ''
    }
  }

  /**
   * Applies the state from a `sandbox.state.updated` event. Payloads may carry only a
   * subset of the sandbox fields; everything else is picked up by the wait's refreshes.
   */
  private handleEvent(eventName: string, data: any): void {
    if (eventName === SUBSCRIPTION_REJECTED_EVENT) {
      for (const wake of [...this.subscriptionRejectedWakers]) wake()
      return
    }
    if (!data || typeof data !== 'object') return
    const raw = data.sandbox ?? data
    if (!raw || typeof raw !== 'object') return

    const newState = raw.state ?? data.newState
    if (!newState) return
    this.stateEventCount++
    const reason = data.sandbox ? raw.errorReason : undefined
    if (data.sandbox) {
      // Set before the state: a wait that ends on an error state reports this reason. The event omits the field
      // when the sandbox has none.
      this.errorReason = reason ?? undefined
    }
    if (this.nodes.length === 1 && (this.nodeCount === 1 || this.nodes[0].rank > 0)) {
      this.nodes[0].state = newState
    }
    if (!reason && this.stateWaiters.some((waiter) => waiter.errorStates.has(newState as SandboxState))) {
      // An error state without its reason: read the sandbox first, so the wait's error carries it.
      void this.refreshData().then(
        () => {
          for (const waiter of [...this.stateWaiters]) this.checkStateWaiter(waiter, this.state)
        },
        () => this.applyState(newState),
      )
      return
    }
    this.applyState(newState)
  }

  /**
   * Waits for the sandbox to reach one of the target states.
   * Throws on error states or timeout.
   *
   * @param targetStates - States that indicate success.
   * @param errorStates - States that indicate failure.
   * @param timeout - Maximum time to wait in seconds. 0 means no timeout.
   * @param timeoutMessage - Error message when timeout is reached.
   * @param errorMessageFn - Function that produces an error message from the current state.
   * @param safeRefresh - If true, use refreshDataSafe() for polling (for delete operations where 404 is expected).
   * @param prepared - Subscription taken before the operation's request; this wait takes it over.
   */
  private waitForState(
    targetStates: SandboxState[],
    errorStates: SandboxState[],
    timeout: number,
    timeoutMessage: string,
    errorMessageFn: (state: string) => string,
    safeRefresh = false,
    prepared?: PreparedStateWait,
  ): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      let timeoutTimer: ReturnType<typeof setTimeout> | null = null
      let pollTimer: ReturnType<typeof setTimeout> | null = null
      let settled = false
      // Event subscription held by this wait only; released on every exit path.
      let subId = ''
      if (prepared) {
        subId = prepared.subId
        prepared.subId = ''
      }

      const waiter = {
        targetStates: new Set(targetStates),
        errorStates: new Set(errorStates),
        resolve: (_: SandboxState) => {
          if (settled) return
          cleanup()
          resolve()
        },
        reject: (err: Error) => {
          if (settled) return
          cleanup()
          reject(err)
        },
      }

      this.stateWaiters.push(waiter)
      this.stateWaiterErrorMessageFns.set(waiter, errorMessageFn)

      const cleanup = () => {
        if (settled) return
        settled = true
        if (timeoutTimer) clearTimeout(timeoutTimer)
        if (pollTimer) clearTimeout(pollTimer)
        this.subscriptionRejectedWakers.delete(wake)
        this.removeStateWaiter(waiter)
        if (subId) {
          this.subscriptionManager.unsubscribe(subId)
          subId = ''
        }
      }

      // Fast-path only on cached *target* states (parity with main's pre-check).
      // Cached error states are deliberately NOT evaluated here — main always
      // refreshed before failing, so a stale ERROR must survive one refresh.
      if (this.state && waiter.targetStates.has(this.state)) {
        waiter.resolve(this.state)
        return
      }

      if (!subId) {
        subId = this.subscribeToStateEvents()
      }

      if (timeout !== 0) {
        timeoutTimer = setTimeout(() => {
          void (async () => {
            if (settled) return
            // Parity with main: complete one final refresh-then-evaluate before
            // rejecting, so a clamped/short timeout still observes the latest state.
            let refreshed = false
            try {
              if (safeRefresh) {
                refreshed = await this.refreshDataSafe()
              } else {
                await this.refreshData()
                refreshed = true
              }
            } catch {
              // fall through to the timeout rejection below
            }
            if (!settled) {
              // Explicit evaluation: applyState() no-ops on unchanged state, so a
              // persistent error state would otherwise time out generically here.
              // Only evaluate when the refresh succeeded — a failed refresh leaves
              // the cached state stale and must not be treated as authoritative.
              if (refreshed && this.checkStateWaiter(waiter, this.state)) {
                return
              }
              cleanup()
              reject(new DaytonaTimeoutError(timeoutMessage))
            }
          })()
        }, timeout * 1000)
      }

      // Poll as a safety net for missed state changes (see WaitPollCadence). Without a
      // subscription, replicate main's cadence exactly: 100ms steady for the first 5s, then
      // exponential backoff capped at 1s. Re-evaluated on every iteration so the cadence
      // follows the subscription and the connection as they come and go.
      const pollStart = Date.now()
      let fastPollInterval = 100
      const cadence = new WaitPollCadence()
      let pollInFlight = false
      const holdsSubscription = (): boolean => {
        if (!subId) return false
        // Keep the subscription alive for long waits (subscriptions expire after a TTL).
        if (!this.subscriptionManager.refresh(subId)) {
          subId = this.subscribeToStateEvents()
        }
        return subId !== ''
      }
      const pollMode = (): { subscribed: boolean; eventBacked: boolean } => {
        const subscribed = holdsSubscription()
        return { subscribed, eventBacked: subscribed && this.subscriptionManager.isEventBacked(this.id) }
      }
      const nextPollDelay = (): number => {
        const { subscribed, eventBacked } = pollMode()
        return cadence.next(subscribed, eventBacked, fastPollInterval)
      }
      const schedulePoll = (delayMs: number) => {
        // One timer chain per wait.
        if (pollTimer) clearTimeout(pollTimer)
        pollTimer = setTimeout(() => {
          pollTimer = null
          void doPoll()
        }, delayMs)
      }
      const doPoll = async () => {
        if (settled) return

        let refreshed: boolean
        pollInFlight = true
        try {
          if (safeRefresh) {
            refreshed = await this.refreshDataSafe(true)
          } else {
            await this.refreshData()
            refreshed = true
          }
        } catch (error) {
          if (isRetryablePollError(error)) {
            // Rate limited or a 502/503/504, in any mode: back off (see WaitPollCadence.rateLimited).
            if (!settled) {
              const { subscribed, eventBacked } = pollMode()
              schedulePoll(cadence.rateLimited(subscribed, eventBacked, fastPollInterval, retryAfterMs(error)))
            }
            return
          }
          waiter.reject(error instanceof Error ? error : new DaytonaError(String(error)))
          return
        } finally {
          pollInFlight = false
        }

        if (!settled) {
          // Evaluate the refreshed state explicitly: applyState() no-ops when the
          // state is unchanged, so a persistent error state would otherwise never
          // reject the waiter. Only evaluate when the refresh succeeded — a failed
          // safe refresh leaves the cached state stale, so keep polling instead.
          if (refreshed && this.checkStateWaiter(waiter, this.state)) {
            return
          }

          if (Date.now() - pollStart > 5000) {
            fastPollInterval = Math.min(fastPollInterval * 1.1, 1000)
          }
          // Chosen now, after the read: a rejection that came during it already switched the mode.
          schedulePoll(nextPollDelay())
        }
      }
      // A rejected subscription means no events: read now. A read already running covers the state, and
      // the next poll is chosen when it returns.
      function wake(): void {
        if (settled || pollInFlight) return
        if (pollTimer) clearTimeout(pollTimer)
        pollTimer = null
        void doPoll()
      }
      this.subscriptionRejectedWakers.add(wake)

      // The first poll runs immediately (main refreshed before any state evaluation), unless the
      // subscription was live before the operation's request, the connection did not drop since (events
      // sent while it was down are lost), and no state event raced the response: then every later change
      // arrives as an event and the read is redundant. An error or unexpected destroyed state from the
      // response, or a state not read after subscribing, still gets the read, and so does a subscription
      // that expired during the request (a new one would have missed the changes in between).
      const responseState = this.state
      const responseStateIsFailure =
        responseState !== undefined &&
        (waiter.errorStates.has(responseState) ||
          (responseState === SandboxState.DESTROYED && !waiter.targetStates.has(responseState)))
      const skipFirstRead =
        prepared !== undefined &&
        prepared.live &&
        prepared.hasFreshState &&
        subId !== '' &&
        this.subscriptionManager.refresh(subId) &&
        this.subscriptionManager.isEventBacked(this.id) &&
        this.subscriptionManager.connectionEpoch === prepared.connectionEpoch &&
        this.stateEventCount === prepared.stateEventCount &&
        !responseStateIsFailure
      if (skipFirstRead) {
        schedulePoll(nextPollDelay())
      } else {
        void doPoll()
      }
    })
  }

  /**
   * Assigns the API sandbox data to the Sandbox object.
   *
   * @param {SandboxDto} sandboxDto - The API sandbox instance to assign data from
   * @returns {void}
   */
  private processSandboxDto(sandboxDto: SandboxDto | SandboxListItemDto) {
    const newState = sandboxDto.state

    this.id = sandboxDto.id
    this.name = sandboxDto.name
    this.organizationId = sandboxDto.organizationId
    this.snapshot = sandboxDto.snapshot
    this.user = sandboxDto.user
    this.labels = sandboxDto.labels
    this.public = sandboxDto.public
    this.target = sandboxDto.target
    this.cpu = sandboxDto.cpu
    this.gpu = sandboxDto.gpu
    this.nodeCount = ('nodeCount' in sandboxDto ? sandboxDto.nodeCount : undefined) ?? this.nodeCount ?? 1
    if ('degraded' in sandboxDto) this.degraded = sandboxDto.degraded
    if ('topologyGeneration' in sandboxDto && sandboxDto.topologyGeneration !== undefined) {
      this.topologyGeneration = sandboxDto.topologyGeneration
    }
    this.spot = sandboxDto.spot ?? false
    this.spotEvictedAt = sandboxDto.spotEvictedAt
    this.queueTimeout = sandboxDto.queueTimeout
    this.gpuType = sandboxDto.gpuType
    this.memory = sandboxDto.memory
    this.disk = sandboxDto.disk
    this.desiredState = sandboxDto.desiredState
    this.sandboxClass = sandboxDto.sandboxClass
    this.warmPoolId = sandboxDto.warmPoolId
    this.daemonVersion = sandboxDto.daemonVersion
    this.errorReason = sandboxDto.errorReason
    this.recoverable = sandboxDto.recoverable
    this.backupState = sandboxDto.backupState
    this.autoStopInterval = sandboxDto.autoStopInterval
    this.autoPauseInterval = sandboxDto.autoPauseInterval
    this.autoArchiveInterval = sandboxDto.autoArchiveInterval
    this.autoDeleteInterval = sandboxDto.autoDeleteInterval
    this.autoDestroyAt = sandboxDto.autoDestroyAt
    this.queueTimedOutAt = sandboxDto.queueTimedOutAt
    this.createdAt = sandboxDto.createdAt
    this.updatedAt = sandboxDto.updatedAt
    this.lastActivityAt = sandboxDto.lastActivityAt
    // Fields only present in the full SandboxDto (not returned by list endpoint)
    if ('env' in sandboxDto) {
      this.env = sandboxDto.env
      this.kvm = sandboxDto.kvm
      this.networkBlockAll = sandboxDto.networkBlockAll
      this.networkAllowList = sandboxDto.networkAllowList
      this.domainAllowList = sandboxDto.domainAllowList
      this.outboundProxyUrl = sandboxDto.outboundProxyUrl
      this.otelEndpointOverride = sandboxDto.otelEndpointOverride
      this.linkedSandboxId = sandboxDto.linkedSandboxId
      this.volumes = sandboxDto.volumes
      this.buildInfo = sandboxDto.buildInfo
      this.backupCreatedAt = sandboxDto.backupCreatedAt
    }

    const newProxyUrl = sandboxDto.toolboxProxyUrl
    if (newProxyUrl && newProxyUrl !== this.toolboxProxyUrl && this.axiosInstance) {
      let baseUrl = newProxyUrl
      if (!baseUrl.endsWith('/')) {
        baseUrl += '/'
      }
      this.axiosInstance.defaults.baseURL = baseUrl + this.id
      this.clientConfig.basePath = this.axiosInstance.defaults.baseURL
      // A refused toolbox URL fails every toolbox call before it is sent; the metadata stays usable.
      setToolboxUrlAllowed(this.clientConfig, apiSuppliedUrlAllowed(newProxyUrl, apiUrlOf(this.sandboxApi)))
      for (const node of this.nodes) node.updateToolboxProxyUrl(newProxyUrl)
    }
    if (newProxyUrl) {
      this.toolboxProxyUrl = newProxyUrl
    }

    if (newState) {
      this.applyState(newState)
    }

    if (this.process) this.processNodes(sandboxDto)
  }

  private processNodes(sandboxDto: SandboxDto | SandboxListItemDto): void {
    let workerRank = 'headSandboxId' in sandboxDto && sandboxDto.headSandboxId ? sandboxDto.nodeRank : undefined
    let rawNodes = 'nodes' in sandboxDto ? sandboxDto.nodes : undefined
    if (!rawNodes?.length) {
      let previous: SandboxNode | undefined = this.nodes[0]
      const incarnation = 'incarnation' in sandboxDto ? sandboxDto.incarnation : undefined
      if (previous) {
        if (this.nodes.length !== 1) return
        if (previous.rank > 0) workerRank ??= previous.rank
        if (previous.id !== sandboxDto.id || (incarnation != null && incarnation !== previous.incarnation)) {
          previous = undefined
        }
      }
      // A gang head reports totals that cannot be assigned to individual ranks.
      if (workerRank == null && this.nodeCount > 1) return
      rawNodes = [
        {
          rank: workerRank ?? 0,
          id: sandboxDto.id,
          state: sandboxDto.state ?? previous?.state ?? SandboxState.UNKNOWN,
          incarnation: incarnation ?? previous?.incarnation ?? 1,
          cpu: sandboxDto.cpu,
          gpu: sandboxDto.gpu,
          memory: sandboxDto.memory,
          disk: sandboxDto.disk,
          failure: previous?.failure,
          fabricAddress: previous?.fabricAddress,
          fabricPrefixLength: previous?.fabricPrefixLength,
          fabricHealthy: previous?.fabricHealthy,
          fabricUnhealthySince: previous?.fabricUnhealthySince,
        },
      ]
    }
    if (
      (workerRank !== undefined && (workerRank < 1 || rawNodes.length !== 1)) ||
      rawNodes.some((node, index) => node.rank !== index + (workerRank ?? 0)) ||
      rawNodes[0]?.id !== sandboxDto.id
    ) {
      throw new DaytonaError('Invalid sandbox node ordering: nodes[i].rank must equal i and rank 0 must be the head')
    }
    const language = sandboxDto.labels?.[CODE_TOOLBOX_LANGUAGE_LABEL]
    const existing = new Map(this.nodes.map((node) => [node.id, node]))
    const updated = rawNodes.map((node) => {
      const current = existing.get(node.id)
      if (current) {
        current.update(node)
        return current
      }
      return new SandboxNode(
        node,
        sandboxDto.toolboxProxyUrl || this.toolboxProxyUrl,
        this.clientConfig,
        this.sandboxApi,
        language,
        this.requestTimeoutMs,
      )
    })
    Array.prototype.splice.call(this.nodes, 0, this.nodes.length, ...updated)
    this.membershipGeneration =
      workerRank == null && 'topologyGeneration' in sandboxDto ? sandboxDto.topologyGeneration : undefined
  }

  /**
   * Refreshes the Sandbox data from the API, but does not throw an error if the sandbox has been deleted.
   * Instead, it sets the state to destroyed.
   *
   * @param rethrowRetryable - Let the poll loop back off on rate limits and gateway errors.
   * @returns true when the refresh produced authoritative state (success, or 404
   *          mapped to DESTROYED); false when an error was swallowed and
   *          the cached state is stale.
   */
  private async refreshDataSafe(rethrowRetryable = false): Promise<boolean> {
    try {
      await this.refreshData()
      return true
    } catch (error) {
      if (error instanceof DaytonaNotFoundError) {
        this.applyState(SandboxState.DESTROYED)
        return true
      }
      if (rethrowRetryable && isRetryablePollError(error)) {
        throw error
      }
      // Other errors must not abort stop()/delete() waits.
      return false
    }
  }

  private applyState(newState: string): void {
    if (newState === this.state) {
      return
    }

    this.state = newState as SandboxState

    for (const waiter of [...this.stateWaiters]) {
      this.checkStateWaiter(waiter, this.state)
    }
  }

  private checkStateWaiter(waiter: (typeof this.stateWaiters)[number], state?: SandboxState): boolean {
    if (!state) {
      return false
    }

    if (waiter.targetStates.has(state)) {
      waiter.resolve(state)
      return true
    }

    const destroyedLifecycleError = this.getDestroyedLifecycleError(waiter.targetStates)
    if (destroyedLifecycleError) {
      waiter.reject(destroyedLifecycleError)
      return true
    }

    if (waiter.errorStates.has(state)) {
      const errorMessageFn = this.stateWaiterErrorMessageFns.get(waiter)
      waiter.reject(
        new DaytonaError(errorMessageFn ? errorMessageFn(state) : `Sandbox ${this.id} failed with state: ${state}`),
      )
      return true
    }

    return false
  }

  private getDestroyedLifecycleError(targetStates: Set<SandboxState>): DaytonaError | undefined {
    if (this.state !== SandboxState.DESTROYED || targetStates.has(SandboxState.DESTROYED)) {
      return undefined
    }

    if (this.queueTimedOutAt) {
      const waited =
        this.queueTimeout == null ? '' : ` ${this.queueTimeout} ${this.queueTimeout === 1 ? 'minute' : 'minutes'}`
      return new DaytonaQueueTimeoutError(
        `Sandbox ${this.id} was destroyed after waiting${waited} for a runner (queue timed out at ${this.queueTimedOutAt})`,
      )
    }

    if (this.spotEvictedAt) {
      return new DaytonaSpotEvictedError(`Sandbox ${this.id} was evicted by spot preemption at ${this.spotEvictedAt}`)
    }

    return undefined
  }

  private removeStateWaiter(waiter: (typeof this.stateWaiters)[number]): void {
    const index = this.stateWaiters.indexOf(waiter)
    if (index !== -1) {
      this.stateWaiters.splice(index, 1)
    }
    this.stateWaiterErrorMessageFns.delete(waiter)
  }

  private async ensureSigningKey(): Promise<string> {
    const key = this.signingKey
    if (key === null || Date.now() / 1000 - this.signingKeyFetchedAt > 15) {
      const fetched = (await this.sandboxApi.getSandboxSigningKey(this.id)).data
      this.signingKey = fetched
      this.signingKeyFetchedAt = Date.now() / 1000
      return fetched
    }
    return key
  }
}

export interface ListSandboxesQuery {
  /**
   * Per-page fetch size. Does NOT limit the total number of Sandboxes returned.
   * */
  limit?: number

  /**
   * Sort by field
   * */
  sort?: SandboxListSortField

  /**
   * Sort direction
   * */
  order?: SandboxListSortDirection

  /**
   * Filter by ID prefix (case-insensitive)
   * */
  id?: string

  /**
   * Filter by name prefix (case-insensitive)
   * */
  name?: string

  /**
   * Filter by labels
   * */
  labels?: Record<string, string>

  /**
   * Filter by states
   * */
  states?: SandboxState[]

  /**
   * Filter by snapshot names
   * */
  snapshots?: string[]

  /**
   * Filter by targets
   * */
  targets?: string[]

  /**
   * Filter by minimum CPU
   * */
  minCpu?: number

  /**
   * Filter by maximum CPU
   * */
  maxCpu?: number

  /**
   * Filter by minimum memory in GiB
   * */
  minMemoryGib?: number

  /**
   * Filter by maximum memory in GiB
   * */
  maxMemoryGib?: number

  /**
   * Filter by minimum disk space in GiB
   * */
  minDiskGib?: number

  /**
   * Filter by maximum disk space in GiB
   * */
  maxDiskGib?: number

  /**
   * Filter by public status
   * */
  isPublic?: boolean

  /**
   * Filter by recoverable status
   * */
  isRecoverable?: boolean

  /**
   * Include sandboxes created after this timestamp
   * */
  createdAtAfter?: Date

  /**
   * Include sandboxes created before this timestamp
   * */
  createdAtBefore?: Date

  /**
   * Include sandboxes with last activity after this timestamp
   * */
  lastActivityAfter?: Date

  /**
   * Include sandboxes with last activity before this timestamp
   * */
  lastActivityBefore?: Date

  /**
   * Include sandboxes scheduled for auto destroy after this timestamp
   * */
  autoDestroyAtAfter?: Date

  /**
   * Include sandboxes scheduled for auto destroy before this timestamp
   * */
  autoDestroyAtBefore?: Date
}

/**
 * A single point-in-time sample of historical Sandbox resource usage.
 *
 * @property {number} cpuCount - Number of CPU cores allocated to the Sandbox.
 * @property {number} cpuUsedPct - CPU utilization as a percentage of the allocated limit.
 * @property {number} diskTotal - Total disk space in bytes.
 * @property {number} diskUsed - Used disk space in bytes.
 * @property {number} memTotal - Total memory in bytes.
 * @property {number} memUsed - Used memory in bytes.
 * @property {number} memCache - Memory used by the page cache in bytes.
 * @property {Date} timestamp - Timestamp of this sample.
 */
export interface SandboxMetrics {
  cpuCount: number
  cpuUsedPct: number
  diskTotal: number
  diskUsed: number
  memTotal: number
  memUsed: number
  memCache: number
  timestamp: Date
}

const SANDBOX_METRIC_FIELD_BY_NAME: Record<string, keyof Omit<SandboxMetrics, 'timestamp'>> = {
  'daytona.sandbox.cpu.utilization': 'cpuUsedPct',
  'daytona.sandbox.cpu.limit': 'cpuCount',
  'daytona.sandbox.memory.usage': 'memUsed',
  'daytona.sandbox.memory.limit': 'memTotal',
  'daytona.sandbox.memory.cache': 'memCache',
  'daytona.sandbox.filesystem.usage': 'diskUsed',
  'daytona.sandbox.filesystem.total': 'diskTotal',
}

const SANDBOX_METRIC_NAMES: string[] = Object.keys(SANDBOX_METRIC_FIELD_BY_NAME)

function sandboxMetricsFromSystemMetrics(m: SystemMetrics): SandboxMetrics {
  return {
    cpuCount: m.cpuCount ?? 0,
    cpuUsedPct: m.cpuUsedPct ?? 0,
    diskTotal: m.diskTotal ?? 0,
    diskUsed: m.diskUsed ?? 0,
    memTotal: m.memTotal ?? 0,
    memUsed: m.memUsed ?? 0,
    memCache: m.memCache ?? 0,
    timestamp: m.timestamp ? new Date(m.timestamp) : new Date(),
  }
}

type SandboxMetricBuckets = Map<string, Partial<Record<keyof SandboxMetrics, number>>>

function buildSandboxMetrics(buckets: SandboxMetricBuckets): SandboxMetrics[] {
  return [...buckets.keys()].sort().map((ts) => {
    const v = buckets.get(ts)!
    return {
      cpuCount: v.cpuCount ?? 0,
      cpuUsedPct: v.cpuUsedPct ?? 0,
      diskTotal: v.diskTotal ?? 0,
      diskUsed: v.diskUsed ?? 0,
      memTotal: v.memTotal ?? 0,
      memUsed: v.memUsed ?? 0,
      memCache: v.memCache ?? 0,
      timestamp: new Date(ts),
    }
  })
}

type MetricTriple = [name: string | undefined, timestamp: string | undefined, value: number | undefined]

function pivotMetricTriples(triples: Iterable<MetricTriple>): SandboxMetrics[] {
  const buckets: SandboxMetricBuckets = new Map()
  for (const [name, timestamp, value] of triples) {
    const field = name ? SANDBOX_METRIC_FIELD_BY_NAME[name] : undefined
    if (!field || timestamp === undefined || value === undefined) continue
    const bucket = buckets.get(timestamp) ?? {}
    bucket[field] = value
    buckets.set(timestamp, bucket)
  }
  return buildSandboxMetrics(buckets)
}

function pivotSandboxMetrics(series: Array<MetricSeries> | undefined): SandboxMetrics[] {
  return pivotMetricTriples(
    (series ?? []).flatMap((s) => (s.dataPoints ?? []).map((p): MetricTriple => [s.metricName, p.timestamp, p.value])),
  )
}

function pivotSandboxMetricPoints(points: Array<ModelsMetricPoint> | undefined): SandboxMetrics[] {
  return pivotMetricTriples((points ?? []).map((p): MetricTriple => [p.metricName, p.timestamp, p.value]))
}
