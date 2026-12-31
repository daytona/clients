/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { LIFECYCLE_POLICY_KEYS, withoutNullOptions } from './clientOptionKeys.js'
import { observedMib } from './resources.js'
import { acknowledgedId, checkResponse } from './responseFields.js'
import { pathSegment, usablePathId } from './pathSegment.js'
import type { ResponseFields } from './responseFields.js'
import { hasLoneSurrogate, isBlank } from './pyText.js'
import type { AxiosInstance, AxiosRequestConfig } from 'axios'
import { concealFields, identityText, inspectAsString } from '../diagnostics.js'
import { INTERNAL, assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import { followBuildLogs, readBuildLogs } from './BuildLogs.js'
import type { BuildLogFollowOptions, BuildLogFollowResult } from './BuildLogs.js'
import { FileSystemService } from './FileSystem.js'
import type { SignedFileUrl } from './FileSystem.js'
import { Image, Snapshot, imageOptionsBody } from './Image.js'
import { closedSignalOf, randomIdempotencyKey, strictUriEncode } from './http.js'
import { GitService } from './Git.js'
import { InterpreterService } from './Interpreter.js'
import { ComputerUseService } from './ComputerUse.js'
import { DockerService } from './Docker.js'
import { parseNetworkPolicyResponse, serializeNetworkPolicyInput } from './NetworkPolicy.js'
import { PortsService } from './Ports.js'
import { SandboxVolumesService } from './SandboxVolumes.js'
import { SandboxMcpService } from './SandboxMcp.js'
import { parseSandboxSecretsResponse, serializeSandboxSecretsInput } from './SandboxSecrets.js'
import { ProcessService, PtyService, WAIT_READ_SLACK_MS } from './Process.js'
import { systemMetricsFromWire } from './toolboxModels.js'
import { ReadRetry } from './readRetry.js'
import { isRfc3339 } from './rfc3339.js'
import type * as api from './gen/api-types.js'
import { SandboxLastError as API_SANDBOX_LAST_ERRORS } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { retrySandboxTransition } from './sandboxTransitionRetry.js'
import { queueTimeoutSeconds as checkedQueueTimeoutSeconds } from './clientCreateOptions.js'
import type * as toolbox from './gen/toolbox-types.js'
import {
  assertLifecycleClassSupport,
  createHttpClient,
  HttpTransport,
  boundedRequestTimeout,
  sandboxState,
  type HttpClientOptions,
  lifecycleBody,
  parseSandboxLifecycle,
} from './http.js'
import { BadRequestError, ClientClosedError, ClientTimeoutError, DaytonaError, QueueTimeoutError, RequestTimeoutError, SandboxNotRunningError, SandboxStartFailedError, SandboxTerminalStateError, TransferCancelledError, UnsupportedOperationError, createDaytonaError, nonOptionsDescription } from './errors/DaytonaError.js'
import { eventDestinationFromHeaders, observationVersion, observedLastError, refuseUnreadableId } from './events.js'
import type { WaitHub } from './events.js'
import { assertIfMatchOptions, assertKnownOptions, assertLabelKeys, assertOptionsObject, badRequest, envKey, envValue, idempotencyKeyText, isPlainStringRecord, optionKeys, optionalSeconds, RENAMED_OPTIONS, waitDeadline } from './options.js'
import type { IfMatchOptions } from './options.js'
import { SANDBOX_ID_PLACEHOLDERS, assertPlaceholderInPath, hasSandboxIdPlaceholder } from './toolboxUrl.js'
import { REFUSED_TOOLBOX_URL_MESSAGE, apiSuppliedUrlAllowed } from './apiSuppliedUrl.js'
import { deepFrozen } from './frozen.js'
import { assertSandboxResponse, isSandboxInfo, metadataFromInfo, metadataFromSandbox, parseLabels, sandboxHandleJSON } from './sandboxMetadata.js'
import type { SandboxMetadata } from './sandboxMetadata.js'
import { SandboxAuth, rfc3339EpochMs } from './sandboxAuth.js'
import { PAUSE_TERMINAL_STATES, RESTART_IN_PLACE_STATUS, wakeTimedOut, RESTART_LEFT_STARTED_STATES, RESTART_PROBE_INTERVAL_MS, RESTART_PROBE_TIMEOUT_MS, RESTART_START_STATES, RESTART_START_TERMINAL_STATES, RESUME_TERMINAL_STATES, WAIT_FOR_STATE_SLICE_MS, waitForSandboxState, waitQueryState, waitTimedOut } from './sandboxWait.js'
import type { EngineWaitState } from './sandboxWait.js'
import type { SandboxStateWaitOptions } from './sandboxWait.js'
import { SandboxCapacityBudget } from './sandboxCapacityRetry.js'
import type {
  CreateAccessTokenOptions,
  InterpreterResult,
  InterpreterRunOptions,
  LifecyclePolicyOptions,
  LifecycleWaitOptions,
  WakeOptions,
  SandboxLastError,
  ForkOptions,
  GpuType,
  NetworkPolicyInfo,
  NetworkPolicyInput,
  SandboxSecretAttachment,
  SandboxSecretsInfo,
  RunOptions,
  ProcessResult,
  MacBootMode,
  SandboxAccessToken,
  SandboxConnectOptions,
  SandboxHandleJSON,
  ImageRef,
  SnapshotRef,
  SandboxInfo,
  SandboxLifecycle,
  SandboxLifecycleDto,
  SandboxState,
  SandboxWaitState,
  SystemMetrics,
  WaitOptions,
  SandboxClass,
  SandboxDto,
  CaptureImageOptions,
  ProcessCommand,
} from './types.js'

export const CODE_TOOLBOX_LANGUAGE_LABEL = 'code-toolbox-language'
const UNSCOPED_TOOLBOX_PRESIGNED_FILE_URLS_MESSAGE = 'pre-signed URLs require a sandbox-scoped toolbox URL'

/**
 * Create()-path extras on the connect options: the create response's token is
 * refreshable (unlike a caller-supplied one) and may carry an expiry.
 * @internal
 */
export interface SandboxConnectOptionsFromCreate extends SandboxConnectOptions {
  /** Marks `accessToken` as the create response's value, not the caller's. */
  readonly accessTokenFromCreate?: boolean
  /** Expiry (RFC 3339) of the create response's `access_token`, when known. */
  readonly accessTokenExpiresAt?: string
  /**
   * The init object's toolbox URL came from the API (create response,
   * `get`/`list` Sandbox, fork). Without it the constructor ignores
   * every toolbox URL inside its metadata — stored or hand-built data
   * never picks where a credential goes; only `options.toolboxUrl`
   * (an explicit caller choice) is honored.
   */
  readonly toolboxUrlFromApi?: boolean
}

export interface UpdateEnvOptions {
  readonly unset?: readonly string[]
}

const LIFECYCLE_WAIT_KEYS = optionKeys<LifecycleWaitOptions>()({ timeoutSeconds: true })
const WAKE_KEYS = optionKeys<WakeOptions>()({ timeoutSeconds: true, queueTimeoutSeconds: true })

/**
 * What an accepted start, resume, restart or stop answered beyond `{ id, status }`;
 * a field that is absent or malformed is unknown. Version 0 is unknown too: no
 * sandbox row is at version 0, so it cannot fence a wait or date an observation.
 */
interface WakeAccepted {
  readonly version?: number
  readonly startPending?: boolean
  readonly startTimeoutAt?: string
}

/** The `status` of a stop's answer, read tolerantly (anything else is none). */
function stopAnswerStatus(data: unknown): string | undefined {
  if (typeof data !== 'object' || data === null || Array.isArray(data)) return undefined
  const status: unknown = (data as Record<string, unknown>)['status']
  return typeof status === 'string' ? status : undefined
}

function wakeAccepted(data: unknown): WakeAccepted {
  if (typeof data !== 'object' || data === null || Array.isArray(data)) return {}
  const body = data as Record<string, unknown>
  const version = body['version']
  const startPending = body['start_pending']
  const startTimeoutAt = body['start_timeout_at']
  return {
    version: typeof version === 'number' && Number.isSafeInteger(version) && version > 0 ? version : undefined,
    startPending: typeof startPending === 'boolean' ? startPending : undefined,
    startTimeoutAt: typeof startTimeoutAt === 'string' && isRfc3339(startTimeoutAt) ? startTimeoutAt : undefined,
  }
}
const WAIT_KEYS = optionKeys<WaitOptions>()({ until: true, timeoutSeconds: true })
const FORK_KEYS = optionKeys<ForkOptions>()({ name: true, memory: true, waitSeconds: true, autoDelete: true, idempotencyKey: true })
// Only the id: the fork exists once it came back, as for a create. A missing
// or non-string status reads as `unknown`, `forked_from` falls back to the
// source's id, and the toolbox URL comes from the fork's detail read.
const FORK_RESPONSE: ResponseFields = { id: 'string' }
const CAPTURE_KEYS = optionKeys<CaptureImageOptions>()({ name: true, idleExpirySeconds: true })
const UPDATE_ENV_KEYS = optionKeys<UpdateEnvOptions>()({ unset: true })

/** @internal */
interface SandboxInit {
  readonly sandbox: SandboxDto | SandboxInfo | string
  readonly api?: AxiosInstance
  readonly apiKey?: string
  readonly options?: SandboxConnectOptionsFromCreate
  /** Internal transport timeout in milliseconds. */
  readonly requestTimeout?: number
  readonly httpOptions?: HttpClientOptions
  readonly hub?: WaitHub
}

function unsupportedOperationError(message: string): UnsupportedOperationError {
  return new UnsupportedOperationError(message, { statusCode: 400, code: 'UNSUPPORTED_OPERATION', source: 'SDK' })
}

function expandSandboxIdPlaceholder(url: string, sandboxId: string): string {
  assertPlaceholderInPath(url)
  // Same RFC 3986 strict encoder the presigned path uses, so a template expands
  // byte-identically to Python's quote(id, safe='') — including !'()*, which
  // encodeURIComponent leaves bare.
  const encoded = strictUriEncode(sandboxId)
  return SANDBOX_ID_PLACEHOLDERS.reduce((acc, placeholder) => acc.split(placeholder).join(encoded), url)
}

/** Scope a create response's toolbox base URL to its sandbox ID (see Daytona.create). */
export function scopedProxyToolboxUrl(base: string | undefined, sandboxId: string): string | undefined {
  return scopedToolboxUrl(base, sandboxId, undefined)
}

function scopedToolboxUrl(configured: string | undefined, sandboxId: string, direct: string | undefined): string | undefined {
  if (direct) {
    const trimmedDirect = direct.replace(/\/$/, '')
    if (hasSandboxIdPlaceholder(trimmedDirect)) return expandSandboxIdPlaceholder(trimmedDirect, sandboxId)
    return trimmedDirect
  }
  if (!configured) return undefined
  const trimmed = configured.replace(/\/$/, '')
  if (hasSandboxIdPlaceholder(trimmed)) return expandSandboxIdPlaceholder(trimmed, sandboxId)
  return `${trimmed}/${strictUriEncode(sandboxId)}`
}

function isScopedProxyToolboxUrl(toolboxUrl: string, sandboxId: string): boolean {
  const trimmed = toolboxUrl.replace(/\/$/, '')
  if (hasSandboxIdPlaceholder(trimmed)) return true
  // A URL WHATWG cannot parse (e.g. schemeless `toolbox.example/abc`)
  // must classify, not throw: Python's urlsplit treats the whole string as the
  // path, so the suffix rule below runs on the raw string for parity.
  let pathname: string
  try {
    pathname = new URL(trimmed).pathname.replace(/\/$/, '')
  } catch {
    pathname = trimmed
  }
  const encodedSandboxId = strictUriEncode(sandboxId)
  if (
    pathname.endsWith(`/${sandboxId}`)
    || pathname.endsWith(`/${encodedSandboxId}`)
  ) {
    return true
  }
  return false
}

/**
 * The sandbox classes `fork()` supports. Every class the API reports is known
 * (`SandboxClass`), but only these can be forked: a waiting fork (`waitSeconds`
 * above 0) of a GPU sandbox, or of a class this SDK does not know, is refused
 * before the fork request (a handle that does not know its class reads it
 * first). `waitSeconds: 0` sends the fork request unchecked and the API decides,
 * as in Python and Go.
 */
const FORKABLE_CLASSES = ['linux', 'macos', 'windows'] as const
type ForkableClass = (typeof FORKABLE_CLASSES)[number]

function isForkableClass(value: string | undefined): value is ForkableClass {
  return FORKABLE_CLASSES.some((forkable) => forkable === value)
}

/**
 * The states a fork's wait ends on, from its source's last read state. The
 * API forks a source that is `started`, `paused` or `stopped`, and one still
 * moving toward them from the state it moves to, so a read taken during that
 * move (or one that lags it) names the state the fork follows. A fork of a
 * running source lands resting and is then started; a memory fork of a paused
 * Linux or Windows source rests `paused`; every other fork rests `stopped`. A
 * source state that names none of them waits for the first resting state the fork
 * reaches.
 */
export function forkWaitStates(sourceState: SandboxState, sandboxClass: SandboxClass | 'unknown' | undefined, memory: boolean | undefined): readonly SandboxWaitState[] {
  switch (sourceState) {
    case 'started':
    case 'queued':
    case 'creating':
    case 'starting':
      return ['started']
    case 'paused':
    case 'pausing':
      return (sandboxClass === 'linux' || sandboxClass === 'windows') && memory !== false ? ['paused'] : ['stopped']
    case 'stopped':
    case 'stopping':
      return ['stopped']
    case 'destroying':
    case 'destroyed':
    case 'error':
    case 'unknown':
      return ['started', 'paused', 'stopped']
    default: {
      const unhandled: never = sourceState
      return unhandled
    }
  }
}

function emptyStringMap(): Record<string, string> {
  return Object.create(null) as Record<string, string>
}

function labelsBody(labels: unknown): Record<string, string> {
  if (!isPlainStringRecord(labels)) throw badRequest('setLabels requires a Record<string, string>')
  const output = emptyStringMap()
  for (const [key, value] of Object.entries(labels)) output[key] = value
  assertLabelKeys(output)
  return output
}

function updateEnvBody(env: Record<string, string>, options: UpdateEnvOptions): toolbox.EnvRequest {
  // Any object's own string entries are sent (`process.env`, a class
  // instance, as Python takes any Mapping); a built-in such as a Map, whose
  // contents are not own entries, is refused instead of being sent as {}.
  if (nonOptionsDescription(env) !== undefined) {
    throw new BadRequestError('updateEnv requires env to be a Record<string, string>', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  const outputEnv = emptyStringMap()
  for (const [key, value] of Object.entries(env)) {
    if (typeof value !== 'string') {
      throw new BadRequestError('updateEnv requires env to be a Record<string, string>', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    }
    outputEnv[envKey(key)] = envValue(value)
  }
  const unset = options.unset ?? []
  if (!Array.isArray(unset) || unset.some((key) => typeof key !== 'string')) {
    throw new BadRequestError('updateEnv requires unset to be an array of strings', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  return {
    env: outputEnv,
    unset: unset.map((key) => envKey(key)),
  }
}

/** Sub-millisecond microseconds of an RFC 3339 timestamp (digits 4-6 of the fraction), for breaking Date.parse millisecond ties across mixed-precision renderings. */
function subMsMicros(value: string | undefined): number {
  const frac = value?.match(/\.(\d+)/)?.[1] ?? ''
  return Number(frac.padEnd(6, '0').slice(3, 6))
}

// allow: SIZE_OK — Public handle facade preserves the toolbox namespaces; metadata,
// token ownership and wait engines are isolated in their own internal modules.
// The restart's acceptance: only its `status` is read (which restart it is).
const RESTART_ACCEPTED: ResponseFields = { status: 'string' }

// The lifecycle echo of the policy update and the idle-timer reset (the
// contract's `SandboxLifecyclePolicy`), checked before it is mapped; the
// policy of a create response is checked with it too.
const LIFECYCLE_ECHO: ResponseFields = {
  id: 'string',
  lifecycle_policy: {
    fields: {
      wake_on_request: 'boolean',
      timeout_seconds: 'int32?', on_timeout: 'string?', timeout_at: 'timestamp?', idle_expiry_seconds: 'int32?',
      on_idle_timeout: 'string?', idle_timeout_at: 'timestamp?', last_activity_at: 'timestamp?', last_activity_source: 'string?',
    },
    optional: false,
  },
}

function checkLifecycleEcho(data: unknown): { lifecycle_policy: SandboxLifecycleDto; id: string } {
  return checkResponse<{ lifecycle_policy: SandboxLifecycleDto; id: string }>(data, LIFECYCLE_ECHO, 'sandbox lifecycle policy')
}

/**
 * The lifecycle policy of a create response, checked as the policy echo is;
 * absent when it is missing or breaks the contract, never an error: the
 * sandbox exists once the create returned its id.
 * @internal
 */
export function createdLifecyclePolicy(id: string, lifecyclePolicy: unknown): SandboxLifecycle | undefined {
  if (lifecyclePolicy === undefined || lifecyclePolicy === null) return undefined
  try {
    return parseSandboxLifecycle(checkLifecycleEcho({ id, lifecycle_policy: lifecyclePolicy }))
  } catch (error) {
    if (error instanceof DaytonaError) return undefined
    throw error
  }
}

const EMPTY_FINGERPRINTS: readonly string[] = Object.freeze([])

export class Sandbox {
  private readonly sandboxId: string
  /** The sandbox id, fixed for the handle's lifetime (read-only at run time too). */
  public get id(): string { return this.sandboxId }
  private observed: SandboxMetadata
  /** Bumped each time the handle takes an accepted wake's fields. */
  private wakeGeneration = 0
  /** The version of the latest accepted wake: an observation older than it never changes the wake fields. */
  private wakeVersion?: number
  /** Counts the wake and stop requests the handle sent, in order. */
  private submissions = 0
  /** The `submissions` count when the latest accepted stop was sent: an unversioned wake answer sent before it is a late one. */
  private stopSubmitted = 0
  /** The version of the latest accepted stop: a wake's answer older than it, or than `wakeVersion`, is a late one and changes nothing. */
  private stopVersion?: number
  /** The highest version any observation showed: a wake's answer below it describes a start the handle has seen past. */
  private seenVersion = 0
  /** The version of the observation that showed the pending start the handle carries, when one did. */
  private pendingSeenAt?: number
  private toolboxProxyUrlValue?: string
  private readonly auth: SandboxAuth
  /** @internal */
  public get toolboxProxyUrl(): string | undefined { return this.toolboxProxyUrlValue }
  public get name(): string | undefined { return this.observed.name }
  /** The image the sandbox booted; undefined for a snapshot restore or before it is known. */
  public get image(): ImageRef | undefined { return this.observed.image }
  /** The memory snapshot the sandbox resumed; undefined when it booted an image or before it is known. */
  public get snapshot(): SnapshotRef | undefined { return this.observed.snapshot }
  /**
   * The sandbox labels; undefined until the API has reported them (a
   * `create*()` handle whose wait read nothing, or a `fork()` handle whose
   * detail read failed or was skipped, holds only what the create or fork
   * response carries: call `refreshData()` to load them). Replace them with
   * `setLabels()`.
   */
  public get labels(): Readonly<Record<string, string>> | undefined { return this.observed.labels }
  /** Reserved CPU (the guarantee), in cores (1 core = 2 vCPUs; a macOS core is one Mac CPU). */
  public get cpu(): number | undefined { return this.observed.cpu }
  /** CPU limit (the boot shape), in cores; undefined when the API did not report it. */
  public get cpuMax(): number | undefined { return this.observed.cpuMax }
  /** Memory in MiB; undefined until reported by the API. */
  public get memoryMib(): number | undefined { return observedMib(this.observed.memory) }
  /** Memory limit in MiB; undefined when not reported. */
  public get memoryMaxMib(): number | undefined { return observedMib(this.observed.memoryMax) }
  /** Scratch disk in MiB; undefined until reported by the API. */
  public get diskMib(): number | undefined { return observedMib(this.observed.disk) }
  /** Scratch disk limit in MiB; undefined when not reported. */
  public get diskMaxMib(): number | undefined { return observedMib(this.observed.diskMax) }
  /** @deprecated GiB; use memoryMib. */
  public get memory(): number | undefined { return this.observed.memory }
  /** @deprecated GiB; use memoryMaxMib. */
  public get memoryMax(): number | undefined { return this.observed.memoryMax }
  /** @deprecated GiB; use diskMib. */
  public get disk(): number | undefined { return this.observed.disk }
  /** @deprecated GiB; use diskMaxMib. */
  public get diskMax(): number | undefined { return this.observed.diskMax }
  /** The last observed state; `unknown` before any read and for a state this SDK does not know. */
  public get state(): SandboxState { return this.observed.state ?? 'unknown' }
  public get rawState(): string | undefined { return this.observed.rawState }
  public get error(): string | undefined { return this.observed.error }
  public get imageBuildId(): string | undefined { return this.observed.imageBuildId }
  /** Undefined before the class is known; future wire classes normalize to `unknown`. */
  public get sandboxClass(): SandboxClass | 'unknown' | undefined { return this.observed.sandboxClass }
  public get rawSandboxClass(): string | undefined { return this.observed.rawSandboxClass }
  public get user(): string | undefined { return this.observed.user }
  public get region(): string | undefined { return this.observed.region }
  /**
   * macOS only: how the sandbox resumed, as reported by the API. Undefined
   * for any other class and for a sandbox not resumed since it last booted.
   */
  public get macBootMode(): MacBootMode | undefined {
    return this.observed.macBootMode
  }
  /** Whether the sandbox keeps writable state across stop/start and memory
   * across pause/resume; undefined until known. */
  public get persistent(): boolean | undefined { return this.observed.persistent }
  /**
   * Whether the sandbox was created with nested virtualization, so it has
   * `/dev/kvm` (`create({ kvm: true })`); undefined until known. A `create()` /
   * `createFromBuild()` handle holds the requested value (undefined when the
   * create left it to the server default) until a read reports it; `get()`,
   * `refreshData()` and `list()` / `search()` items report it. A read that
   * omits it keeps the value the handle already knows.
   */
  public get kvm(): boolean | undefined { return this.observed.kvm }
  /**
   * The desktop settings the sandbox was created with, or for a forked or
   * snapshot-restored sandbox the ones captured from its source
   * (`DesktopSettings`).
   * On macOS this is always `undefined`, even if you set `desktop.resolution`
   * at creation. Use `await sandbox.computerUse.display.info()` for the live display size.
   * Read from every response that carries it: `get()`, `refreshData()` and
   * `list()` / `search()` items. Undefined for a sandbox without a desktop, and
   * on a `create*()` or `fork()` handle until a read (`refreshData()`), since
   * those responses have no such field. A wait's batched read, whose items
   * omit it, keeps the value the handle has. A `list()` / `search()` item
   * also keeps its own value when the detail read for its toolbox omits the
   * field, while `refreshData()` takes the detail as it is: one that omits
   * the field clears the value.
   */
  public get desktop(): SandboxHandleJSON['desktop'] { return this.observed.desktop }
  public get spot(): boolean | undefined { return this.observed.spot }
  public get spotEvictedAt(): string | undefined { return this.observed.spotEvictedAt }
  /**
   * The number of GPUs the API reports for the sandbox. `undefined` when no
   * read has reported it (a create response does not carry it); `0` is a
   * reported count, as a Linux or macOS sandbox may report it.
   */
  public get gpuCount(): number | undefined { return this.observed.gpuCount }
  /**
   * The GPU type the API reports for the sandbox, such as `'h100'`, or
   * `'gb10'` for a DGX Spark (a {@link GpuType}; a type this SDK does not list
   * is kept as reported). `undefined` when no read has reported it (a create
   * response does not carry it), for a sandbox without GPUs, and while the
   * platform does not know a GPU sandbox's type yet (before it is placed on a
   * machine).
   */
  public get gpuType(): GpuType | (string & {}) | undefined { return this.observed.gpuType }
  public get lifecyclePolicy(): SandboxLifecycle | undefined { return this.observed.lifecyclePolicy }
  public get forkedFrom(): string | undefined { return this.observed.forkedFrom }
  /**
   * When the sandbox was created (RFC 3339, the server's string verbatim);
   * undefined until a read reports it (a `create*()` or `fork()` handle whose
   * wait read nothing).
   */
  public get createdAt(): string | undefined { return this.observed.createdAt }
  /**
   * When the sandbox was last updated, as of the handle's last read
   * (`refreshData()`, `get()`, a list or search page).
   */
  public get updatedAt(): string | undefined { return this.observed.updatedAt }
  /**
   * When the sandbox most recently started, as of the handle's last read. A
   * lifecycle wait decided by a sandbox-state event updates only the state and
   * the error, so after `start()` this can still be the value read before it:
   * call `refreshData()` for the new one.
   */
  public get startedAt(): string | undefined { return this.observed.startedAt }
  /**
   * When the sandbox most recently stopped, as of the handle's last read (like
   * `startedAt`, not refreshed by a wait an event decided).
   */
  public get stoppedAt(): string | undefined { return this.observed.stoppedAt }
  /**
   * The host of the SSH gateway for the sandbox's region, as of the handle's
   * last read; undefined until a read reports it. The detail read
   * (`refreshData()`, `get()`) reports it; list and search items may omit it,
   * and a `create*()` or `fork()` handle whose wait read nothing carries none:
   * call `refreshData()`. Not part of `toJSON()`.
   *
   * Connect as the user `<sandbox id>#<token>`, with a token from
   * `createAccessToken({ operations: ['ssh'] })`:
   * `ssh -p <sshGatewayPort> '<sandbox id>#<token>@<sshGatewayHost>'`.
   */
  public get sshGatewayHost(): string | undefined { return this.observed.sshGatewayHost }
  /**
   * The port of the SSH gateway for the sandbox's region, as of the handle's
   * last read; undefined until a read reports it (see `sshGatewayHost`). A
   * reported `0` is no port, undefined.
   */
  public get sshGatewayPort(): number | undefined { return this.observed.sshGatewayPort }
  /**
   * macOS only: the ID of the reservation selected for this sandbox.
   * Unset before a reservation is selected, and on search results
   * (`search()`), which omit it; `refreshData()` reads it.
   */
  public get reservationId(): string | undefined { return this.observed.reservationId }
  /**
   * Whether a start, resume or restart the sandbox accepted has not reached
   * `started` yet (it may be waiting for capacity); `false` when no read or
   * event has said. `stop()` cancels the pending start.
   */
  public get startPending(): boolean { return this.observed.startPending === true }
  /**
   * Why the last accepted start, resume or restart ended without running the
   * sandbox: `'QUEUE_TIMEOUT'` when no runner took it before its queue
   * deadline (`'unknown'` for a value this SDK does not know; the wire value
   * is on `rawLastError`). Undefined when there is none; a new start clears it.
   */
  public get lastError(): SandboxLastError | undefined {
    const raw = this.observed.lastError
    return raw === undefined ? undefined : knownOrUnknown(raw, API_SANDBOX_LAST_ERRORS)
  }
  /** The `last_error` the API reported, verbatim; see `lastError`. */
  public get rawLastError(): string | undefined { return this.observed.lastError }
  /**
   * When the pending start, resume or restart stops waiting for capacity (RFC
   * 3339, the server's string verbatim); undefined when none is pending or no
   * read or start response has reported it.
   */
  public get startTimeoutAt(): string | undefined { return this.observed.startTimeoutAt }
  /**
   * macOS only: the lowercase hex SHA-256 fingerprints of the CA certificates
   * the sandbox was created with (`createMacos({ caCertificates })`), in
   * request order without duplicates, as of the handle's last read; empty when
   * it has none or no read has reported them. Not part of `toJSON()` (as the
   * SSH gateway is not): `get()` reads them again.
   */
  public get caCertificateFingerprints(): readonly string[] { return this.observed.caCertificateFingerprints ?? EMPTY_FINGERPRINTS }
  /** The sandbox-scoped bearer currently used: from create, a caller override, or minting.
   * Undefined until known; never serialized. */
  public get accessToken(): string | undefined { return this.auth.accessToken }
  /**
   * Expiry of `accessToken` (RFC 3339), when known. Undefined for the
   * opaque `dtnv_` create token (no known expiry) and for
   * handles without a token.
   */
  public get accessTokenExpiresAt(): string | undefined { return this.auth.accessTokenExpiresAt }
  private readonly autoDelete: boolean
  private readonly api?: AxiosInstance
  private readonly apiKey?: string
  private readonly requestTimeout?: number
  private readonly httpOptions?: HttpClientOptions
  private readonly explicitToolboxUrl?: string
  private toolboxTransport?: HttpTransport
  private fsNamespace?: FileSystemService
  private gitNamespace?: GitService
  private processNamespace?: ProcessService
  private interpreterNamespace?: InterpreterService
  private ptyNamespace?: PtyService
  private computerUseNamespace?: ComputerUseService
  private dockerNamespace?: DockerService
  private portsNamespace?: PortsService
  private volumesNamespace?: SandboxVolumesService
  private mcpNamespace?: SandboxMcpService
  private _hub?: WaitHub

  /** @internal */
  constructor(token: Internal, init: SandboxInit)
  /** Built by the SDK: get a sandbox from `daytona.v2.create*()`, `get()` or `list()`. */
  constructor(token: Internal, init: never)
  constructor(token: Internal, init: SandboxInit) {
    assertInternal(token, 'Sandbox')
    const { sandbox: sandboxOrId, api, apiKey, options = {}, hub } = init
    const sandbox = typeof sandboxOrId === 'string' || isSandboxInfo(sandboxOrId) ? undefined : sandboxOrId
    const info = typeof sandboxOrId === 'string' || !isSandboxInfo(sandboxOrId) ? undefined : sandboxOrId
    this.sandboxId = typeof sandboxOrId === 'string' ? sandboxOrId : isSandboxInfo(sandboxOrId) ? sandboxOrId.sandboxId : sandboxOrId.id
    this.observed = sandbox ? metadataFromSandbox(sandbox) : metadataFromInfo(info ?? { sandboxId: this.id })
    this.noteSeen(this.observed.version)
    this.api = api
    this.apiKey = apiKey
    this.requestTimeout = init.requestTimeout
    this.httpOptions = init.httpOptions
    const createOptions = options
    const inputUrlsTrusted = createOptions.toolboxUrlFromApi === true
    this.explicitToolboxUrl = options.toolboxUrl?.replace(/\/$/, '')
    this.auth = new SandboxAuth({ id: this.id, api, apiKey, httpOptions: this.httpOptions, options })
    this.autoDelete = options.autoDelete ?? false
    this._hub = hub
    const serializedScopedToolboxUrl = inputUrlsTrusted ? info?.toolboxProxyUrl?.replace(/\/$/, '') : undefined
    const sandboxToolboxUrl = inputUrlsTrusted ? sandbox?.toolbox_proxy_url ?? sandbox?.toolboxProxyUrl : undefined
    this.toolboxProxyUrlValue = this.explicitToolboxUrl
      ? scopedToolboxUrl(sandboxToolboxUrl, this.id, this.explicitToolboxUrl)
      : serializedScopedToolboxUrl ?? scopedToolboxUrl(sandboxToolboxUrl, this.id, undefined)
    if (this.toolboxProxyUrl) this.toolboxTransport = this.createToolboxTransport(this.toolboxProxyUrl)
    concealFields(this, ['apiKey'])
  }

  private createToolboxTransport(toolboxUrl: string): HttpTransport {
    // A toolbox URL the API returned is used over https only (plain http for a
    // loopback host or under an http API URL); a caller's own `toolboxUrl` is
    // used as given. A refused one fails every request through the transport,
    // before a credential is resolved, while the handle's metadata stays.
    // The same test that picks the URL: an empty override selects the API's.
    const refused = !this.explicitToolboxUrl && !apiSuppliedUrlAllowed(toolboxUrl, this.api?.defaults.baseURL)
    // The toolbox is sent a sandbox token only, never the API credential.
    return new HttpTransport(toolboxUrl, this.accessToken, this.requestTimeout, {
      ...this.httpOptions,
      authProvider: undefined,
      auth: this.auth.transportAuth,
      sandboxId: this.id,
      baseUrlRefusal: refused ? REFUSED_TOOLBOX_URL_MESSAGE : undefined,
    })
  }

  private createApiTransport(): HttpTransport {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    return new HttpTransport(this.api.defaults.baseURL ?? '', this.apiKey, this.requestTimeout, this.httpOptions)
  }

  /** @internal */
  public learnEventDestination(destination: string | undefined): void {
    if (destination && this._hub !== undefined) this._hub.learn(this.id, destination, this.region)
  }

  /**
   * @internal The create wait: a macOS sandbox that comes up started is read
   * once more for the boot mode and the reservation, as after a start.
   */
  public async waitUntilCreated(timeoutSeconds: number): Promise<void> {
    await this.waitForState(['started'], { timeoutSeconds, readAfterTarget: () => this.sandboxClass === 'macos', operation: 'wait' })
  }

  /** @internal */
  public attachHub(hub: WaitHub): void {
    if (this._hub === undefined || this._hub.closed) this._hub = hub
  }

  public get fs(): FileSystemService {
    this.fsNamespace ??= new FileSystemService(INTERNAL, this.requireToolbox(), (method, path, expiresAt) => this.signFileUrl(method, path, expiresAt))
    return this.fsNamespace
  }

  public get git(): GitService {
    this.gitNamespace ??= new GitService(INTERNAL, this.requireToolbox())
    return this.gitNamespace
  }

  public get process(): ProcessService {
    this.processNamespace ??= new ProcessService(INTERNAL, this.requireToolbox(), this.id)
    return this.processNamespace
  }

  public get interpreter(): InterpreterService {
    this.interpreterNamespace ??= new InterpreterService(INTERNAL, this.requireToolbox(), this.id)
    return this.interpreterNamespace
  }

  public get pty(): PtyService {
    this.ptyNamespace ??= new PtyService(INTERNAL, this.process, this.requireToolbox())
    return this.ptyNamespace
  }

  public get computerUse(): ComputerUseService {
    this.computerUseNamespace ??= new ComputerUseService(INTERNAL, this.requireToolbox())
    return this.computerUseNamespace
  }

  /** Docker Engine status inside the sandbox; see {@link DockerService}. */
  public get docker(): DockerService {
    this.dockerNamespace ??= new DockerService(INTERNAL, this.requireToolbox())
    return this.dockerNamespace
  }

  /**
   * Listening ports and preview URLs; see {@link PortsService}.
   *
   * A URL that opens without any credential: `ports.expose(port, { public: true })`.
   * `ports.previewLink(port)` gives a private URL plus a token to send in the
   * `X-Daytona-Preview-Token` header. `ports.signedPreviewLink(port)` gives a
   * private, time-limited URL that carries a token.
   */
  public get ports(): PortsService {
    this.portsNamespace ??= new PortsService(INTERNAL, this.toolboxTransport, this.api, this.id, (port) => this.auth.previewToken(port))
    return this.portsNamespace
  }

  /** A snapshot of the sandbox's CPU, memory and disk usage. */
  public async metrics(): Promise<SystemMetrics> {
    return systemMetricsFromWire(await this.requireToolbox().get<toolbox.Metrics>('/system/metrics'))
  }

  public get volumes(): SandboxVolumesService {
    this.volumesNamespace ??= new SandboxVolumesService(INTERNAL, this.requireToolbox())
    return this.volumesNamespace
  }

  /** Connection details for handing this sandbox to an agent's MCP client. */
  public get mcp(): SandboxMcpService {
    this.mcpNamespace ??= new SandboxMcpService(INTERNAL, {
      toolboxUrl: () => {
        // The endpoint is the toolbox URL's: one the client refuses is refused here too.
        this.toolboxTransport?.assertUsable()
        return this.toolboxProxyUrl
      },
      createAccessToken: (options) => this.createAccessToken(options),
    })
    return this.mcpNamespace
  }

  /**
   * Run a command, wait for its shell to exit, and collect its output.
   *
   * A convenience alias for {@link ProcessService.run} — identical behaviour,
   * same parameters, same return value.
   *
   * **Shell selection.** Passing a string runs the command through the sandbox
   * shell: `bash` when the image has it, else `sh`. Pass `shell` to pin another
   * interpreter, and quote globs and brackets (`pip install -e '.[test]'`)
   * so the command means the same under any shell. Pass `{ argv: [...] }` to
   * bypass the shell entirely, which is the safe form for untrusted arguments.
   * Use `process.createSession()` when commands need shared shell state.
   *
   * **Background processes.** The call returns when the shell exits. If the
   * command launches a background child that holds its output descriptors open
   * (e.g. `python3 -m http.server 8000 &`), execution waits at most ~2
   * seconds for output to drain and then returns; output the child writes later
   * is not part of the result. For a long-running server use
   * {@link ProcessService.start}, which returns a {@link ProcessHandle}
   * immediately (logs, wait, kill). Alternatively redirect:
   * `nohup cmd > server.log 2>&1 &`.
   *
   * @param command Shell command string, or `{ argv }` for shell-free execution.
   * @param options.shell Shell binary to use (e.g. `'bash'`); overrides auto-detection.
   * @param options.timeoutSeconds Caller wait budget in seconds. Omit to wait until
   *   the process ends. Does not kill the process on expiry.
   * @param options.executionTimeoutSeconds Server-side deadline in seconds. Execution
   *   kills the process tree when this expires.
   * @returns {@link ProcessResult} with `stdout`, `stderr`, `output`, `logs`, and `exitCode`.
   */
  public async exec(command: ProcessCommand, options: RunOptions = {}): Promise<ProcessResult> {
    return this.process.run(command, options)
  }

  /** Execute code and return its result: an alias for {@link InterpreterService.run}, same options and errors. */
  public async runCode(code: string, options: InterpreterRunOptions = {}): Promise<InterpreterResult> {
    return this.interpreter.run(code, options)
  }

  /**
   * The sandbox's data as JSON. A snapshot, not a way back: resume a stored
   * sandbox with `daytona.get(info.sandboxId)`. It carries no toolbox URL —
   * where a credential goes always comes from the API or an explicit
   * caller option, never from stored data.
   */
  public toJSON(): SandboxHandleJSON {
    return sandboxHandleJSON(this.id, this.observed)
  }

  /**
   * The handle's identity, `Sandbox(id='…', state='…')` with the last
   * observed state; `util.inspect()` and `console.log` show the same. It
   * never includes a credential.
   */
  public toString(): string {
    return identityText('Sandbox', { id: this.id, state: this.state })
  }

  /** Refresh sandbox metadata from the API. */
  public async refreshData(): Promise<void> {
    await this.refreshDataWithin()
  }

  /**
   * Read the sandbox and take the read, unless `fence` is set and the read
   * shows an older version: that read predates the wake a wait follows, so
   * the handle keeps what it knew and the read is returned for judging only.
   * A read older than an observation the handle took is returned for
   * judging too, once the handle has taken all but its wake fields.
   */
  private async refreshDataWithin(timeout?: number, wait?: SandboxWaitState, requestDeadline?: number, exact = false, fence?: number): Promise<SandboxMetadata | undefined> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const waitValue = waitQueryState(wait)
    // A long poll is governed by the wait budget, not the request timeout:
    // its read allows the hold plus network slack. A plain read is an
    // ordinary request, bounded by the smaller of its budget and the request timeout.
    const rootTimeout = this.api.defaults.timeout
    const rootMs = typeof rootTimeout === 'number' && rootTimeout > 0 ? rootTimeout : Infinity
    const hold = waitValue === undefined ? undefined : Math.ceil(timeout ?? WAIT_FOR_STATE_SLICE_MS)
    const config = hold !== undefined
      ? { timeout: hold + WAIT_READ_SLACK_MS, params: { [exact ? 'wait_exact' : 'wait']: waitValue, timeout_ms: hold } }
      : timeout === undefined ? undefined : { timeout: Math.min(timeout, rootMs) }
    const remaining = requestDeadline === undefined ? undefined : requestDeadline - Date.now()
    if (remaining !== undefined && remaining <= 0) {
      throw new RequestTimeoutError('sandbox failed to reach the requested state before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
    }
    const cap = remaining === undefined ? undefined : Math.max(1, Math.ceil(remaining))
    // Read slack belongs to the long-poll slice, never beyond the caller's
    // deadline. Keep the wire timeout_ms unchanged when capping the HTTP read.
    const deadlineOwnsTimeout = cap !== undefined && (config?.timeout === undefined || config.timeout === 0 || cap <= config.timeout)
    const requestConfig = deadlineOwnsTimeout ? { ...config, timeout: cap } : config
    try {
      const sandbox = await this.api.get<api.Sandbox>(`/sandboxes/${strictUriEncode(this.id)}`, requestConfig).then((response) => response.data)
      assertSandboxResponse(sandbox)
      if (fence !== undefined && typeof sandbox.version === 'number' && sandbox.version < fence) {
        this.noteSeen(sandbox.version)
        return metadataFromSandbox(sandbox)
      }
      // A read older than an observation the handle took is judged as read:
      // the handle keeps the newer wake fields, the wait does not borrow them.
      const stale = this.belowSeen(sandbox.version)
      this.adoptRead(sandbox)
      return stale ? metadataFromSandbox(sandbox) : undefined
    } catch (error) {
      // An earlier slice/transport timer and an API HTTP 408 remain request
      // failures; only expiry of this wait's own cap is a wait timeout.
      if (deadlineOwnsTimeout && error instanceof ClientTimeoutError && requestDeadline !== undefined && Date.now() >= requestDeadline) {
        throw new RequestTimeoutError('sandbox failed to reach the requested state before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause: error })
      }
      throw error
    }
  }

  /**
   * Take a batched read's item: its state and wire status, its error message
   * when it carries the field (a null clears the handle's, an omitted one keeps
   * it), and every other field it carries present and not null, which replaces
   * the handle's. Any other field it omits, or sends as null, keeps the
   * handle's: the API
   * builds batch-wait items without the detail extras (labels, the lifecycle
   * policy, spot, the run timestamps, the macOS boot mode and reservation,
   * ...). Batch-wait items carry no toolbox proxy URL; one that does is
   * adopted as a full read's is.
   */
  private adoptBatchItem(sandbox: SandboxDto): void {
    const fresh = metadataFromSandbox(sandbox)
    const stale = this.belowSeen(fresh.version)
    this.noteSeen(fresh.version)
    const merged: Record<string, unknown> = { ...this.observed }
    for (const [key, value] of Object.entries(fresh)) {
      if (key === 'labels') continue
      if (value !== undefined) merged[key] = value
    }
    if (sandbox.labels !== undefined && sandbox.labels !== null) merged['labels'] = fresh.labels
    // A carried SSH gateway replaces the handle's even when it reads as none
    // (a blank host, port 0), as Python and Go take it: decided by the wire
    // field's presence, then the normalised value.
    if (sandbox.ssh_gateway_host !== undefined && sandbox.ssh_gateway_host !== null) merged['sshGatewayHost'] = fresh.sshGatewayHost
    if (sandbox.ssh_gateway_port !== undefined && sandbox.ssh_gateway_port !== null) merged['sshGatewayPort'] = fresh.sshGatewayPort
    // Likewise a carried GPU type, an empty one (no type) included.
    if (sandbox.gpu_type !== undefined && sandbox.gpu_type !== null) merged['gpuType'] = fresh.gpuType
    merged['state'] = fresh.state
    merged['rawState'] = fresh.rawState
    // The API sends `error` on every item, null when no failure is recorded,
    // describing the current state: carried (a string or null) it replaces
    // the handle's, so a null clears a stale one, as a frame without one does;
    // omitted it keeps the handle's.
    if ('error' in sandbox) merged['error'] = fresh.error
    else merged['error'] = this.observed.error
    // Each wake field the item carries replaces the handle's (a null clears
    // it); one it omits keeps the handle's. A start no longer pending, or a
    // started sandbox, has no deadline left.
    merged['startPending'] = this.observed.startPending
    merged['lastError'] = this.observed.lastError
    merged['startTimeoutAt'] = this.observed.startTimeoutAt
    if (typeof sandbox.start_pending === 'boolean') merged['startPending'] = fresh.startPending
    if (sandbox.last_error !== undefined) merged['lastError'] = fresh.lastError
    if (sandbox.start_timeout_at !== undefined) merged['startTimeoutAt'] = fresh.startTimeoutAt
    if (sandbox.start_pending === false) merged['startTimeoutAt'] = undefined
    if (fresh.state === 'started') {
      merged['startPending'] = false
      merged['startTimeoutAt'] = undefined
    }
    // Version 0: the server could not version the item, so its wake fields
    // say nothing either.
    const predates = stale || this.predatesWake(fresh.version) || fresh.version === 0
    if (predates) {
      merged['startPending'] = this.observed.startPending
      merged['startTimeoutAt'] = this.observed.startTimeoutAt
      merged['lastError'] = this.observed.lastError
    }
    // SAFETY: built from the handle's own metadata and a parsed one, key by key.
    this.observed = merged as unknown as SandboxMetadata
    // Only an item that says whether a start is pending dates the handle's.
    if (!predates && (typeof sandbox.start_pending === 'boolean' || fresh.state === 'started')) this.notePendingSeen(fresh.version)
    this.refreshToolbox(sandbox)
  }

  /** Take a validated full read's fields (a refresh). */
  private adoptRead(sandbox: SandboxDto): void {
    const observed = metadataFromSandbox(sandbox)
    const predates = this.belowSeen(observed.version) || this.predatesWake(observed.version)
    this.noteSeen(observed.version)
    const wake = predates
      ? { startPending: this.observed.startPending, startTimeoutAt: this.observed.startTimeoutAt, lastError: this.observed.lastError }
      : {}
    // A read that omits persistence, kvm or the fork origin keeps the value
    // the handle already knows; one that names a value replaces it.
    this.observed = {
      ...observed,
      ...wake,
      persistent: observed.persistent ?? this.observed.persistent,
      kvm: observed.kvm ?? this.observed.kvm,
      forkedFrom: observed.forkedFrom || this.observed.forkedFrom,
    }
    if (!predates) this.notePendingSeen(observed.version)
    this.refreshToolbox(sandbox)
  }

  /** Whether an observation is older than one the handle has already seen: its wake fields are out of date. */
  private belowSeen(version: number | undefined): boolean {
    return version !== undefined && version < this.seenVersion
  }

  private noteSeen(version: number | undefined): void {
    if (version !== undefined && version > this.seenVersion) this.seenVersion = version
  }

  private notePendingSeen(version: number | undefined): void {
    this.pendingSeenAt = this.observed.startPending === true ? version : undefined
  }

  /**
   * Whether an observation at `version` is older than the latest wake or
   * stop the handle accepted, or carries no version once one is known: it
   * says nothing of whether a wake is pending. Against a server that sends
   * no versions, every observation counts.
   */
  private predatesWake(version: number | undefined): boolean {
    const latest = Math.max(this.wakeVersion ?? -1, this.stopVersion ?? -1)
    return latest >= 0 && (version === undefined || version < latest)
  }

  private refreshToolbox(sandbox: SandboxDto): void {
    if (this.explicitToolboxUrl) return
    const resolved = scopedToolboxUrl(sandbox.toolbox_proxy_url ?? sandbox.toolboxProxyUrl, this.id, undefined)
    if (!resolved || resolved === this.toolboxProxyUrl) return
    this.toolboxProxyUrlValue = resolved
    this.toolboxTransport = this.createToolboxTransport(resolved)
    this.fsNamespace = undefined
    this.gitNamespace = undefined
    this.processNamespace = undefined
    this.interpreterNamespace = undefined
    this.ptyNamespace = undefined
    this.computerUseNamespace = undefined
    this.dockerNamespace = undefined
    this.portsNamespace = undefined
    this.volumesNamespace = undefined
  }

  private requireToolbox(): HttpTransport {
    if (!this.toolboxTransport) throw badRequest('sandbox handle has no toolbox URL; fetch the sandbox with get(id) (or pass toolboxUrl)')
    return this.toolboxTransport
  }

  private requireApiForPresignedUrls(): AxiosInstance {
    if (!this.api) throw createDaytonaError('API is not available for pre-signed file URLs', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    return this.api
  }

  private assertScopedToolboxUrlForPresignedUrls(): void {
    if (this.usesDirectToolboxUrlForPresignedUrls()) {
      throw unsupportedOperationError(UNSCOPED_TOOLBOX_PRESIGNED_FILE_URLS_MESSAGE)
    }
  }

  private usesDirectToolboxUrlForPresignedUrls(): boolean {
    if (this.explicitToolboxUrl === undefined) return false
    return !isScopedProxyToolboxUrl(this.explicitToolboxUrl, this.id)
  }

  // `method` is `GET` for a
  // download link and `POST` for an upload link; `expiresAt` is RFC 3339 and is
  // bounded by the caller (`SIGNED_FILE_MAX_TTL_SECONDS`) before this runs.
  private async signFileUrl(method: 'GET' | 'POST', path: string, expiresAt: string): Promise<SignedFileUrl> {
    this.assertScopedToolboxUrlForPresignedUrls()
    const body: api.SignFileUrlRequest = { method, path, expires_at: expiresAt }
    const response = await this.requireApiForPresignedUrls().post<api.SignedFileUrlResponse>(
      `/sandboxes/${strictUriEncode(this.id)}/files/sign`,
      body,
    )
    return readSignedFileUrl(response.data)
  }

  /**
   * Rotate the sandbox's signing key: every pre-signed URL minted so far stops
   * working within ~30 s; new URLs from presignedDownloadUrl/UploadUrl use the
   * new key. The key itself is never returned.
   */
  public async rotateSigningKey(): Promise<void> {
    // The same toolbox URL requirement applies to signing and rotation.
    // Refuse an unsupported URL before sending the request.
    this.assertScopedToolboxUrlForPresignedUrls()
    await this.requireApiForPresignedUrls().post(
      `/sandboxes/${strictUriEncode(this.id)}/signing-key/rotate`,
    )
  }

  /** Read the class from the server once if this handle has none yet. */
  private async loadSandboxClass(): Promise<SandboxClass | 'unknown' | undefined> {
    if (this.sandboxClass === undefined) await this.refreshData()
    return this.sandboxClass
  }

  /** The class `fork()` needs: one of {@link FORKABLE_CLASSES}, else refused rather than guessed as `linux`. */
  private async requireSandboxClass(): Promise<ForkableClass> {
    const sandboxClass = await this.loadSandboxClass()
    if (isForkableClass(sandboxClass)) return sandboxClass
    throw unsupportedOperationError(`unsupported sandbox class ${this.rawSandboxClass ?? '(none)'}`)
  }

  /**
   * Mint a scoped, short-lived access token for THIS sandbox.
   *
   * The token authorizes sandbox services (toolbox, SSH, desktop,
   * private previews) and the self-service API routes, for exactly the
   * granted operations and ports — hand it to a collaborator, a CI job, or a
   * browser instead of a project API key. It expires at `expiresAt`, cannot be
   * refreshed, and can never mint further credentials; mint a fresh one here
   * instead. An unknown operation or an over-cap `ttlSeconds` is a 400, never a
   * silent narrowing.
   */
  public async createAccessToken(options: CreateAccessTokenOptions = {}): Promise<SandboxAccessToken> {
    return this.auth.createAccessToken(options)
  }

  /** `startTimeoutAt` is the queue deadline the accepted wake answered with, which a `QueueTimeoutError` names. */
  private async waitForState(states: readonly EngineWaitState[], options: SandboxStateWaitOptions = {}, startTimeoutAt?: string): Promise<void> {
    this.httpOptions?.ensureOpen?.()
    try {
      await waitForSandboxState({
        id: this.id,
        region: this.region,
        hub: this._hub,
        read: async (timeoutMs, wait, requestDeadline, exact) => {
          const seen = await this.refreshDataWithin(timeoutMs, wait, requestDeadline, exact, options.wake?.fence) ?? this.observed
          return {
            state: seen.state ?? 'unknown',
            rawState: seen.rawState ?? '',
            reason: seen.error,
            startPending: seen.startPending,
            lastError: seen.lastError,
            version: seen.version,
          }
        },
        current: () => ({ state: this.state ?? 'unknown', rawState: this.rawState ?? '', reason: this.error }),
        observe: (outcome) => {
          this.observed.state = outcome.state
          // A frame without a status leaves the wire status unknown (never '').
          this.observed.rawState = outcome.rawState || undefined
          // The observation's error message, verbatim: none means the sandbox
          // has none, so it clears the handle's.
          this.observed.error = outcome.reason
          const stale = this.belowSeen(outcome.version)
          this.noteSeen(outcome.version)
          if (stale || this.predatesWake(outcome.version)) return
          // A frame carries the wake fields only when the server sends them; a
          // started sandbox has no start pending, whatever the frame says.
          const startPending = outcome.state === 'started' ? false : outcome.startPending
          if (startPending !== undefined) this.observed.startPending = startPending
          if (startPending === false) this.observed.startTimeoutAt = undefined
          // A frame's explicit null clears it; a frame without the field keeps it.
          if (outcome.lastError !== undefined || outcome.lastErrorSent === true) this.observed.lastError = outcome.lastError
          if (startPending !== undefined) this.notePendingSeen(outcome.version)
        },
        adopt: (detail) => { this.adoptBatchItem(detail) },
        adoptRead: (detail) => { this.adoptRead(detail) },
        api: this.api,
        closed: this.httpOptions?.closed,
      }, states, options)
    } catch (error) {
      const operation = options.operation
      if (error instanceof QueueTimeoutError) {
        // The timeout of a wake older than the handle's latest wake or stop
        // ends this call only: the newer one's fields stay. Without a version,
        // the fence bounds how old the observation can be. One older than an
        // observation the handle took leaves the newer one's fields too.
        const seenAt = observationVersion(error)
        if (!this.predatesWake(seenAt ?? options.wake?.fence) && !this.belowSeen(seenAt)) {
          this.observed.startPending = false
          this.observed.startTimeoutAt = undefined
          // The observation's own last_error, an explicit none included;
          // one that left it out leaves the queue timeout's code.
          const named = observedLastError(error)
          if (named !== undefined) this.observed.lastError = named ?? undefined
          else this.observed.lastError ??= 'QUEUE_TIMEOUT'
        }
        throw new QueueTimeoutError(this.id, error.state, { rawState: error.rawState, reason: error.reason, operation: error.operation ?? operation, timeoutAt: error.timeoutAt ?? startTimeoutAt })
      }
      // Built anew: the events hub can hand one error to several waits.
      if (operation === undefined || !(error instanceof SandboxTerminalStateError) || error.operation !== undefined) throw error
      throw new SandboxTerminalStateError(this.id, error.state, { rawState: error.rawState, reason: error.reason, operation })
    }
  }

  /**
   * POST a start, resume or restart, with `{ queue_timeout_seconds }` only
   * when the caller passed it, and take what the answer says about the wake.
   * An answer that breaks `expected` throws before the handle takes any of it;
   * one versioned below the latest wake or stop the handle accepted, or below
   * the latest version it observed (a late answer), leaves the handle's wake fields alone, as does an unversioned
   * one to a wake sent before the handle's latest accepted stop.
   */
  private async postWake(verb: 'start' | 'resume' | 'restart', queueTimeoutSeconds: number | undefined, expected?: ResponseFields): Promise<{ readonly data: unknown; readonly accepted: WakeAccepted }> {
    // SAFETY: the callers checked `this.api`.
    const http = this.api as AxiosInstance
    const id = strictUriEncode(this.id)
    const path = verb === 'start' ? `/sandboxes/${id}/start` : verb === 'resume' ? `/sandboxes/${id}/resume` : `/sandboxes/${id}/restart`
    const submitted = ++this.submissions
    const r = queueTimeoutSeconds === undefined ? await http.post(path) : await http.post(path, { queue_timeout_seconds: queueTimeoutSeconds })
    this.learnEventDestination(eventDestinationFromHeaders(r.headers))
    if (expected !== undefined) checkResponse(r.data, expected, verb)
    const accepted = wakeAccepted(r.data)
    // Below a version the handle has observed, the answer is a late one
    // too: the handle has seen what became of that start (the wait still
    // fences at its version).
    if (accepted.version !== undefined && accepted.version >= Math.max(this.wakeVersion ?? -1, this.stopVersion ?? -1, this.seenVersion)) {
      // A wake the server versioned clears the last one's outcome.
      this.wakeGeneration++
      this.wakeVersion = accepted.version
      this.observed.startPending = accepted.startPending ?? true
      this.observed.startTimeoutAt = accepted.startTimeoutAt
      this.observed.lastError = undefined
      this.notePendingSeen(accepted.version)
    } else if (accepted.version === undefined && submitted > this.stopSubmitted && (accepted.startPending !== undefined || accepted.startTimeoutAt !== undefined)) {
      // An unversioned answer that names the wake is still this wake's: its
      // fields replace the last one's outcome, with no version to fence on,
      // unless a stop was sent after the wake (the answer is a late one).
      this.wakeGeneration++
      this.observed.startPending = accepted.startPending ?? true
      this.observed.startTimeoutAt = accepted.startPending === false ? undefined : accepted.startTimeoutAt
      this.observed.lastError = undefined
      this.notePendingSeen(undefined)
    }
    return { data: r.data, accepted }
  }

  /**
   * Cold start a stopped or paused sandbox from disk and wait until it is started.
   * Starting a paused sandbox discards its saved memory and running processes;
   * use `resume()` instead to preserve them.
   * Sends a start request immediately, without first reading the sandbox,
   * regardless of cached state. The API decides whether a running or
   * transitioning sandbox can start; its typed refusal propagates unchanged.
   * HTTP 503 (any code, the platform's "no runner free right now") and 429
   * except `LIMIT_EXCEEDED` retry within `timeoutSeconds` (default 60), each
   * attempt with the same `queueTimeoutSeconds` body. Zero or above the timer
   * maximum leaves both retries and readiness unlimited. Only refused
   * attempts and retry pauses reduce the readiness budget; the accepted
   * POST's duration does not. A body/header retry hint wins; otherwise pauses
   * double from 1 to at most 10 seconds. Other errors propagate. An admitted
   * POST keeps its normal request deadline and actual outcome even when the
   * budget expires.
   *
   * An accepted start waits on the platform for capacity, up to
   * `queueTimeoutSeconds` (sent only when passed; the server's default is one
   * day, capped by the deployment). When no runner takes it in time the call
   * throws `QueueTimeoutError` (`operation: 'start'`, `timeoutAt` the
   * deadline) and the sandbox is `stopped` again with its data intact. While
   * the start is pending, `stop()` cancels it. `timeoutSeconds` (default 60;
   * `0`, or a value above about 24.8 days, = no deadline) is only this call's
   * wait: when it runs out first the call throws `RequestTimeoutError` (`sandbox
   * <id> is still waiting to start; it will start when capacity frees up, or
   * call stop() to cancel`), and the start goes on server-side. Closing the
   * client or abandoning the call never cancels it.
   *
   * The wait after acceptance is the wait every call makes (the README's "How
   * waits work"), with one difference: a state the events stream held from
   * before the accepted start decides nothing. A fresh target event needs no
   * read except on macOS. A sandbox back at rest with no start pending (a start
   * that ended without running it for another reason) throws
   * `SandboxTerminalStateError` with the sandbox's error. With a server that
   * does not version its answer, a `started` the stream already held ends the
   * wait only once the snapshot of a fresh subscribe (or a live event) shows
   * it, and a sandbox that stays `stopped` or `paused` runs the budget out.
   *
   * A stopped or paused macOS sandbox starts with its disk and size on any Mac of the
   * organization (the handle reads the sandbox once more after the events
   * stream reports `started`, while budget remains, for its boot mode and
   * reservation; a failed read keeps the observed success). Other fields,
   * `startedAt`, `spotEvictedAt` and the lifecycle-policy deadlines included,
   * are as of the last read. After a start on a different Mac, iCloud asks the user to sign in again. It throws `ConflictError` with `DISK_NOT_READY` while its
   * disk is not ready yet (retry later), `NO_FREE_SLOT` when no Mac of the
   * organization has space for its size, `MAC_DISK_FULL` when the Mac with
   * space is low on free disk space, and `NO_ACTIVE_RESERVATION` when the
   * organization has no Mac reservation in the region and auto-reserve is off.
   * When the organization has no Mac reservation in the region and
   * auto-reserve is on, the start buys one, so it can fail as a create that
   * buys one does:
   * `LimitExceededError` with `limit === 'max_mac_reservations'` at the
   * organization's Mac reservation limit, `AUTO_RESERVE_LIMIT_REACHED`,
   * `NO_MAC_AVAILABLE`, `INSUFFICIENT_BALANCE` or `CHARGE_FAILED`.
   */
  public async start(options: WakeOptions = {}): Promise<void> {
    assertKnownOptions('WakeOptions', options, WAKE_KEYS)
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
    const queueTimeoutSeconds = checkedQueueTimeoutSeconds(options.queueTimeoutSeconds)
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    refuseUnreadableId(this.id)
    const budget = new SandboxCapacityBudget(timeoutSeconds)
    // Every attempt carries the same body; the accepted one arms the fence.
    const { accepted } = await budget.submit(this.api, () => this.postWake('start', queueTimeoutSeconds))
    // A macOS start can change the boot mode and the reservation: one read
    // after the events report fills them in.
    await this.waitForState(['started'], {
      timeoutSeconds: budget.remainingSeconds(),
      deadline: budget.deadline,
      confirmHeld: true,
      readAfterTarget: () => this.sandboxClass === 'macos',
      operation: 'start',
      wake: accepted.version === undefined ? undefined : { fence: accepted.version },
    }, accepted.startTimeoutAt)
  }

  /**
   * Stop the sandbox and wait until it is stopped. While it is stopped, toolbox
   * calls (process, files, git, …) and its preview URLs answer
   * `SandboxNotRunningError` (409, `SANDBOX_NOT_RUNNING`); `start()` it first.
   * Stop requires persistence and is unavailable on GPU. Disk survives
   * stop/start; memory and running processes do not. The API decides support.
   *
   * Stop also cancels a start, resume or restart that is still pending
   * (waiting for capacity): the sandbox returns to its resting state
   * (`stopped`, or `paused` for a pending resume) with its data kept. When
   * the API answers that the sandbox rests `paused` (a resume no runner had
   * taken yet), the wait ends at `paused` instead of `stopped`.
   * Closing the client, abandoning a call or timing out its wait never
   * cancels anything server-side; `stop()` is the way to.
   */
  public async stop(options: LifecycleWaitOptions = {}): Promise<void> {
    assertKnownOptions('LifecycleWaitOptions', options, LIFECYCLE_WAIT_KEYS)
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    refuseUnreadableId(this.id)
    // Numbered when sent, but a refused stop cancels nothing: only an
    // accepted one makes the answer to a wake sent before it a late one.
    const sent = ++this.submissions
    const r = await this.api.post(`/sandboxes/${strictUriEncode(this.id)}/stop`)
    this.stopSubmitted = Math.max(this.stopSubmitted, sent)
    this.learnEventDestination(eventDestinationFromHeaders(r.headers))
    // An accepted stop leaves no wake pending, whatever the reads say, and
    // however its wait ends, unless a newer wake is accepted: its fields stay.
    // With both versions known, a wake versioned above the stop's is newer,
    // whether the handle took it before the stop's answer arrived or while
    // the stop waited (a late 202 to a wake sent before the stop is not);
    // otherwise any wake the handle took while the stop waited is.
    const generation = this.wakeGeneration
    const stopVersion = wakeAccepted(r.data).version
    const newerWake = (): boolean => stopVersion !== undefined && this.wakeVersion !== undefined && this.wakeVersion > stopVersion
    const wakeAcceptedSince = (): boolean => {
      if (newerWake()) return true
      if (this.wakeGeneration === generation) return false
      return stopVersion === undefined || this.wakeVersion === undefined
    }
    // A pending start the handle saw at a version above the stop's is
    // another caller's wake, accepted after the stop.
    const newerPendingSeen = (): boolean => stopVersion !== undefined && this.observed.startPending === true && this.pendingSeenAt !== undefined && this.pendingSeenAt > stopVersion
    const clearPending = (): void => {
      this.observed.startPending = false
      this.observed.startTimeoutAt = undefined
      this.pendingSeenAt = undefined
    }
    if (!newerWake()) clearPending()
    if (stopVersion !== undefined) this.stopVersion = Math.max(this.stopVersion ?? -1, stopVersion)
    try {
      // A 202 with `paused`: the stop cancelled a resume no runner had taken,
      // and the sandbox rests paused.
      await this.waitForState([stopAnswerStatus(r.data) === 'paused' ? 'paused' : 'stopped'], { timeoutSeconds, operation: 'stop' })
    } finally {
      if (!wakeAcceptedSince() && !newerPendingSeen()) clearPending()
    }
  }

  /**
   * Pause the sandbox with its memory and wait until it is paused.
   * A return to started means the pause failed; this then throws
   * `SandboxTerminalStateError` once that state is confirmed (see the README's
   * "How waits work"; without the events stream, up to one 30-second held read
   * later). A paused macOS sandbox keeps
   * its memory on its Mac. With auto-renew on, it keeps its reservation
   * renewing; otherwise the sandbox is stopped, with its disk, before the
   * reservation ends. Only a persistent sandbox can pause (`persistent: true`
   * on create); on one that is not, the API throws `ConflictError` (409).
   */
  public async pause(options: LifecycleWaitOptions = {}): Promise<void> {
    assertKnownOptions('LifecycleWaitOptions', options, LIFECYCLE_WAIT_KEYS)
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    refuseUnreadableId(this.id)
    const r = await this.api.post(`/sandboxes/${strictUriEncode(this.id)}/pause`)
    this.learnEventDestination(eventDestinationFromHeaders(r.headers))
    await this.waitForState(['paused'], { timeoutSeconds, terminalStates: PAUSE_TERMINAL_STATES, operation: 'pause' })
  }

  /**
   * Resume a paused sandbox with its saved memory and running processes, and
   * wait until it is started. Unlike `start()`, this does not cold boot from disk.
   * The resume waits for capacity on the platform as {@link start} describes:
   * `queueTimeoutSeconds` bounds that wait (server default one day), a resume
   * no runner took in time throws `QueueTimeoutError` (`operation: 'resume'`)
   * with the sandbox `paused` again and its memory kept, `stop()` cancels a
   * pending resume, and a `timeoutSeconds` that runs out first throws
   * `RequestTimeoutError` while the resume goes on server-side. Capacity
   * refusals retry with the same policy as {@link start}: refused attempts and
   * pauses reduce readiness, 0 leaves both retries and readiness unlimited,
   * and an admitted POST is not cancelled when the budget expires. A return
   * to stopped means the resume failed; this then throws
   * `SandboxTerminalStateError`. A macOS sandbox is read once more after the
   * events stream reports `started`, while budget remains, for its boot mode
   * and reservation; a failed read keeps the observed success. Other fields,
   * `startedAt`, `spotEvictedAt` and the lifecycle-policy deadlines included,
   * are as of the last read.
   *
   * Whether the sandbox can resume is the API's decision; a refusal surfaces
   * as its typed error. A sandbox that is not paused, or whose saved state is
   * unavailable, throws `ConflictError` with `CONFLICT`, and a sandbox class
   * that cannot resume throws `NotSupportedForClassError`
   * (`NOT_SUPPORTED_FOR_CLASS`). A paused macOS sandbox whose Mac reservation
   * is ending throws `ConflictError` with `NO_ACTIVE_RESERVATION`: its memory
   * is on that Mac, so another reservation cannot take it over. The sandbox
   * is stopped with its disk when the reservation ends, and `start()` can then
   * start it under another reservation. A suspended organization throws
   * `OrgSuspendedError`, a project at its monthly budget
   * `ProjectBudgetExceededError`, and a resume the platform cannot take now
   * `ServiceUnavailableError`.
   */
  public async resume(options: WakeOptions = {}): Promise<void> {
    assertKnownOptions('WakeOptions', options, WAKE_KEYS)
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
    const queueTimeoutSeconds = checkedQueueTimeoutSeconds(options.queueTimeoutSeconds)
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    refuseUnreadableId(this.id)
    const budget = new SandboxCapacityBudget(timeoutSeconds)
    const { accepted } = await budget.submit(this.api, () => this.postWake('resume', queueTimeoutSeconds))
    // Asked when the events report arrives: a handle built from an id alone
    // learns its class only from a read during the wait.
    await this.waitForState(['started'], {
      timeoutSeconds: budget.remainingSeconds(),
      deadline: budget.deadline,
      terminalStates: RESUME_TERMINAL_STATES,
      readAfterTarget: () => this.sandboxClass === 'macos',
      operation: 'resume',
      // Fenced, its reads are unheld: a hold for `running` is not released by
      // the return to `paused` that ends a resume no runner took.
      wake: accepted.version === undefined ? undefined : { fence: accepted.version },
    }, accepted.startTimeoutAt)
  }

  /**
   * Restart a running sandbox and wait until it is up again.
   *
   * A persistent Linux or Windows sandbox stops, keeping its disk, then starts
   * again, and the wait ends when it is `started` again. A GPU sandbox that
   * runs in a virtual machine reboots in place instead, keeping its GPUs,
   * address and disk: it stays `started` throughout, and the wait ends once
   * its toolbox answers again (the sandbox's own setup, such as its user and
   * environment, may still be finishing for a moment). Either way running
   * processes and memory are not kept. `timeoutSeconds` is the wait budget,
   * counted from the restart's acceptance (default 60; `0`, or a value above
   * about 24.8 days, = no deadline); there is no option to return without
   * waiting.
   *
   * The start after the stop waits for capacity on the platform as
   * {@link start} describes: `queueTimeoutSeconds` bounds that wait (server
   * default one day), a start no runner took in time throws
   * `QueueTimeoutError` (`operation: 'restart'`) with the sandbox `stopped`
   * and its disk kept, `stop()` cancels the pending start, and a
   * `timeoutSeconds` that runs out first throws `RequestTimeoutError` while the
   * restart goes on server-side. When the server versions its answer, every
   * step below ignores the observations from before the restart (so the
   * `started` before it never ends a step, and one the first step sees is the
   * restarted sandbox), a sandbox at rest with the start still pending keeps
   * a step waiting, and one at rest with the start over ends the wait
   * (`QueueTimeoutError` for a queue timeout, else
   * `SandboxTerminalStateError`).
   *
   * The API's answer says which restart it is: `running` for a reboot in
   * place, `stopping` (or any other status) for a stop and a start. For a
   * reboot in place the wait asks the sandbox's toolbox for its version, at
   * most every half second; an answer that fails transiently (no response, a
   * client timeout, HTTP 429 other than `LIMIT_EXCEEDED`, a 5xx other than
   * 501: the rebooting guest) is asked again with back-off within the budget,
   * and the timeout (`RequestTimeoutError`) then carries the last failure as
   * its `cause`. A toolbox that answers that the sandbox is not running
   * (`SandboxNotRunningError`) or that it failed to start
   * (`SandboxStartFailedError`, the answer after a reboot that failed) ends
   * the wait with one read of the sandbox: a state other than `started`
   * (`error` after a failed reboot) throws `SandboxTerminalStateError` with
   * the sandbox's reason, else the toolbox's error is thrown. A read older
   * than the restart's answer (below its `version`) or than one the handle
   * already took (below the highest version it has seen) decides nothing and
   * is not taken: the toolbox is asked again within the budget, and the timeout
   * then carries the toolbox's answer as its `cause`. Any other failure is thrown at once. A handle with no toolbox URL
   * (one built from an id) reads the sandbox once first.
   *
   * For a stop and a start, the wait counts `started` only after it has seen
   * the sandbox leave it (`stopping`, `stopped` or a start state), so the
   * `started` before the
   * restart never ends it. Each step waits as the README's "How waits work"
   * describes: a terminal report is confirmed by one read only while budget
   * remains, and with the budget spent, or when that read fails, the reported
   * state is thrown; a target state the events stream already held when a step
   * began (possibly from before the restart) counts only once a fresh snapshot
   * shows it. A confirming read can also refute the report (it shows a state
   * the step goes on through): the step keeps waiting, and a report the stream
   * keeps repeating is read again on the back-off the README describes.
   * Refused credentials (`AuthenticationError`, `ForbiddenError`; the events
   * stream's own refusals as `wait()` describes), a closed client
   * (`ClientClosedError`), a missing sandbox (`NotFoundError`, as `wait()`
   * describes), a response that breaks the API contract (`BadRequestError`)
   * and an unexpected error that is not a `DaytonaError` end the wait with
   * their own error instead, with one exception: when the events stream
   * reported `destroyed` and the confirming read no longer finds the sandbox,
   * that confirms the report and `SandboxTerminalStateError` is thrown. (A
   * missing sandbox a batched read finds with no stream is `NotFoundError`;
   * only `delete()` takes it as done.)
   *
   * Reaching `error`, `destroying` or `destroyed` throws `SandboxTerminalStateError`; so
   * does a return to `stopped` or `paused` once the wait has seen the start
   * begin. The wait runs out (`RequestTimeoutError`) when the start after the
   * stop is refused, or fails before the wait sees it begin, and the sandbox
   * stays `stopped` (the reason is in `error`), and when the sandbox stops and
   * starts again between two of the wait's observations (reads or events).
   * Reads are not always in order: a read that shows a start state before the
   * stop can let the `started` before the restart end the wait.
   *
   * Whether the sandbox can restart is the API's decision; a refusal surfaces
   * as its typed error: a sandbox class that cannot restart (macOS, or a GPU
   * sandbox that does not run in a virtual machine) throws
   * `NotSupportedForClassError` (`NOT_SUPPORTED_FOR_CLASS`), a sandbox that is
   * not persistent, not running or already restarting `ConflictError`
   * (`CONFLICT`), a suspended organization `OrgSuspendedError`, a project at
   * its monthly budget `ProjectBudgetExceededError`. `ServiceUnavailableError`
   * (503) means the platform could not start the restart or, for a GPU
   * sandbox, that a restart is still under way: check the sandbox (its
   * toolbox answers again once the reboot is done) before retrying, since a
   * retry reboots it again. An answer without a
   * `status` string throws `BadRequestError` (source `SDK`) with nothing
   * waited for.
   */
  public async restart(options: WakeOptions = {}): Promise<void> {
    assertKnownOptions('WakeOptions', options, WAKE_KEYS)
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
    const queueTimeoutSeconds = checkedQueueTimeoutSeconds(options.queueTimeoutSeconds)
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    refuseUnreadableId(this.id)
    const { data, accepted } = await this.postWake('restart', queueTimeoutSeconds, RESTART_ACCEPTED)
    // SAFETY: postWake checked `data` against RESTART_ACCEPTED.
    const { status } = data as { status: string }
    // The budget counts from acceptance, as for the other lifecycle verbs.
    const deadline = waitDeadline(timeoutSeconds)
    if (status === RESTART_IN_PLACE_STATUS) {
      await this.awaitRebootedToolbox(deadline, accepted.version)
      return
    }
    // Every step judges observations against the answer's version, when it
    // carries one: older ones (the `started` before the restart among them)
    // decide nothing.
    const wake = accepted.version === undefined ? undefined : { fence: accepted.version }
    const remainingSeconds = (): number => {
      if (deadline === undefined) return 0
      const left = (deadline - Date.now()) / 1000
      if (left <= 0) {
        if (wake !== undefined) throw wakeTimedOut(this.id)
        throw new RequestTimeoutError('sandbox failed to reach the requested state before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK' })
      }
      return left
    }
    const step = { creatingTarget: true, confirmHeld: true, operation: 'restart', wake } as const
    // The events hub may hold a state from before the restart (its `started`
    // above all): a target it held when a step registered counts once the
    // snapshot answering a fresh subscribe shows it; a frame received since
    // needs no confirmation. With the fence, a `started` it lets through is
    // the restarted sandbox.
    // An unversioned `started` (a server mid-rollout) may be the one before
    // the restart: only one at a known version at or above the fence counts.
    const leftStarted: readonly EngineWaitState[] = wake === undefined ? RESTART_LEFT_STARTED_STATES : [...RESTART_LEFT_STARTED_STATES, 'started']
    const firstWake = wake === undefined ? undefined : { ...wake, versionedStates: new Set<SandboxState>(['started']) }
    await this.waitForState(leftStarted, { ...step, wake: firstWake, timeoutSeconds: remainingSeconds(), deadline }, accepted.startTimeoutAt)
    if (this.state === 'stopping' || this.state === 'stopped') {
      await this.waitForState(RESTART_START_STATES, { ...step, timeoutSeconds: remainingSeconds(), deadline }, accepted.startTimeoutAt)
    }
    if (this.state !== 'started') {
      // The start has begun: a return to stopped or paused is its failure.
      await this.waitForState(['started'], { ...step, timeoutSeconds: remainingSeconds(), deadline, terminalStates: RESTART_START_TERMINAL_STATES }, accepted.startTimeoutAt)
    }
  }

  /**
   * The wait of a restart in place: until the toolbox answers `GET /version`
   * (the API answered the restart once the old guest went down, so the next
   * answer is the rebooted guest's). `fence` is the answer's version: a read
   * of the sandbox below it, or below the highest version the handle has
   * seen, predates what the handle knows.
   */
  private async awaitRebootedToolbox(deadline: number | undefined, fence: number | undefined): Promise<void> {
    if (!this.toolboxTransport) await this.refreshDataWithin(undefined, undefined, deadline)
    const toolbox = this.requireToolbox()
    const retry = new ReadRetry(closedSignalOf(toolbox.http))
    // The toolbox's latest answer that decided nothing: a transient failure,
    // or a "not running" whose read was too old to decide. A timeout carries it.
    let last: DaytonaError | undefined
    for (;;) {
      const probeStarted = Date.now()
      // The probe ends by the deadline, so an answer never arrives after it;
      // less than a millisecond left sends none (axios reads 0 as no timeout).
      const timeout = deadline === undefined ? RESTART_PROBE_TIMEOUT_MS : Math.min(RESTART_PROBE_TIMEOUT_MS, Math.floor(deadline - probeStarted))
      if (timeout < 1) throw waitTimedOut(last)
      try {
        await toolbox.get('/version', { timeout })
        return
      } catch (error) {
        if (error instanceof SandboxNotRunningError || error instanceof SandboxStartFailedError) {
          // A read older than the restart's answer, or than one the handle
          // took, is no answer: the handle takes none of it and the toolbox
          // is asked again within the budget.
          const fencedAt = Math.max(fence ?? 0, this.seenVersion)
          const old = await this.refreshDataWithin(undefined, undefined, deadline, false, fencedAt > 0 ? fencedAt : undefined)
          if (old !== undefined) {
            last = error
            const next = probeStarted + RESTART_PROBE_INTERVAL_MS
            const wakeAt = deadline === undefined ? next : Math.min(next, deadline)
            await retry.sleepUntil(wakeAt)
            continue
          }
          if (this.state !== 'started') {
            throw new SandboxTerminalStateError(this.id, this.state, { rawState: this.rawState || undefined, reason: this.error, operation: 'restart' })
          }
          throw error
        }
        if (error instanceof ClientTimeoutError && deadline !== undefined && Date.now() >= deadline) throw waitTimedOut(error)
        if (!retry.note(error)) throw error
        last = retry.lastError
      }
      await retry.pause(deadline, probeStarted + RESTART_PROBE_INTERVAL_MS)
    }
  }

  /**
   * Fork this sandbox and return the fork handle. Only a persistent sandbox
   * (`persistent: true` on create) without attached volumes can be forked;
   * otherwise the API throws `ConflictError` (409).
   *
   * By default the fork continues from the source's memory (running processes
   * included). `memory: false` copies only the disk, after which the fork boots
   * fresh. A stopped Linux or macOS sandbox is always forked
   * disk-only. Only a fork of a RUNNING sandbox is started automatically; a
   * fork of a paused source rests `paused` (memory fork, call `resume()`) or
   * `stopped` (`memory: false`), and a fork of a stopped source rests
   * `stopped` — call `start()` on those.
   *
   * A macOS fork copies the disk only: omit `memory` or pass `memory: false`
   * (`memory: true` is refused with `NOT_SUPPORTED_FOR_CLASS`). A fork of a
   * running macOS sandbox boots with a fresh machine identity; a fork of a
   * paused or stopped one rests `stopped`. A macOS fork answers
   * `DISK_NOT_READY` while the source's disk is not ready yet; retry later.
   * A Windows fork always copies memory, so its source must be running or
   * paused: a stopped one throws `ConflictError` (409). `memory: false`, or a
   * fork the API does not support for the sandbox, throws
   * `NotSupportedForClassError` (409). An organization without Windows access
   * gets `FeatureNotEnabledError` (403).
   *
   * `waitSeconds` defaults to 60; 0 returns at acceptance without any GET,
   * and a value above about 24.8 days waits without a deadline. A running
   * source's fork waits for `started`, past a macOS fork's temporary `stopped`
   * state while the source releases its disk. A paused or stopped macOS
   * source's fork waits for `stopped`; Linux uses the resting states above.
   * A fork that waits reads its source just before the request; a source read
   * while it moves (`queued`, `creating` or `starting` toward `started`,
   * `pausing` toward `paused`, `stopping` toward `stopped`) counts as the
   * state it moves to, since the API forks it from there, and a source read as
   * `unknown`, `error`, `destroying` or `destroyed` waits for the first of
   * `started`, `paused` and `stopped`.
   * Like `create()`, the wait returns the handle when its budget expires or
   * the fork fails: even the default 60 seconds may return a not-yet-started
   * handle. Check the returned handle's `state`.
   *
   * While the source is still starting, stopping or pausing, submission retries
   * `SANDBOX_TRANSITION_IN_PROGRESS` (409) for up to 30 seconds. Other conflicts
   * are raised immediately; the readiness budget starts after acceptance.
   */
  public async fork(options: ForkOptions = {}): Promise<Sandbox> {
    assertKnownOptions('ForkOptions', options, FORK_KEYS, { ...RENAMED_OPTIONS, timeout: 'waitSeconds' })
    // Each option is read once, into a copy (a null waitSeconds stays in it).
    options = withoutNullOptions(options, FORK_KEYS)
    // A null waitSeconds is refused, as Python refuses None.
    const waitSeconds = optionalSeconds('waitSeconds', options.waitSeconds) ?? 60
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    // Every argument is checked before any request (the class read included), as in Python.
    const body: api.ForkRequest = {}
    if (options.name !== undefined) {
      if (typeof options.name !== 'string' || isBlank(options.name)) throw badRequest('fork name must be a non-empty string when given')
      if (hasLoneSurrogate(options.name)) throw badRequest('fork name must not contain a lone surrogate')
      body.name = options.name
    }
    if (options.memory !== undefined) {
      if (typeof options.memory !== 'boolean') throw badRequest('fork memory must be a boolean')
      body.memory = options.memory
    }
    if (options.autoDelete !== undefined && typeof options.autoDelete !== 'boolean') throw badRequest('autoDelete must be a boolean')
    const key = options.idempotencyKey === undefined ? undefined : idempotencyKeyText(options.idempotencyKey)
    // The preflight of every lifecycle call: an id no request can carry, or a
    // well-formed id of another kind, is refused before the source is read.
    refuseUnreadableId(this.id)
    const sourcePersistent = this.persistent
    // waitSeconds 0 is one request, as for create: the route is the same for
    // every class, so an unknown class is not read first; the fork then carries
    // the source's class only when this handle knows it.
    if (waitSeconds > 0) {
      const classWasKnown = this.sandboxClass !== undefined
      await this.requireSandboxClass()
      // Loading an unknown class already fetched the source state; a known
      // source needs exactly one fresh observation before the POST.
      if (classWasKnown) await this.refreshData()
      if (!isForkableClass(this.sandboxClass)) {
        throw unsupportedOperationError(`unsupported sandbox class ${this.rawSandboxClass ?? '(none)'}`)
      }
    }
    const sandboxClass = this.sandboxClass
    const rawSandboxClass = this.rawSandboxClass
    let persistent = this.persistent ?? sourcePersistent
    let sourceState = this.state
    let attempts = 0
    const http = this.api
    const config = { headers: { 'Idempotency-Key': key ?? randomIdempotencyKey() } }
    const response = await retrySandboxTransition(
      () => {
        attempts++
        return http.post<api.ForkResponse>(`/sandboxes/${strictUriEncode(this.id)}/fork`, body, config)
      },
      { ensureOpen: this.httpOptions?.ensureOpen, closed: this.httpOptions?.closed },
    )
    this.learnEventDestination(eventDestinationFromHeaders(response.headers))
    // Checked before the fork handle or any further request, as for a create.
    const forked = checkResponse<api.ForkResponse>(response.data, FORK_RESPONSE, 'sandbox fork')
    // An empty or blank id is no id: nothing can follow without it, as for a create.
    if (!usablePathId(forked.id)) throw badRequest('sandbox fork response is missing the sandbox id')
    const rawForkStatus: unknown = Reflect.get(forked, 'status')
    const forkStatus = typeof rawForkStatus === 'string' ? rawForkStatus : undefined
    const rawForkedFrom: unknown = Reflect.get(forked, 'forked_from')
    const forkedFrom = typeof rawForkedFrom === 'string' && rawForkedFrom !== '' ? rawForkedFrom : this.id
    const rawForkToolbox: unknown = Reflect.get(forked, 'toolbox_proxy_url')
    const forkToolbox = typeof rawForkToolbox === 'string' && rawForkToolbox !== '' ? rawForkToolbox : undefined
    // The fork's metadata comes from its detail; its toolbox from the fork
    // response, never the source's per-sandbox override.
    // 0 is one request; above the timer maximum (about 24.8 days) the fork
    // waits with no deadline, as every wait budget does.
    const waits = waitSeconds > 0
    const deadline = waitDeadline(waitSeconds)
    const fork = new Sandbox(INTERNAL, {
      sandbox: {
        sandboxId: forked.id,
        rawState: forkStatus,
        state: sandboxState(forkStatus),
        // A fork has its source's class; it names its source.
        sandboxClass,
        rawSandboxClass,
        persistent,
        forkedFrom,
        toolboxProxyUrl: scopedProxyToolboxUrl(forkToolbox, forked.id),
      },
      api: this.api,
      apiKey: this.apiKey,
      options: { toolboxUrlFromApi: true, autoDelete: options.autoDelete ?? false },
      requestTimeout: this.requestTimeout,
      httpOptions: this.httpOptions,
      hub: this._hub,
    })
    fork.learnEventDestination(eventDestinationFromHeaders(response.headers))
    // waitSeconds 0 is one request, as for create: no detail read, and a zero
    // budget never becomes an unbounded read.
    if (!waits) return fork
    try {
      // With no deadline the detail read is an ordinary request, bounded by the request timeout.
      const timeout = deadline === undefined ? this.api.defaults.timeout : boundedRequestTimeout(deadline, this.api.defaults.timeout)
      if (timeout === undefined) return fork
      if (attempts > 1) {
        // A transition refusal invalidates the source's pre-submission state.
        await this.refreshDataWithin(timeout)
        sourceState = this.state
        persistent = this.persistent ?? persistent
      }
      const remaining = deadline === undefined ? this.api.defaults.timeout : boundedRequestTimeout(deadline, this.api.defaults.timeout)
      if (remaining === undefined) return fork
      const detail = await this.api.get<api.Sandbox>(`/sandboxes/${strictUriEncode(forked.id)}`, { timeout: remaining }).then((r) => r.data)
      assertSandboxResponse(detail)
      // A detail without `forked_from` keeps the source's id the fork already names.
      const observed = metadataFromSandbox(detail)
      fork.observed = {
        ...observed,
        forkedFrom: observed.forkedFrom === undefined || observed.forkedFrom === '' ? forkedFrom : observed.forkedFrom,
        persistent: observed.persistent ?? persistent,
      }
      fork.refreshToolbox({ ...detail, toolbox_proxy_url: forkToolbox ?? detail.toolbox_proxy_url })
    } catch (error) {
      if (error instanceof DaytonaError && !(error instanceof TransferCancelledError)) return fork
      throw error
    }
    // Use the refreshed source state after a retried submission.
    const states = forkWaitStates(sourceState, sandboxClass, options.memory)
    // `timeoutSeconds: 0` is the state wait's no deadline.
    const remainingSeconds = deadline === undefined ? 0 : (deadline - Date.now()) / 1000
    if ((deadline === undefined || remainingSeconds > 0) && !states.some((state) => state === fork.state)) {
      try {
        // A macOS fork that comes up started is read once more for the boot
        // mode and the reservation, as after a start.
        await fork.waitForState(states, { timeoutSeconds: remainingSeconds, readAfterTarget: () => fork.sandboxClass === 'macos' })
      } catch (error) {
        if (!(error instanceof DaytonaError) || error instanceof TransferCancelledError) throw error
      }
    }
    return fork
  }

  /**
   * Delete the sandbox and wait until destroyed (or no longer found). Delete
   * also cancels a create that is still queued or booting, and deletes the
   * sandbox and its data even while a start or resume is pending (use
   * `stop()` to cancel only the pending start). An
   * `error` state throws {@link SandboxTerminalStateError}; one the events hub
   * reports is confirmed with one read first while the wait has budget left,
   * and a confirming read, plain or batched, that refutes it leaves the wait
   * going, the report read again on the back-off the README describes while
   * the stream repeats it; with the budget spent, or when that read fails,
   * the reported state is thrown; an `error` that a batched read made while
   * no stream can decide shows ends the wait at once. Refused credentials
   * (`AuthenticationError`, `ForbiddenError`; the events stream's own
   * refusals as `wait()` describes), a closed client (`ClientClosedError`), a
   * response that breaks the API contract (`BadRequestError`) and an
   * unexpected error that is not a `DaytonaError` end the wait with their own
   * error instead. "No longer found" is a plain read of the sandbox answering
   * 404, a complete batched read whose successful answer omits it, or the events stream's not-found, which ends the wait only when
   * the stream knew the sandbox (`was_known=true`) or this client has already
   * seen a snapshot or event of it (a not-found for an id the stream has not
   * seen yet leaves the wait to the batched reads, and one from a stream
   * chosen from an earlier API response, a learned endpoint, is no answer:
   * the sandbox is subscribed again on its region's stream first). A batched read request that fails is
   * never a missing sandbox and never completes the delete: a transient
   * failure is retried within the budget, and any other ends the wait with
   * its error (the request's own 404 as `NotSupportedError`, 501).
   * Deleting the sandbox's image or snapshot right afterwards may still be
   * refused with 409 for a while: `images.delete()` and `snapshots.delete()`
   * retry it when the API answers `SANDBOX_TRANSITION_IN_PROGRESS`, and throw a
   * plain `CONFLICT` at once.
   */
  public async delete(options: LifecycleWaitOptions = {}): Promise<void> {
    assertKnownOptions('LifecycleWaitOptions', options, LIFECYCLE_WAIT_KEYS)
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    refuseUnreadableId(this.id)
    const r = await this.api.delete(`/sandboxes/${strictUriEncode(this.id)}`)
    this.learnEventDestination(eventDestinationFromHeaders(r.headers))
    await this.waitForState(['destroyed'], { timeoutSeconds, terminalStates: ['error'], missingIsDestroyed: true, operation: 'delete' })
  }

  public async getNetworkPolicy(): Promise<NetworkPolicyInfo> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const response = await this.api.get(`/sandboxes/${pathSegment(this.id, 'sandbox id')}/network-policy`)
    return parseNetworkPolicyResponse(response)
  }

  /**
   * Replace the sandbox's whole network policy. Sending only a web proxy
   * drops `blockAll` and any allow lists. Omitting `outboundProxy` removes
   * the proxy. Omitting `outboundProxy.transparentTcp` turns off
   * transparent TCP even if you keep the proxy. Keep `blockAll: true` when
   * opting out or non-web traffic such as SSH can connect directly.
   * Turning transparent TCP on ends open connections on a running sandbox.
   * `ifMatch` is the `etag` of the last read or update.
   *
   * Updates apply asynchronously. If the API returns `NETWORK_POLICY_TRANSITION_IN_PROGRESS`,
   * wait for the sandbox transition to finish. Call {@link getNetworkPolicy} to reread
   * the policy and its ETag, then send the complete replacement with that ETag.
   */
  public async updateNetworkPolicy(
    networkPolicy: NetworkPolicyInput,
    options: IfMatchOptions,
  ): Promise<NetworkPolicyInfo> {
    assertIfMatchOptions(options)
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const response = await this.api.put(
      `/sandboxes/${pathSegment(this.id, 'sandbox id')}/network-policy`,
      serializeNetworkPolicyInput(networkPolicy),
      { headers: { 'If-Match': options.ifMatch } },
    )
    return parseNetworkPolicyResponse(response)
  }

  public async resetNetworkPolicy(options: IfMatchOptions): Promise<NetworkPolicyInfo> {
    assertIfMatchOptions(options)
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const response = await this.api.put(`/sandboxes/${pathSegment(this.id, 'sandbox id')}/network-policy`, 'null', {
      headers: { 'If-Match': options.ifMatch, 'Content-Type': 'application/json' },
    })
    return parseNetworkPolicyResponse(response)
  }

  /**
   * Read this sandbox's attached secret names and their apply state (`GET /sandboxes/{id}/secrets`).
   * Returns names and revisions only, never values. `etag` is the `ifMatch` value for
   * `replaceSecrets`; `status` is `pending` until the sandbox has applied `desiredRevision`.
   */
  public async getSecrets(): Promise<SandboxSecretsInfo> {
    if (!this.api) throw createDaytonaError('API is not available for this rehydrated sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const response = await this.api.get(`/sandboxes/${pathSegment(this.id, 'sandbox id')}/secrets`)
    return parseSandboxSecretsResponse(response)
  }

  /**
   * Replace the full set of project secrets attached to this sandbox (`PUT /sandboxes/{id}/secrets`).
   * `secrets` accepts project secret names or attachments with environment aliases. An omitted, `null`
   * or empty `env` preserves an existing alias. `ifMatch` is the
   * `etag` of the last read; a stale one throws `PreconditionFailedError`. The change applies
   * asynchronously: poll `getSecrets` until `status` is `applied`. Running processes keep their
   * environment; processes started afterwards see the new names.
   */
  public async replaceSecrets(secrets: readonly (string | SandboxSecretAttachment)[], options: IfMatchOptions): Promise<SandboxSecretsInfo> {
    assertIfMatchOptions(options)
    if (!this.api) throw createDaytonaError('API is not available for this rehydrated sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const response = await this.api.put(
      `/sandboxes/${pathSegment(this.id, 'sandbox id')}/secrets`,
      serializeSandboxSecretsInput(secrets),
      { headers: { 'If-Match': options.ifMatch } },
    )
    return parseSandboxSecretsResponse(response)
  }

  /** Dispose by deleting the sandbox when constructed with `autoDelete`. */
  public async [Symbol.asyncDispose](): Promise<void> {
    if (!this.autoDelete) return
    await this.delete()
  }

  /**
   * Update this sandbox's lifecycle policy; omitted knobs stay unchanged.
   *
   * `timeoutSeconds` re-anchors the deadline from now (`>= 1`; the timeout cannot
   * be disabled). `idleExpirySeconds: DISABLED` clears the idle pair; arming it on
   * a sandbox with no idle policy requires `onIdleTimeout`.
   *
   * Setting either action to `'delete'` — or touching a pair whose current or
   * resulting action is `'delete'` — requires the API key to hold
   * `delete:sandboxes` in addition to `write:sandboxes`. A sandbox that is
   * deleted or being deleted throws `ConflictError` (`CONFLICT`).
   */
  public async updateLifecyclePolicy(options: LifecyclePolicyOptions): Promise<SandboxLifecycle> {
    assertOptionsObject('LifecyclePolicyOptions', options)
    assertKnownOptions('LifecyclePolicyOptions', options, LIFECYCLE_POLICY_KEYS)
    const body = lifecycleBody(options)
    if (!body) throw createDaytonaError('updateLifecyclePolicy requires at least one lifecycle field', 400, 'BAD_REQUEST', 'SDK')
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const needsPersistence = options.onTimeout === 'stop' || options.onTimeout === 'pause' ||
      options.onIdleTimeout === 'stop' || options.onIdleTimeout === 'pause' || options.wakeOnRequest === true
    if (this.sandboxClass === undefined ||
      (needsPersistence && this.persistent === undefined)) await this.refreshData()
    const sandboxClass = this.rawSandboxClass ?? this.sandboxClass
    if (sandboxClass !== undefined) {
      assertLifecycleClassSupport(options, {
        sandboxClass,
        persistent: this.persistent,
        action: 'updateLifecyclePolicy',
      })
    }
    const resp = await this.api
      .patch<{ lifecycle_policy: SandboxLifecycleDto; id: string }>(`/sandboxes/${strictUriEncode(this.id)}/lifecycle-policy`, body)
    this.learnEventDestination(eventDestinationFromHeaders(resp.headers))
    const policy = Object.freeze(parseSandboxLifecycle(checkLifecycleEcho(resp.data)))
    this.observed.lifecyclePolicy = policy
    return policy
  }

  /**
   * Reset this sandbox's idle timer: an explicit keepalive for work the
   * platform cannot see.
   *
   * Bumps the sandbox's activity clock (`lastActivityAt`, attributed
   * server-side to the `api` source), which restarts the idle countdown —
   * `idleTimeoutAt` re-anchors to now + `idleExpirySeconds`. The wall-clock
   * `timeoutAt` is NOT affected. Succeeds whether or not an idle timeout is
   * armed (an unarmed sandbox echoes `idleTimeoutAt: undefined`), and in any
   * state but deleting or deleted — a never-started sandbox already carries
   * its creation-time activity stamp, which the reset advances. A sandbox
   * that is deleted or being deleted throws `ConflictError` (`CONFLICT`).
   *
   * The echo is the full post-reset lifecycle, the same shape
   * `updateLifecyclePolicy()` returns. Advance-only: a newer concurrent activity bump
   * keeps the clock, and what comes back is the state that won.
   */
  public async resetIdleTimer(): Promise<SandboxLifecycle> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const response = await this.api
      .post<unknown>(`/sandboxes/${strictUriEncode(this.id)}/reset-idle-timer`)
      .then((r) => checkLifecycleEcho(r.data))
    const fresh = Object.freeze(parseSandboxLifecycle(response))
    // Concurrent resets can return out of order, and a late-arriving older
    // echo must not roll the cached clock backwards. A real reset always
    // echoes a clock, so a degenerate echo whose clock is missing or
    // unparseable is evidence of something wrong and never replaces a valid
    // cached one; a cache that is empty or unparseable always takes the fresh
    // echo. Date.parse truncates the server's microsecond timestamps to
    // milliseconds, so a millisecond tie is broken on the parsed sub-millisecond
    // fraction: string order is chronological only when both sides use the
    // fixed-width RFC 3339 micros+Z rendering, which a cached or
    // hand-constructed value need not.
    const cachedStr = this.lifecyclePolicy?.lastActivityAt
    const echoedStr = fresh.lastActivityAt
    const cached = Date.parse(cachedStr ?? '')
    const echoed = Date.parse(echoedStr ?? '')
    const echoAdvances =
      Number.isNaN(cached) ||
      (!Number.isNaN(echoed) &&
        (echoed > cached || (echoed === cached && subMsMicros(echoedStr) >= subMsMicros(cachedStr))))
    if (echoAdvances) {
      this.observed.lifecyclePolicy = fresh
    }
    return fresh
  }

  /**
   * Wait for one or more public sandbox states.
   *
   * `timeoutSeconds` is a caller wait budget in seconds. The default is 60; `0`,
   * or a value above about 24.8 days (the timer maximum), waits without a deadline. Timeout raises {@link RequestTimeoutError}, and
   * a terminal state before the target raises {@link SandboxTerminalStateError}.
   * How the wait observes the sandbox (the events stream, the one read that
   * confirms a terminal report while budget remains, the final check, the
   * batched reads with no stream, the macOS read after `started`) is described
   * in the README's "How waits work". A target state the stream reports ends
   * the wait with no read; a terminal report that is not the wait's target
   * is confirmed by one read while budget remains, and with the budget spent,
   * or when that read fails, the reported state is thrown. Refused
   * credentials (`AuthenticationError`, `ForbiddenError`), a closed client
   * (`ClientClosedError`), a missing sandbox (`NotFoundError`: a read
   * answering 404, a complete batched read that omits it, or the events stream's not-found, which ends the wait only when
   * the stream knew the sandbox (`was_known=true`) or this client has already
   * seen a snapshot or event of it (a not-found for an id the stream has not
   * seen yet leaves the wait to the batched reads, and one from a stream
   * chosen from an earlier API response, a learned endpoint, is no answer:
   * the sandbox is subscribed again on its region's stream first)),
   * a response that breaks the API contract (`BadRequestError`) and an
   * unexpected error that is not a `DaytonaError` end the wait with their own
   * error instead (a missing sandbox after a reported `destroyed` confirms it:
   * that throws `SandboxTerminalStateError`). An id no request can carry, or
   * an id of another kind, throws `BadRequestError` before any request. The
   * events stream's own credential refusals
   * end the wait without batched reads: its first two closes refusing the
   * credential (code `4401`) are retried after the reconnect back-off, and
   * the third in a row throws `AuthenticationError` (401, `UNAUTHORIZED`,
   * source `SDK`); a stream ticket refused with 401 or 403 throws that API
   * error. A batched
   * read that fails transiently is retried within the budget; the confirming
   * read and the final check's one read are not. The same rules hold for the
   * other lifecycle waits; the
   * create and fork waits observe the same way, but once the request was
   * accepted they return the handle when their wait ends with an SDK error.
   * The handle takes a stream report's state and error
   * message, keeping its other fields as of the last read (`refreshData()`
   * reloads them); a batched read also replaces every field it carries.
   */
  public async wait(options: WaitOptions = {}): Promise<this> {
    assertKnownOptions('WaitOptions', options, WAIT_KEYS)
    refuseUnreadableId(this.id)
    // Only an omitted `until` defaults; `null` is refused, as Python refuses `None`.
    const until: unknown = options.until === undefined ? 'started' : options.until
    if (typeof until !== 'string' && !Array.isArray(until)) throw badRequest('until must be a sandbox wait state or an array of them')
    // SAFETY: each member is checked against the wait states by waitForState before any request.
    const states = (typeof until === 'string' ? [until] : until) as readonly SandboxWaitState[]
    await this.waitForState(states, { timeoutSeconds: options.timeoutSeconds, operation: 'wait' })
    return this
  }

  /**
   * Snapshot this sandbox's filesystem as a new {@link Image}
   * (`POST /sandboxes/{id}/images`). The result boots new sandboxes
   * (`daytona.create(image.id)`); a Linux sandbox keeps running. A macOS sandbox must be persistent and
   * stopped; the capture answers `DISK_NOT_READY` while its disk is not ready
   * yet (retry later). The credential needs `write:sandboxes` in addition to
   * `write:images`; without it the capture throws `ForbiddenError` (403).
   * While the sandbox is still starting (Linux, Windows) or stopping (macOS),
   * submission retries `SANDBOX_TRANSITION_IN_PROGRESS` (409) for up to
   * 30 seconds; other conflicts are raised immediately.
   */
  public async captureImage(options: CaptureImageOptions = {}): Promise<Image> {
    assertKnownOptions('CaptureImageOptions', options, CAPTURE_KEYS)
    const body: api.CreateImageCaptureRequest = imageOptionsBody({ name: options.name, idleExpirySeconds: options.idleExpirySeconds })
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const http = this.api
    const { data } = await retrySandboxTransition(
      () => http.post<api.AsyncOperation>(`/sandboxes/${strictUriEncode(this.id)}/images`, body),
      { ensureOpen: this.httpOptions?.ensureOpen, closed: this.httpOptions?.closed },
    )
    const operationId = acknowledgedId(data, 'image capture')
    const image = await this.api.get<api.ImageListItem>(`/images/${pathSegment(operationId, 'image id')}`).then((response) => response.data)
    return new Image(INTERNAL, image)
  }

  /**
   * Capture this sandbox, memory and disk, as a new {@link Snapshot}
   * (`POST /sandboxes/{id}/snapshots`). Linux sandboxes only, and only while
   * running: a macOS sandbox throws `NotSupportedForClassError` (409). For a
   * persistent macOS sandbox, pausing it keeps its memory instead, and
   * `captureImage()` captures its disk once it is stopped; a macOS sandbox
   * that is not persistent has neither option.
   * The API also refuses with `ConflictError` (409) a sandbox that is not
   * running, one whose saved state is unavailable, one with an attached
   * volume, and a snapshot name that already exists.
   * The credential needs `write:sandboxes`
   * in addition to `write:snapshots`; without it the capture throws
   * `ForbiddenError` (403).
   * While the sandbox is still starting, submission retries
   * `SANDBOX_TRANSITION_IN_PROGRESS` (409) for up to 30 seconds;
   * other conflicts are raised immediately.
   */
  public async createSnapshot(name: string): Promise<Snapshot> {
    const snapshotName: unknown = name
    if (typeof snapshotName !== 'string' || isBlank(snapshotName)) throw badRequest('name must be a non-empty string')
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    // The snapshot response carries its class.
    const http = this.api
    const encodedId = strictUriEncode(this.id)
    const response = await retrySandboxTransition(
      () => http.post<api.CreateSnapshotResponse>(`/sandboxes/${encodedId}/snapshots`, { name }),
      { ensureOpen: this.httpOptions?.ensureOpen, closed: this.httpOptions?.closed },
    )
    const operationId = acknowledgedId(response.data, 'snapshot create')
    const snapshot = await http.get<api.Snapshot>(`/snapshots/${pathSegment(operationId, 'snapshot id')}`).then((result) => result.data)
    return new Snapshot(INTERNAL, snapshot)
  }

  /**
   * Replace the sandbox's labels; pass `{}` to clear all but `name`. Resolves
   * to the applied labels. The reserved `name` label, which `findByName()` and
   * a `name` label search match, is kept unless `labels` sets it: without a
   * `name` key the sandbox is read first (one more request, which also
   * refreshes this handle's metadata) and the `name` label it reports, if any,
   * is sent along (a read without labels reports none); the read and the write are not atomic. The `name` label cannot
   * be removed. An empty label key is refused with `BadRequestError` before
   * any request. A sandbox that is deleted or being deleted throws
   * `ConflictError` (`CONFLICT`); one the API no longer finds throws
   * `NotFoundError`.
   */
  public async setLabels(labels: Record<string, string>): Promise<Readonly<Record<string, string>>> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const body = labelsBody(labels)
    // The reserved `name` label is kept unless `labels` sets it (the body is a
    // null-prototype map, so `in` sees only its own keys).
    if (!('name' in body)) {
      await this.refreshData()
      // A detail read always sets labels (absent means none); the type also
      // allows the unknown labels of a handle no read has filled.
      const current = this.labels
      if (current !== undefined && Object.prototype.hasOwnProperty.call(current, 'name')) body.name = current.name
    }
    const requestConfig = { daytona: { routeTemplate: '/sandboxes/{id}/labels', sandboxId: this.id } } as AxiosRequestConfig
    const response = await this.api.put<{ labels?: unknown }>(
      `/sandboxes/${strictUriEncode(this.id)}/labels`,
      { labels: body },
      requestConfig,
    ).then((result) => checkResponse<{ readonly labels: unknown }>(result.data, { labels: 'object' }, 'sandbox labels'))
    const applied = parseLabels(response.labels, 'sandbox labels')
    this.observed.labels = applied
    return applied
  }

  /** Return the sandbox entrypoint log as plain text. */
  public async entrypointLogs(): Promise<string> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    const requestConfig = {
      responseType: 'text',
      daytona: { routeTemplate: '/sandboxes/{id}/logs', sandboxId: this.id },
    } as AxiosRequestConfig
    const logs: unknown = await this.api.get<string>(`/sandboxes/${strictUriEncode(this.id)}/logs`, requestConfig).then((response) => response.data)
    if (typeof logs !== 'string') throw badRequest('entrypoint logs response is not text')
    return logs
  }

  /**
   * Update the extra environment layer used by processes created after this call.
   * The processes, PTYs and sessions started afterwards can read these
   * variables: pass credentials for HTTPS APIs as project secrets attached to
   * the sandbox instead.
   */
  public async updateEnv(env: Record<string, string> = {}, options: UpdateEnvOptions = {}): Promise<void> {
    assertKnownOptions('UpdateEnvOptions', options, UPDATE_ENV_KEYS)
    await this.requireToolbox().post<void>('/env', updateEnvBody(env, options))
  }

  /**
   * Return retained build output as one-shot text, not a live follower.
   * The body includes the current build state and available output.
   * A sandbox with no image build (for example a registry image) throws
   * `NotFoundError`. Output can be incomplete while the build is in progress;
   * truncation is indicated in the text.
   * Use followBuildLogs for live output and completeness metadata.
   */
  public async buildLogs(): Promise<string> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    return readBuildLogs(this.createApiTransport(), `/sandboxes/${strictUriEncode(this.id)}/build-logs-url`)
  }

  /**
   * Observe this sandbox's build without changing its execution lifetime.
   * An HTTP error of the initial discovery request, including a 404 for a
   * sandbox with no image build, throws its typed error (`NotFoundError`, ...)
   * unchanged; once the follower is running, a failure throws
   * BuildLogInterruptedError with the last cursor. It does not fall back to
   * another log source.
   */
  public async followBuildLogs(options: BuildLogFollowOptions): Promise<BuildLogFollowResult> {
    if (!this.api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
    return followBuildLogs(this.createApiTransport(), `/sandboxes/${strictUriEncode(this.id)}/build-logs-url`, options)
  }
}
inspectAsString(Sandbox.prototype)


function readSignedFileUrl(payload: api.SignedFileUrlResponse | unknown): SignedFileUrl {
  // Typed against the vendored wire model, but still checked at runtime (a
  // JSON `null` body is a valid axios `data`): a response that breaks the
  // contract is `BadRequestError` naming the field, with the Python SDK's
  // messages.
  if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) throw badRequest('signed file URL response is not a JSON object')
  const { signature, expires_at: expiresAt } = payload as { readonly signature?: unknown; readonly expires_at?: unknown }
  if (typeof signature !== 'string' || signature.length === 0) throw badRequest('signed file URL response signature must be a non-empty string')
  if (typeof expiresAt !== 'string' || !isRfc3339(expiresAt)) throw badRequest('signed file URL response expires_at must be an RFC 3339 timestamp')
  return { signature, expiresAt }
}
