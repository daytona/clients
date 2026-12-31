/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { OtelApiLike } from './http.js'
import type { DesktopConfig, DesktopSettings, MacosDesktopConfig } from './desktop.js'
export type { DesktopConfig, DesktopEnvironment, DesktopSettings, DesktopResolution, MacosDesktopConfig } from './desktop.js'
import { optionKeys } from './options.js'
/** Public V2 SDK types. */

import type * as api from './gen/api-types.js'
import {
  BuildLogDoneReason as API_BUILD_LOG_DONE_REASONS,
  BuildLogGapReason as API_BUILD_LOG_GAP_REASONS,
  ImageBuildCause as API_IMAGE_BUILD_CAUSES,
  ImageBuildChargeStatus as API_IMAGE_BUILD_CHARGE_STATUSES,
  ImageBuildStatus as API_IMAGE_BUILD_STATUSES,
  ImageRetention as API_IMAGE_RETENTIONS,
  SandboxLastError as API_SANDBOX_LAST_ERRORS,
  SearchTotalRelation as API_SEARCH_TOTAL_RELATIONS,
  SnapshotKind as API_SNAPSHOT_KINDS,
  VolumeStatus as API_VOLUME_STATUSES,
  VolumeType as API_VOLUME_TYPES,
} from './gen/api-enums.js'
import {
  ComputerUseActivityStatus as TOOLBOX_COMPUTER_USE_ACTIVITY_STATUSES,
  ComputerUseDesktopEnvironment as TOOLBOX_COMPUTER_USE_DESKTOP_ENVIRONMENTS,
  ComputerUseDesktopFailureCode as TOOLBOX_COMPUTER_USE_DESKTOP_FAILURE_CODES,
  ComputerUseDesktopState as TOOLBOX_COMPUTER_USE_DESKTOP_STATES,
  DockerOwner as TOOLBOX_DOCKER_OWNERS,
  DockerState as TOOLBOX_DOCKER_STATES,
  KeepLogs as TOOLBOX_KEEP_LOGS,
  Kind as TOOLBOX_PROCESS_KINDS,
  PullVolumeStatus as TOOLBOX_PULL_VOLUME_STATUSES,
  Reason as TOOLBOX_PROCESS_REASONS,
  State as TOOLBOX_PROCESS_STATES,
  StdinMode as TOOLBOX_PROCESS_STDIN_MODES,
} from './gen/toolbox-enums.js'

type IsExact<A, B> =
  (<T>() => T extends A ? 1 : 2) extends (<T>() => T extends B ? 1 : 2)
    ? ((<T>() => T extends B ? 1 : 2) extends (<T>() => T extends A ? 1 : 2) ? true : false)
    : false

type AssertExact<T extends true> = T

/**
 * Configuration for the sandbox-state events hub (WebSocket-based waiting).
 *
 * `enabled` defaults to `true`. `reconcileIntervalSeconds` defaults to 60;
 * `0` disables the periodic re-subscribe timer. `idleCloseSeconds` closes the
 * events socket that long after its last waiter leaves; unset, the socket
 * stays open. In Node an idle socket does not keep the process alive, so a
 * script that never calls `daytona.close()` still exits; a runtime where the
 * socket cannot be released that way (no `ws` package) closes it after
 * 10 seconds instead. `0` keeps the socket open until `close()`. Many
 * processes that share one API key (or one user's platform tokens) can set
 * `idleCloseSeconds` to stay under the server's socket limit, which is per API
 * key, or per user across that user's platform tokens.
 */
export interface SandboxEventsConfig {
  /**
   * Enable WebSocket-based waiting; default `true`. `null` keeps the default
   * (`true`), unlike Python's `enabled=None`, which turns events off.
   */
  readonly enabled?: boolean | null
  /**
   * Reconcile timer interval in seconds; default 60; `0` disables. `null`
   * disables the timer too, as Python's `reconcile_interval=None` does (it is
   * not the default). A negative or non-finite value is a `BadRequestError`;
   * values above about 24 days clamp to that maximum.
   */
  readonly reconcileIntervalSeconds?: number | null
  /**
   * Close an idle events socket after this many seconds. Default: never,
   * except 10 seconds where an idle socket would keep the process alive.
   * `0` = never. `null` keeps the default, as Python's `idle_close=None`
   * does. A negative or non-finite value is a `BadRequestError`;
   * values above about 24 days clamp to that maximum.
   */
  readonly idleCloseSeconds?: number | null
}

/** The known keys of {@link SandboxEventsConfig}. */
export const SANDBOX_EVENTS_CONFIG_KEYS = optionKeys<SandboxEventsConfig>()({
  enabled: true,
  reconcileIntervalSeconds: true,
  idleCloseSeconds: true,
})

/**
 * The v2 client's configuration (built by the root `Daytona` from its own
 * config). There is no API URL field: `DAYTONA_V2_API_URL` (a regional
 * endpoint or a test environment) selects the endpoint.
 */
export interface DaytonaConfig {
  /**
   * Bearer API key for API and sandbox requests. `undefined` or `null` read
   * `DAYTONA_API_KEY` (unless `jwtToken` is set), as Python's `None` does.
   */
  readonly apiKey?: string | null
  /**
   * Signed-in OIDC JWT exchanged lazily for a short-lived project token.
   * `undefined` or `null` read `DAYTONA_JWT_TOKEN` (unless `apiKey` is set).
   */
  readonly jwtToken?: string | null
  /**
   * Project id required with `jwtToken`; scopes the exchanged platform token.
   * `undefined` or `null` read `DAYTONA_PROJECT_ID`.
   */
  readonly projectId?: string | null
  /**
   * The total time one ordinary request may take, in seconds (default 60;
   * `0`, or a value above 2,147,483.647 (about 24.8 days), means no limit).
   * Waits and long polls use their own budget, streams are
   * bounded only until their response headers arrive, and file transfers have
   * no total bound but fail once no bytes move for this long (with `0`,
   * transfers are not bounded at all). `undefined` or `null` keep the
   * default.
   */
  readonly requestTimeoutSeconds?: number | null
  /**
   * The cap on a response body the SDK holds in memory whole, in bytes:
   * an integer up to `Number.MAX_SAFE_INTEGER`; `undefined` or `null` keep the 1 GiB default, `0` means no limit, and any other value (negative, fractional, boolean, string, too large) is a `BadRequestError`. A success response over it is refused with
   * `PayloadTooLargeError` before it is read in full; an error response keeps
   * its status's error. The in-memory file reads take it per call too.
   * Streamed bodies (`downloadFile`, log and event streams) are never capped.
   */
  readonly maxResponseBytes?: number | null
  /**
   * Emit OpenTelemetry spans around SDK HTTP requests when the optional API
   * package is installed. `undefined` or `null` read `DAYTONA_OTEL_ENABLED`
   * (default off).
   */
  readonly otelEnabled?: boolean | null
  /**
   * Your application's `@opentelemetry/api` module (`import * as otel from
   * '@opentelemetry/api'`). Optional in Node, where the SDK resolves the
   * optional peer itself; required for `otelEnabled` in bundled browser apps.
   * `undefined` or `null`: the SDK resolves it in Node; a bundled browser app
   * with `otelEnabled` must pass it.
   */
  readonly otelApi?: OtelApiLike | null
  /**
   * Node-only keep-alive socket pool size for axios-backed HTTP requests.
   * `undefined` or `null` keep the default.
   */
  readonly connectionPoolMaxsize?: number | null
  /**
   * When `true` (default) all `Daytona` instances with matching connection
   * settings (API URL, credential identity, request timeout, response body
   * cap) and events settings share one `WaitHub`. When `false` each instance gets its own private hub.
   * `null` keeps the default (`true`), unlike Python's `shared_hub=None`,
   * which gives a private hub.
   */
  readonly sharedHub?: boolean | null
  /** Customise the sandbox-state events hub. `undefined` or `null` use the defaults. */
  readonly events?: SandboxEventsConfig | null
}

/** The known keys of the v2 {@link DaytonaConfig}. */
export const V2_CONFIG_KEYS = optionKeys<DaytonaConfig>()({
  apiKey: true,
  jwtToken: true,
  projectId: true,
  requestTimeoutSeconds: true,
  maxResponseBytes: true,
  otelEnabled: true,
  otelApi: true,
  connectionPoolMaxsize: true,
  sharedHub: true,
  events: true,
})

export interface SandboxHandleJSON {
  readonly sandboxId: string
  readonly name?: string
  readonly image?: ImageRef
  readonly snapshot?: SnapshotRef
  readonly cpu?: number
  readonly cpuMax?: number
  /** Memory in MiB, as last reported by the API. */
  readonly memoryMib?: number
  /** Memory limit in MiB; absent when not reported. */
  readonly memoryMaxMib?: number
  /** Scratch disk in MiB, as last reported by the API. */
  readonly diskMib?: number
  /** Scratch disk limit in MiB; absent when not reported. */
  readonly diskMaxMib?: number
  /** @deprecated GiB; use memoryMib. */
  readonly memory?: number
  /** @deprecated GiB; use memoryMaxMib. */
  readonly memoryMax?: number
  /** @deprecated GiB; use diskMib. */
  readonly disk?: number
  /** @deprecated GiB; use diskMaxMib. */
  readonly diskMax?: number
  readonly state?: SandboxState
  readonly rawState?: string
  readonly error?: string
  readonly imageBuildId?: string
  readonly sandboxClass?: SandboxClass | 'unknown'
  readonly rawSandboxClass?: string
  readonly labels?: Readonly<Record<string, string>>
  readonly region?: string
  readonly persistent?: boolean
  /** Whether the sandbox was created with nested virtualization (`/dev/kvm`); absent until known. */
  readonly kvm?: boolean
  /**
   * The stored desktop settings, once a response carried them (create and fork
   * responses have no such field): those of the create, or for a sandbox
   * restored from a snapshot or forked, those captured from its source. Not
   * live display state.
   */
  readonly desktop?: DesktopSettings
  readonly spot?: boolean
  readonly spotEvictedAt?: string
  /** The number of GPUs the API reports; absent when no read has reported it, while `0` is a reported count. */
  readonly gpuCount?: number
  /**
   * The GPU type the API reports (a {@link GpuType}, or a type this SDK does
   * not list, kept as reported); absent when no read has reported it, for a
   * sandbox without GPUs, and while a GPU sandbox is not yet placed.
   */
  readonly gpuType?: GpuType | (string & {})
  readonly lifecyclePolicy?: SandboxLifecycleJSON
  readonly forkedFrom?: string
  readonly reservationId?: string
  readonly user?: string
  /** RFC 3339 timestamps, the server's strings verbatim, as of the handle's last read. */
  readonly createdAt?: string
  readonly updatedAt?: string
  readonly startedAt?: string
  readonly stoppedAt?: string
}

/** @internal */
export interface SandboxInfo extends SandboxHandleJSON {
  readonly toolboxProxyUrl?: string
}

/** A process handle's serialized identity (`handle.toJSON()`), the same shape the Python SDK writes. Reconnect with `sandbox.process.connect(value)`. */
export interface ProcessHandleJSON {
  readonly sandboxId: string
  readonly processId: string
  readonly kind?: ProcessKind
}

export interface ListResult<T> {
  readonly items: readonly T[]
  readonly nextCursor?: string
}

/**
 * The result of `sandbox.fs.glob()` / `sandbox.fs.grep()`: one page (no
 * `nextCursor`) plus `skipped`, the absolute paths below the searched root
 * that the sandbox user cannot read, so they were not searched (at most 1000;
 * empty when nothing was skipped).
 */
export interface FileSearchResult<T> extends ListResult<T> {
  readonly skipped: readonly string[]
}

/**
 * One page returned by a resource `search()` method.
 *
 * `total` is exact when `totalRelation === 'eq'` and a lower bound when it is
 * `'gte'`.
 */
export interface SearchResult<T> {
  readonly items: readonly T[]
  readonly nextCursor?: string
  readonly total: number
  readonly totalRelation: SearchTotalRelation
  readonly rawTotalRelation: string
}

export type SearchTotalRelation = (typeof API_SEARCH_TOTAL_RELATIONS)[number] | 'unknown'

export type CpuArch = 'amd64' | 'arm64'
export type SandboxState =
  | 'queued'
  | 'creating'
  | 'starting'
  | 'started'
  | 'pausing'
  | 'stopping'
  | 'stopped'
  | 'paused'
  | 'destroying'
  | 'destroyed'
  | 'error'
  | 'unknown'

export type SandboxWaitState = Exclude<SandboxState, 'creating' | 'error' | 'unknown'>

/** How a macOS sandbox resumed, as reported by the API. */
export type MacBootMode = string

/**
 * Why the last start, resume or restart a sandbox accepted ended without
 * running it (`sandbox.lastError`): `QUEUE_TIMEOUT` when no runner took it
 * before its queue deadline. A value this SDK does not know reads `unknown`
 * (the wire value is on `rawLastError`).
 */
export type SandboxLastError = (typeof API_SANDBOX_LAST_ERRORS)[number] | 'unknown'

/**
 * An image's status. `queued` waits for a builder slot, `pending` has been
 * handed to the build queue; both mean the build has not started. This
 * vocabulary accepts arbitrary API values: handle a status you do not know
 * (a `switch` needs a `default`).
 */
export type ImageStatus = 'queued' | 'pending' | 'building' | 'ready' | 'failed' | (string & {})
export type ArtifactRetention = (typeof API_IMAGE_RETENTIONS)[number] | 'unknown'
export type SnapshotClass = 'linux' | 'unknown'
export type ImageOrigin = 'registry' | 'dockerfile' | 'capture' | (string & {})
export type SnapshotKind = (typeof API_SNAPSHOT_KINDS)[number] | 'unknown'

export type SandboxClass = 'linux' | 'macos' | 'windows' | 'gpu'

/**
 * GPU types the platform offers, for `createGpu()` and a sandbox's
 * `gpuType`: `'gb10'` (a whole NVIDIA DGX Spark, one GPU), `'h100'`
 * (NVIDIA H100), `'rtx-pro-6000'` (NVIDIA RTX PRO 6000) and `'t4'` (NVIDIA
 * T4). Open: `createGpu` also takes any other type name, sent unchanged, so a
 * type the platform adds later works before this SDK lists it, and a sandbox
 * reports such a type as the string it is.
 */
export type GpuType = 'gb10' | 'h100' | 'rtx-pro-6000' | 't4'

export interface ImageRef {
  readonly id: string
  readonly name?: string
}

export interface SnapshotRef {
  readonly id: string
  readonly name?: string
}

/**
 * Sandbox resources; CPU is cores (1 core = 2 vCPUs), memory and disk are MiB.
 * `cpu`/`memoryMib`/`diskMib` are the request: what is reserved and
 * billed as a floor. `cpuMax`/`memoryMaxMib`/`diskMaxMib` are the limits, the
 * system cap when omitted: the sandbox boots with `cpuMax * 2` vCPUs. Linux memory
 * can start smaller and grow on demand up to `memoryMaxMib` (see
 * {@link CreateSandboxOptions}, "Visible resources"). A GPU sandbox holds all its
 * memory from boot; `memoryMaxMib`, when given, equals `memoryMib`.
 * Set each limit equal to its request for a fixed shape. Requests below the platform minimums are
 * raised to them, so a fixed shape below a minimum is refused. MiB values
 * are integers from 1 to 2147483647.
 */
export interface Resources {
  /** CPU request in cores (1 core = 2 vCPUs), fractional allowed. */
  readonly cpu?: number
  /** CPU limit in cores, a multiple of 0.5: the sandbox boots `cpuMax * 2` vCPUs. */
  readonly cpuMax?: number
  /** Memory request in integer MiB. */
  readonly memoryMib?: number
  /** Memory limit in integer MiB. */
  readonly memoryMaxMib?: number
  /** Scratch disk request in integer MiB. */
  readonly diskMib?: number
  /** Scratch disk limit in integer MiB. */
  readonly diskMaxMib?: number
  /** @deprecated GiB; use memoryMib. */
  readonly memory?: number
  /** @deprecated GiB; use memoryMaxMib. */
  readonly memoryMax?: number
  /** @deprecated GiB; use diskMib. */
  readonly disk?: number
  /** @deprecated GiB; use diskMaxMib. */
  readonly diskMax?: number
}

export interface MacosResources {
  readonly cpu?: number
  /** Memory in integer MiB, from 4096 to 2147483647. */
  readonly memoryMib?: number
  /** Disk in integer MiB, from 81920 to 2147483647 (including macOS). */
  readonly diskMib?: number
  /** @deprecated GiB; use memoryMib. */
  readonly memory?: number
  /** @deprecated GiB; use diskMib. */
  readonly disk?: number
}

export interface PortMapping {
  readonly port: number
  readonly proto?: 'tcp' | 'udp'
}

/**
 * The HTTP or HTTPS forward proxy a network policy sends egress through.
 * `url` is `http://` or `https://`, a host and an optional port.
 * `credentialsSecret` names a project secret whose value is
 * `username:password`, sent to the proxy as basic proxy authorization; it
 * needs an `https` URL, and the secret's `allowedDomains` must include the
 * proxy host (`['*']` for an IP address host). Omitted, `null` or `''` uses
 * the proxy without credentials.
 */
export interface OutboundProxyInput {
  readonly url: string
  readonly credentialsSecret?: string | null
  /**
   * On macOS, proxy all outbound TCP instead of just web traffic. Requires
   * a supported reserved Mac, no volumes and no allow or passthrough lists.
   * The proxy resolves names. Other traffic, including UDP, is blocked.
   * Enabling this ends open connections. Omit `blockAll` or set it to `true`;
   * keep `blockAll: true` when opting out to prevent direct connections.
   */
  readonly transparentTcp?: boolean
}

export interface NetworkPolicyInput {
  readonly blockAll?: boolean | null
  readonly allowCidrs?: readonly string[]
  readonly allowDomains?: readonly string[] | null
  /** Sends web traffic (all TCP with `transparentTcp`) through a forward proxy. `null` explicitly removes it. */
  readonly outboundProxy?: OutboundProxyInput | null
  /**
   * Entries of `allowDomains` whose TCP 443 connections are relayed by SNI
   * without TLS termination: HTTP is not inspected there, and secrets are
   * never substituted on them. Omitted or empty terminates every allowed
   * domain. The API checks that each entry is in `allowDomains` and overlaps
   * no attached secret's allowed domains.
   */
  readonly passthroughDomains?: readonly string[]
}

export interface VolumeMount {
  /** The volume's `vol_` ID or its name. */
  readonly volumeId: string
  /**
   * An absolute path with no `..` component. The API normalizes it (repeated
   * slashes, `.` components and a trailing slash are removed) and refuses `/`
   * and any path on or beneath `/bin`, `/boot`, `/dev`, `/etc`, `/lib`,
   * `/lib32`, `/lib64`, `/mnt/scratch`, `/overlay`, `/proc`, `/sbin`, `/sys`
   * or `/usr`, or one with a control character: the create throws
   * `BadRequestError` (400).
   */
  readonly mountPath: string
  readonly subpath?: string
  /** Mount without write access. Only bucket volumes support `true`. */
  readonly readOnly?: boolean
}

/**
 * The forward proxy a policy sends egress through, as the API reports it:
 * `url` is normalized (`<scheme>://<host>:<port>`), and `credentialsSecret`
 * is absent when the proxy is used without credentials.
 */
export interface OutboundProxy {
  readonly url: string
  readonly credentialsSecret?: string
  /** Whether all outbound TCP goes through the proxy. Absent for web traffic only. */
  readonly transparentTcp?: boolean
}

export interface NetworkPolicy {
  readonly version: number
  readonly blockAll: boolean
  readonly allowCidrs: readonly string[]
  readonly allowDomains?: readonly string[]
  /** Absent when egress is not proxied. */
  readonly outboundProxy?: OutboundProxy
  /**
   * Allowed domains relayed without TLS termination; empty when every allowed
   * domain is terminated. Policies the SDK reads always carry it.
   */
  readonly passthroughDomains?: readonly string[]
}

export interface NetworkPolicyInfo {
  readonly desired?: NetworkPolicy
  readonly desiredRevision: number
  readonly etag: string
  readonly applied?: NetworkPolicy
  readonly appliedRevision?: number
  readonly appliedStartId?: string
  readonly status?: string
  readonly error?: string
}

/**
 * A project secret to attach, optionally under an environment variable alias.
 * An alias other than `name` needs server support for aliases.
 */
export interface SandboxSecretAttachment {
  readonly name: string
  /**
   * The environment variable to expose the secret as. Omitted, `null` or `''`
   * sends no alias: create uses `name`, and replacement keeps an already
   * attached secret's current alias.
   */
  readonly env?: string | null
}

/** An attached secret and the environment variable it is injected under. */
export interface SandboxSecretBinding {
  readonly name: string
  readonly env: string
}

export interface SandboxSecretsInfo {
  readonly secrets: readonly string[]
  readonly desiredRevision: number
  readonly etag: string
  readonly appliedRevision?: number
  readonly status?: string
  readonly error?: string
  readonly captureStatus?: string
  readonly captureUnresolvedCount?: number
  /**
   * Each attached secret and the variable it is injected under, in the order
   * of `secrets`; empty when the response carries none.
   */
  readonly bindings: readonly SandboxSecretBinding[]
}

/**
 * The action a lifecycle trigger fires: `onTimeout` / `onIdleTimeout`.
 *
 * `delete` is available for every sandbox; `stop` requires persistence and
 * is unavailable on GPU sandboxes. `pause` requires a persistent Linux sandbox.
 */
export type LifecycleAction = 'stop' | 'pause' | 'delete'

/**
 * Clears `LifecyclePolicyOptions.idleExpirySeconds` — and ONLY that field.
 *
 * `idleExpirySeconds` value space, identical at create and on
 * `sandbox.updateLifecyclePolicy()`: omitted = unchanged / disabled (create);
 * `DISABLED` (-1) = clear the idle pair (`onIdleTimeout` with it);
 * `n > 0` = whole seconds, sent verbatim on the wire; a value
 * below 60 raised to 60 server-side and read back
 * raised; `0` and anything below -1 are rejected.
 *
 * `timeoutSeconds` does NOT accept it: the timeout cannot be disabled, so
 * `timeoutSeconds` must be `>= 1` (`-1` and `0` are rejected).
 */
export const DISABLED = -1

/**
 * Per-sandbox lifecycle policy: a wall-clock timeout and an idle timeout, each
 * paired with the action it fires.
 *
 * `timeoutSeconds` (`>= 1`, never disabled) fires `onTimeout` after that many seconds
 * after create, after an `updateLifecyclePolicy()` that supplies it, and again after
 * every accepted transition to running (start or resume) — the full budget
 * re-arms each time. Omitted `onTimeout` uses the server's default for the
 * sandbox class and persistence.
 *
 * `idleExpirySeconds` is opt-in and fires `onIdleTimeout` after that many seconds
 * without activity; `DISABLED` clears it. `onIdleTimeout` has no default —
 * arming `idleExpirySeconds` from nothing requires it.
 *
 * At Linux create, each field you omit is inherited first from the project's
 * lifecycle defaults (set in the dashboard's project settings), then — for
 * `timeoutSeconds` only — from the platform default timeout when enabled.
 * macOS uses platform defaults, not project lifecycle defaults.
 * An action follows its own interval: a
 * `timeoutSeconds` you pass without `onTimeout` gets the class default, not the
 * project's action. Pass `DISABLED` as `idleExpirySeconds` to opt out of an
 * inherited idle timeout. Project defaults apply to new sandboxes only;
 * `updateLifecyclePolicy()` never consults them.
 *
 * Rejected before posting when inapplicable to the sandbox class: see
 * `LifecycleAction` for the supported actions, and `wakeOnRequest: true`
 * outside a persistent Linux sandbox.
 *
 * A deadline is the earliest time its action runs, not an exact time: the
 * platform acts on it shortly after it passes, so a sandbox can still be
 * running for some seconds after `timeoutAt` / `idleTimeoutAt`.
 */
export interface LifecyclePolicyOptions {
  /**
   * Start a stopped or resume a paused sandbox on authenticated toolbox, SSH and private-preview
   * requests.
   * `true` requires a persistent Linux sandbox and is rejected locally
   * otherwise; `false` is always accepted.
   */
  readonly wakeOnRequest?: boolean
  readonly timeoutSeconds?: number
  readonly onTimeout?: LifecycleAction
  readonly idleExpirySeconds?: number
  readonly onIdleTimeout?: LifecycleAction
}

/**
 * Lifecycle policy as the API reports it.
 *
 * `timeoutSeconds` is the re-arm budget in seconds; `timeoutAt` is the
 * current absolute deadline it derives.
 * `timeoutAt`, `idleTimeoutAt`, `lastActivityAt` and `lastActivitySource`
 * are server-derived and read-only. An action the SDK does
 * not know yet (a newer server) is passed through as its wire string.
 */
export interface SandboxLifecycle {
  /** Whether incoming authenticated toolbox, SSH and private-preview requests start or resume the sandbox. Set it with `lifecyclePolicy.wakeOnRequest` or `updateLifecyclePolicy()`. */
  readonly wakeOnRequest: boolean
  readonly timeoutSeconds?: number
  readonly onTimeout?: string
  /**
   * The current absolute timeout deadline. On a handle `create*()` returned,
   * it is the value as the create set it. The server restarts the countdown
   * and the idle clock when the sandbox first starts, which can happen after
   * the create returned even when the handle's `state` already reads
   * `started`; then it, `idleTimeoutAt` and `lastActivityAt` move, and
   * `refreshData()` reads the new values.
   */
  readonly timeoutAt?: string
  readonly idleExpirySeconds?: number
  readonly onIdleTimeout?: string
  /**
   * When `onIdleTimeout` becomes eligible to fire:
   * `lastActivityAt + idleExpirySeconds`, server-derived and read-only.
   * Undefined when the idle pair is not armed or the sandbox has never been
   * active. Any activity — traffic, SSH, a non-PTY process or code execution
   * started through the process API that is still running (`exec`,
   * `process.start`, `runCode` and interpreter cells included), or
   * `sandbox.resetIdleTimer()` — advances `lastActivityAt` and pushes it.
   */
  readonly idleTimeoutAt?: string
  readonly lastActivityAt?: string
  readonly lastActivitySource?: string
}

/** Credential-free lifecycle snapshot carried by SandboxHandleJSON. */
export type SandboxLifecycleJSON = SandboxLifecycle

/** Wire shape of the lifecycle object on sandbox DTOs and the lifecycle PATCH response. */
export interface SandboxLifecycleDto {
  wake_on_request: boolean
  timeout_seconds?: number | null
  on_timeout?: string | null
  timeout_at?: string | null
  idle_expiry_seconds?: number | null
  on_idle_timeout?: string | null
  idle_timeout_at?: string | null
  last_activity_at?: string | null
  last_activity_source?: string | null
}

export interface LifecycleWaitOptions {
  /**
   * Wait budget in seconds; default 60; `0`, or a value above about 24.8 days,
   * leaves retries and readiness without a deadline. For start/resume only
   * refused attempts and retry pauses reduce readiness, not the accepted POST.
   */
  readonly timeoutSeconds?: number
}

/** Options of `start()`, `resume()` and `restart()`: the wait budget plus the server-side queue wait. */
export interface WakeOptions extends LifecycleWaitOptions {
  /**
   * How long, in seconds, the platform keeps the start waiting for capacity
   * before it gives up: `-1` for the deployment's maximum, otherwise 1 to
   * 86400. Omitted, the server's default applies (one day, capped by the
   * deployment). When it passes, the call throws `QueueTimeoutError` and the
   * sandbox is back at rest (`stopped`, or `paused` for a resume) with its
   * data intact. A short value (for example 10 to 30) is the fail-fast choice
   * for a caller that tries another region next. Independent of
   * `timeoutSeconds`, the client's own wait.
   */
  readonly queueTimeoutSeconds?: number
}

export interface ForkOptions {
  readonly name?: string
  readonly memory?: boolean
  /** Wait budget in seconds; default 60; `0` returns immediately after acceptance; a value above about 24.8 days (the timer maximum) waits with no deadline. */
  readonly waitSeconds?: number
  readonly autoDelete?: boolean
  /**
   * Reuse the key with the same source and fork options to get the same sandbox.
   * Omitting it generates a fresh key per call, even for named forks.
   * A different fork with the same key throws `ConflictError`. If the original
   * fork is no longer available, the API throws `GoneError`. Deleting the fork
   * releases its key.
   */
  readonly idempotencyKey?: string
}

export interface CreateRequestBaseOptions {
  readonly name?: string
  readonly labels?: Readonly<Record<string, string>>
  readonly ports?: readonly PortMapping[]
  /**
   * `null` is accepted and means "no policy", exactly like omitting the key —
   * a JSON config round-trip produces it, and the Python SDK's `None` (the same
   * argument in the same position) already reads that way.
   */
  readonly lifecyclePolicy?: LifecyclePolicyOptions | null
  /** Region selector for this create request. */
  readonly region?: string
  /**
   * Shared capacity-admission/readiness budget in seconds (default 60).
   * `0` disables retries and readiness; above the timer maximum is unlimited.
   * Only refused attempts, retry pauses and the reported server hold reduce
   * readiness, not the accepted POST's duration.
   */
  readonly waitSeconds?: number
  /**
   * How long, in seconds, the platform keeps trying to place and boot the
   * sandbox before it fails the create: `-1` for the deployment's maximum.
   * Omitted, the server's default applies: the organization's default queue
   * timeout when one is set, otherwise one day (86400). An accepted
   * create may wait queued for capacity (a `queued` status is normal); there
   * is no queue position or estimate. A short value (for example 10 to 30) is
   * the fail-fast choice for a caller that tries another region next.
   *
   * A create never placed in time throws `QueueTimeoutError`
   * (`reason: 'queue_timed_out'`); one placed but not booted in time throws
   * `SandboxTerminalStateError` with `reason: 'boot_timed_out'`. Either way
   * the sandbox stays readable as `error` until deleted. A retry with the same
   * `idempotencyKey` within one hour returns that same failed sandbox (and
   * throws again): retry with a new key, or delete it first. `delete()`
   * cancels a create that is still queued or booting; closing the client or
   * timing out the client's wait (`waitSeconds`) never does.
   */
  readonly createTimeoutSeconds?: number
  /** Delete on disposal only when explicitly enabled; default false. */
  readonly autoDelete?: boolean
  /**
   * Identifies this create to the server: a second `create()` with the same
   * key and request (in the same project and API endpoint) returns the
   * sandbox the first one made instead
   * of a new one, so a create whose response was lost can be retried safely.
   * Reusing a key with changed parameters can return `ConflictError`.
   * Reuse the same parameters when retrying and use a fresh key for a
   * different sandbox. A retried create returns
   * no fresh access token; the project API key manages the sandbox as usual.
   * When omitted the SDK mints a random key per call and reports it on
   * {@link SandboxCreateRequestTimeoutError} / {@link SandboxCreateConnectionError}
   * if the request itself fails before the server answers. The key is sent
   * verbatim; the server rejects a blank key, a key longer than 256 characters,
   * or one with characters outside printable ASCII with `400 BAD_REQUEST` (it
   * travels as an HTTP header).
   */
  readonly idempotencyKey?: string
}

/**
 * Options for {@link Daytona.create}.
 *
 * **Visible resources.** A sandbox boots with its CPU limit,
 * `resources.cpuMax * 2` vCPUs (the deployment cap when omitted), so `nproc`
 * reports that, not the guaranteed `cpu`. Tools that size themselves
 * from the CPU count (`pytest -n auto`, `make -j$(nproc)`) start one worker
 * per visible CPU; pass an explicit worker count when you need the guarantee
 * instead of the limit. Memory can instead start small and grow on demand up
 * to `memoryMaxMib` (the deployment cap when omitted): `/proc/meminfo` and
 * `free` then show the memory present now
 * (about the guaranteed `memoryMib` plus some headroom at first), not the limit,
 * while `sandbox.metrics()` reports the limit as the total. Programs that
 * size themselves from total memory at startup (a JVM's default heap, for
 * example) see the smaller figure; size them explicitly.
 */
export interface CreateSandboxOptions extends CreateRequestBaseOptions {
  /**
   * Preserve disk across stop/start and memory and processes across pause/resume.
   * Linux stop, start, pause, resume and fork require persistence.
   * Persistent Linux creation accepts volumes, but attached volumes prevent
   * pause and fork (409). Forks inherit persistence. When neither a per-create
   * policy nor a project lifecycle default overrides it, the platform lifetime
   * timeout pauses after 300 seconds instead of deleting.
   * Omitted or null uses the server default (false).
   */
  readonly persistent?: boolean
  /**
   * Create the sandbox with nested virtualization: it boots with `/dev/kvm`,
   * so it can run virtual machines of its own (an Android emulator, a nested
   * hypervisor). Omitted or null uses the server default (false). The
   * organization must have kvm sandboxes enabled; otherwise the create
   * rejects with `FeatureNotEnabledError` (403 `FEATURE_NOT_ENABLED`). A kvm
   * sandbox cannot be persistent and cannot have volumes, project secrets, a
   * desktop or a network policy; the API rejects such a create with
   * `BadRequestError`. `sandbox.kvm` reports the setting.
   */
  readonly kvm?: boolean
  /**
   * Provision a Linux desktop ({@link DesktopConfig}); `{}` asks for the
   * server's default, XFCE at 1280x720. Whether desktop creates are available
   * depends on the deployment: where they are not, the create rejects with
   * `FeatureNotEnabledError` (403 `FEATURE_NOT_ENABLED`). The sandbox's limits
   * (`resources.cpuMax` / `resources.memoryMaxMib`, or their defaults) must be at
   * least 1 core and 2048 MiB for XFCE, 2 cores and 8192 MiB for GNOME; lower limits
   * reject with `BadRequestError`.
   */
  readonly desktop?: DesktopConfig
  readonly volumes?: readonly VolumeMount[]
  /**
   * Environment variables, readable by any code in the sandbox: pass credentials
   * for HTTPS APIs as `secrets` instead, which reach only HTTPS requests to each
   * secret's allowed domains and never enter the sandbox.
   */
  readonly env?: Readonly<Record<string, string>>
  readonly resources?: Resources
  readonly cpuArch?: CpuArch
  readonly cpuType?: string
  readonly secrets?: readonly (string | SandboxSecretAttachment)[]
  readonly spot?: boolean
  readonly user?: string
  readonly networkPolicy?: NetworkPolicyInput | null
}

export interface CreateFromBuildOptions extends CreateSandboxOptions {
  readonly idleExpirySeconds?: number
  /** Image build budget in seconds; omitted, `0` or a value above about 24.8 days waits without a deadline. */
  readonly buildTimeoutSeconds?: number
}

export interface CreateSandboxFromSnapshotOptions extends CreateRequestBaseOptions {}

/**
 * Options for a macOS create. `resources` sizes the sandbox; omitted axes use
 * the API defaults.
 * CPU selectors do not apply.
 */
export interface CreateMacosSandboxOptions extends CreateRequestBaseOptions {
  /** Read-write disk volumes. Cannot be combined with `persistent: true`. */
  readonly volumes?: readonly VolumeMount[]
  /**
   * Environment variables, readable by any code in the sandbox: pass credentials
   * for HTTPS APIs as `secrets` instead, which reach only HTTPS requests to each
   * secret's allowed domains and never enter the sandbox.
   */
  readonly env?: Readonly<Record<string, string>>
  /**
   * Project secret names or attachments with environment aliases, as on `create`.
   * Values are write-only and restricted to each secret's allowed domains. Needs `read:secrets` permission.
   */
  readonly secrets?: readonly (string | SandboxSecretAttachment)[]
  /** Physical cores and MiB; omitted axes use the platform defaults. */
  readonly resources?: MacosResources
  /**
   * Desktop size in pixels. Persists across stop/start and pause/resume.
   * An explicit size requires `desktop_resolution` in the reservation's
   * `software.features`. Omit `desktop` to use 1280x800 on any Mac.
   */
  readonly desktop?: MacosDesktopConfig
  /**
   * Keep the sandbox's disk and machine across stop and start, and its memory
   * across pause and resume. A start can run on any Mac of the organization;
   * after a start on a different Mac, iCloud asks the user to sign in again.
   * Delete erases the disk. A reservation end or a Mac failure stops a
   * persistent sandbox that has started and never deletes it; a Mac failure
   * can lose its most recent writes.
   */
  readonly persistent?: boolean
  /**
   * Which Mac reservation the sandbox runs on. Omitted: any fitting reservation of the
   * organization in the region; when none fits and the organization's
   * auto-reserve setting allows it, the server buys a reservation. `'new'`: buy a
   * reservation of the cheapest model that fits. Any other value is a reservation
   * id as `reservations.list()` returns it.
   * When `networkPolicy.outboundProxy.transparentTcp` is `true`, or the image
   * received stand-in addresses, use an existing reservation. Neither `'new'`
   * nor auto-reserve is available.
   * A reservation ID uses only that reservation. An accepted create can wait
   * for space on a Mac until `createTimeoutSeconds`.
   */
  readonly reservation?: 'new' | (string & {})
  /**
   * Only with `reservation: 'new'`: whether the bought reservation renews itself
   * each period. The server defaults it to the organization's auto-reserve
   * setting. Rejected before posting otherwise.
   */
  readonly autoRenew?: boolean
  /**
   * Only with `reservation: 'new'`: the ID of the Mac model to buy
   * (`macModels.list()`; case and surrounding spaces are ignored). Omitted
   * buys the cheapest available model that fits; a blank one is refused before
   * the request (it names no model). The API answers `400` when
   * the sandbox cannot fit it and `ConflictError` `NO_MAC_AVAILABLE` when it is
   * unavailable. Rejected before posting without `reservation: 'new'`.
   */
  readonly model?: string
  /**
   * CA certificates to trust for TLS in the sandbox, each one PEM-encoded X.509
   * certificate, at most 4. Processes the sandbox's daemon starts trust them
   * through the usual CA bundle environment variables (`SSL_CERT_FILE`,
   * `REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS` and others), and the
   * platform's egress proxy trusts them for this sandbox's upstream
   * connections; apps that use the macOS system trust store do not. The API
   * validates the certificates.
   */
  readonly caCertificates?: readonly string[]
  /**
   * Network policy, as on `create`, effective from the sandbox's first boot.
   * Change it later with `sandbox.updateNetworkPolicy`.
   */
  readonly networkPolicy?: NetworkPolicyInput | null
}

/**
 * Options for a Windows create. Every option shared with {@link CreateSandboxOptions}
 * behaves as it does there unless its own comment says otherwise. There is no
 * `volumes`, `user`, `desktop`, `kvm`, `cpuArch` or `cpuType`.
 */
export interface CreateWindowsSandboxOptions extends CreateRequestBaseOptions {
  /**
   * Keep the disk across stop and start. The `stop` and `pause` lifecycle
   * actions need it; the API accepts `pause` only where Windows pause is
   * enabled for the organization.
   * Omitted or null uses the server default (false).
   */
  readonly persistent?: boolean
  /**
   * Environment variables, readable by any code in the sandbox: pass credentials
   * for HTTPS APIs as `secrets` instead, which reach only HTTPS requests to each
   * secret's allowed domains and never enter the sandbox.
   */
  readonly env?: Readonly<Record<string, string>>
  /** Cores and MiB. `cpuMax` is at most 16 cores, which is also the default. */
  readonly resources?: Resources
  readonly secrets?: readonly (string | SandboxSecretAttachment)[]
  readonly spot?: boolean
  /**
   * Network policy, as on `create`, effective from the sandbox's first boot.
   * The API refuses `outboundProxy` and `passthroughDomains` with
   * `BadRequestError`. While domain rules are not available on Windows
   * sandboxes, it also refuses `allowDomains`, and any policy together with
   * `secrets`.
   */
  readonly networkPolicy?: NetworkPolicyInput | null
}

/**
 * Options for a GPU create. Every option shared with {@link CreateSandboxOptions}
 * behaves as it does there. GPU sandboxes are never persistent and run on fixed
 * hardware, so there is no `persistent`, `spot`, `cpuArch` or `cpuType`.
 */
export interface CreateGpuSandboxOptions extends CreateRequestBaseOptions {
  /**
   * The GPU type: a {@link GpuType}, any other type name (sent unchanged), or
   * several in order of preference. Omitted or null uses the platform's
   * default type. The API checks the names and answers `400` with the valid
   * ones.
   */
  readonly gpuType?: GpuType | (string & {}) | readonly (GpuType | (string & {}))[]
  /**
   * The number of GPUs to attach (default 1). Only its type is checked
   * locally (an integer); the API owns the range.
   */
  readonly gpuCount?: number
  readonly volumes?: readonly VolumeMount[]
  /**
   * Environment variables, readable by any code in the sandbox: pass credentials
   * for HTTPS APIs as `secrets` instead, which reach only HTTPS requests to each
   * secret's allowed domains and never enter the sandbox. A GB10 create takes
   * neither `env` nor `secrets` yet.
   */
  readonly env?: Readonly<Record<string, string>>
  readonly resources?: Resources
  readonly secrets?: readonly (string | SandboxSecretAttachment)[]
  readonly user?: string
  readonly networkPolicy?: NetworkPolicyInput | null
}

/** The builder that makes an image: `builderSandbox` on `images.build()`, `buildFromContext()` and `pull()`. */
export interface BuilderSandboxOptions {
  /**
   * The region the build or import runs in: an ID that `daytona region list`
   * shows, but not a group of regions such as `earth`. It follows create's
   * rule: omitted, blank or `local` (any case, any surrounding whitespace) uses
   * the project's default region; any other value must be printable ASCII with
   * no leading or trailing whitespace. To choose where a sandbox runs, set the
   * region when you create it.
   */
  readonly region?: string
}

export interface BuildImageOptions {
  /**
   * Makes the image named and permanent. It may not start with a resource id
   * prefix (`img_`, `snap_`, `sbx_`, `vol_`, `fn_`; `ImageNameReservedError`).
   * A name that already exists for different content or import options throws
   * `ImageNameTakenError` and changes nothing; an identical named import
   * returns the existing image (a failed one is imported again).
   */
  readonly name?: string
  /**
   * Idle-retention window in seconds for an ANONYMOUS image: the image is
   * deleted once this long has passed without a sandbox being created from it
   * (every create restarts the clock). Only without `name`. Omitted ⇒ the
   * server maximum.
   */
  readonly idleExpirySeconds?: number
  /**
   * The region the build or import runs in, under the option's older name.
   * If `builderSandbox.region` is set too, a different region throws a
   * `BadRequestError` before any request.
   * @deprecated Use `builderSandbox: { region: '<region>' }`.
   */
  readonly region?: string
  /** The builder that makes the image: `builderSandbox: { region: '<region>' }` chooses the region the build or import runs in. */
  readonly builderSandbox?: BuilderSandboxOptions
  readonly cpuArch?: CpuArch
  /**
   * How long, in seconds, a build may wait for a builder before the server
   * fails it (`status: 'failed'`, `error: 'queue_timed_out'`): `-1` for the
   * maximum. Omitted, the server's default applies (one day). Once a builder
   * starts the build, its own execution limits apply instead.
   */
  readonly createTimeoutSeconds?: number
}

export interface CaptureImageOptions {
  /** Makes the image named and permanent; same rules as `BuildImageOptions.name`, and a name that already exists throws `ImageNameTakenError`. */
  readonly name?: string
  /**
   * Idle-retention window in seconds for an ANONYMOUS capture: deleted once
   * this long has passed without a sandbox being created from it. Only without
   * `name`. Same rule as `images.build`: omitted or `-1` ⇒ the server maximum
   * (7 days by default); above it ⇒ 400. Promote the image to keep it.
   */
  readonly idleExpirySeconds?: number
}

export interface WaitOptions {
  readonly until?: SandboxWaitState | readonly SandboxWaitState[]
  readonly timeoutSeconds?: number
}

export interface SandboxConnectOptions {
  /**
   * Toolbox URL already scoped to this sandbox.
   * The SDK sends this sandbox's toolbox credential there (the API key, a
   * project token, or a minted sandbox token), so pass only a URL you trust —
   * never one read from stored or user-supplied data. Omit it to use the URL
   * the API returns. It must be an absolute `http` / `https` URL with a host,
   * an optional port up to 65535 and no query or fragment; a `{sandboxId}` or
   * `{sandbox_id}` placeholder may appear only in its path. Whitespace and
   * control characters are refused anywhere, and the host must be an IPv6
   * literal or a name of ASCII letters, digits, `-._~!$&'()*+,;=` and
   * non-ASCII characters. The URL is checked before any request.
   */
  readonly toolboxUrl?: string
  /**
   * Token override for this sandbox's toolbox requests. A caller-supplied token is
   * used verbatim and never silently replaced: its expiry surfaces as a 401.
   * Without one, a handle with an API key or a JWT client's project token mints and refreshes
   * short-lived sandbox access tokens transparently.
   */
  readonly accessToken?: string
  /** Auto-delete when disposed with `await using`; defaults to false. */
  readonly autoDelete?: boolean
}

export interface SandboxDto {
  id: string
  /** Sandbox class (`linux` | `macos` | `windows` | `gpu`); the authoritative class when present. */
  class?: SandboxClass | string
  name?: string
  image?: { readonly id: string; readonly name?: string | null } | null
  status?: string
  /** Reserved CPU (the guarantee), in cores (1 core = 2 vCPUs). */
  cpu?: number
  /** CPU limit (the boot shape), in cores, a multiple of 0.5. */
  cores_max?: number | null
  memory_mib?: number
  memory_max_mib?: number | null
  disk_mib?: number
  disk_max_mib?: number | null
  error?: string | null
  labels?: unknown
  spot?: boolean | null
  spot_evicted_at?: string | null
  kvm?: boolean | null
  gpu_count?: number | null
  gpu_type?: string | null
  toolboxProxyUrl?: string
  toolbox_proxy_url?: string | null
  region_id?: string
  image_build_id?: string | null
  user?: string | null
  snapshot?: { readonly id: string; readonly name?: string | null } | null
  /** macOS only: set on the `running` that ends a resume; null otherwise. */
  mac_boot_mode?: string | null
  /** macOS only: the reservation selected for this sandbox. `GET /sandboxes/search` items omit it. */
  reservation_id?: string | null
  /** macOS only: SHA-256 fingerprints of the sandbox's CA certificates; omitted when empty. */
  ca_certificate_fingerprints?: readonly string[] | null
  /** Whether writable state survives stop/start and, on Linux, memory survives
   * pause/resume; absent on `GET /sandboxes/batch-wait` items. */
  persistent?: boolean | null
  /** The stored desktop settings (the create's, or for a restored or forked
   * sandbox its source's); absent when it has no desktop, and on
   * `GET /sandboxes/batch-wait` snapshots. */
  desktop?: { readonly environment: string; readonly resolution: { readonly width: number; readonly height: number } } | null
  lifecycle_policy?: SandboxLifecycleDto | null
  /**
   * Present on `GET /sandboxes/search` items; absent
   * on the plain list. `created_at` is always set on a search item; the other
   * timestamps and `forked_from` are `null` when the sandbox has no such event.
   */
  created_at?: string | null
  updated_at?: string | null
  last_activity_at?: string | null
  started_at?: string | null
  stopped_at?: string | null
  forked_from?: string | null
  /** Whether a start, resume or restart the sandbox accepted has not reached `running` yet. */
  start_pending?: boolean | null
  /** Why the last accepted start, resume or restart ended without running the sandbox (`QUEUE_TIMEOUT`). */
  last_error?: string | null
  /** When the pending start, resume or restart stops waiting for capacity; absent when none is pending. */
  start_timeout_at?: string | null
  /** Increases on every change of the sandbox. */
  version?: number | null
  /** The SSH gateway for the sandbox's region; list and search items may omit it. */
  ssh_gateway_host?: string | null
  ssh_gateway_port?: number | null
  /** Per-item cursor on search results. */
  cursor?: string
}

/** @internal */
export type CreateSandboxResponse = api.CreateSandboxResponse

/** Options for {@link Sandbox.createAccessToken}. */
export interface CreateAccessTokenOptions {
  /**
   * Requested operation subset (the sandbox-operation vocabulary: `toolbox`,
   * `toolbox:exec`, `toolbox:fs`, `toolbox:git`, `desktop`, `ssh`,
   * `sandbox:stop`, `sandbox:pause`, `sandbox:delete`). Omitted = the
   * minter's full grantable set; `[]` is a valid ports-only grant. Unknown
   * operations are a 400, never a silent narrowing. `toolbox:git` without
   * `toolbox:exec` covers the git operations except writing git config:
   * `git.setConfig()` with such a token throws `ForbiddenError` (403);
   * `git.getConfig()` still works.
   */
  readonly operations?: readonly string[]
  /**
   * Private-preview ports the token may reach. Omitted = all; `[]` = none.
   * The sandbox daemon's ports 2280, 2281 and 22220 are never preview ports
   * and are refused with `BadRequestError` before any request.
   */
  readonly ports?: readonly number[]
  /** Token lifetime in seconds; omitted = the deployment default, capped server-side. */
  readonly ttlSeconds?: number
}

/**
 * A short-lived per-sandbox access token (`POST …/access-token`).
 *
 * `accessToken` is a bearer for sandbox services (toolbox, SSH, desktop,
   * private previews) and for the self-service API routes named by
 * `operations`. It expires at `expiresAt` (RFC 3339) and cannot be refreshed —
 * mint a fresh one with {@link Sandbox.createAccessToken} instead. `ports` is
 * the granted private-preview port set; `undefined` means every port.
 */
export interface SandboxAccessToken {
  readonly accessToken: string
  readonly tokenType: string
  readonly expiresAt: string
  readonly operations: readonly string[]
  readonly ports?: readonly number[]
}

export type { AuditActionList, AuditActionGroup, ProjectApiKey, ProjectApiKeyContext, ProjectBudget, OrganizationLimits, UsageLimit, SandboxLimits, ImageBuildLimits, StorageLimits, SandboxResourceLimits, MemberLimits } from './accountTypes.js'

export type JsonValue = string | number | boolean | null | readonly JsonValue[] | { readonly [key: string]: JsonValue }

export interface FindByNameOptions {
  readonly region?: string
}

/** Options for `Daytona.getLimits`. */
export interface GetLimitsOptions {
  /**
   * The organization to read. Defaults to the API key's organization;
   * required when the client authenticates with `jwtToken`.
   */
  readonly organizationId?: string
}

export type SearchSort = 'created_at' | 'updated_at' | 'last_activity_at' | 'name' | 'cores' | 'memory_mib' | 'disk_mib'
export type SearchOrder = 'asc' | 'desc'
/**
 * A search bound: an RFC 3339 timestamp without a leap second (year 0001-9999,
 * a real calendar date), checked and sent exactly as written; or a `Date`,
 * sent in UTC (`toISOString()`), so its UTC instant must fall in years 0001-9999.
 */
export type SearchTimestamp = Date | string

/**
 * Filters for `Daytona.search()`.
 *
 * `states`, `sandboxClass` and `region` take a single value or a list. `states`
 * uses the SDK lifecycle names. `labels` is sent as a JSON object string
 * (containment match); numeric bounds and timestamp starts are inclusive;
 * timestamp ends are exclusive.
 */
export interface SandboxSearchFilters {
  /**
   * Free text, matched word by word: a sandbox matches when any word of `q` is
   * a word of its name or image reference (whole words, no prefix matching:
   * use `namePrefix` / `imageRefPrefix`). A `q` shaped like a sandbox id also
   * matches that sandbox. Results follow `sort` / `order` (newest first by
   * default), not relevance.
   */
  readonly q?: string
  /** SDK lifecycle states; `creating` and `error` each match multiple server states. */
  readonly states?: Exclude<SandboxState, 'unknown'> | readonly Exclude<SandboxState, 'unknown'>[]
  /** A single value or a list (any-of). */
  readonly sandboxClass?: SandboxClass | readonly SandboxClass[]
  /**
   * A single value or a list (any-of) over region IDs. A region that contains
   * other regions (a geo group, or `earth`) matches every region inside it; an
   * unknown region is a `BadRequestError` from the API.
   */
  readonly region?: string | readonly string[]
  readonly imageRef?: string
  readonly imageRefPrefix?: string
  /** Containment: every listed label must match. */
  readonly labels?: Readonly<Record<string, string>>
  /** Filter by persistence; omitted (or JavaScript null) leaves both kinds. */
  readonly persistent?: boolean
  readonly spot?: boolean
  /** Sandboxes forked from this sandbox id. */
  readonly forkedFrom?: string
  /** Inclusive bounds on `cores_max` (the CPU limit), in cores (1 core = 2 vCPUs). */
  readonly minCores?: number
  readonly maxCores?: number
  readonly minMemoryMib?: number
  readonly maxMemoryMib?: number
  readonly minDiskMib?: number
  readonly maxDiskMib?: number
  readonly createdStartAt?: SearchTimestamp
  readonly createdEndAt?: SearchTimestamp
  readonly updatedStartAt?: SearchTimestamp
  readonly updatedEndAt?: SearchTimestamp
  readonly lastActivityStartAt?: SearchTimestamp
  readonly lastActivityEndAt?: SearchTimestamp
  /** Defaults to `created_at`. */
  readonly sort?: SearchSort
  /** Defaults to `desc`. */
  readonly order?: SearchOrder
}

/** Every `Daytona.search()` option (`GET /sandboxes/search`). */
export interface SearchSandboxesOptions extends SandboxSearchFilters {
  /** Server-side prefix on the name. */
  readonly namePrefix?: string
  /** Server-side prefix on the id. */
  readonly idPrefix?: string
  /** An integer from 1 to 200; anything else is `BadRequestError` before any request. */
  readonly limit?: number
  /** Opaque; bound to the filter + sort that produced it. */
  readonly cursor?: string
}

/** One page of `Daytona.list()`; filtering belongs to `search()`. */
export interface ListSandboxesOptions {
  readonly cursor?: string
  readonly limit?: number
}

/**
 * A sandbox HTTP preview endpoint. When `public` is `true`, `url` opens without
 * any credential (see {@link PortsService.expose}); otherwise it needs a
 * preview token.
 */
export interface PreviewEndpoint {
  readonly port: number
  readonly public: boolean
  readonly url: string
  readonly createdAt?: string
}

/**
 * Preview URL plus an access token for one sandbox port.
 *
 * Send `token` in the `X-Daytona-Preview-Token` header to reach a private
 * endpoint; without a credential the request returns 401. When `token` is a
 * sandbox access token (a JWT) it also works as `Authorization: Bearer` or
 * `?daytona_token=`; an opaque preview token works only in the header.
 * Public endpoints set `token` to `''` and need no credential.
 *
 * For a private URL that carries its own token (no headers, time-limited), use
 * {@link PortsService.signedPreviewLink}. For a URL that opens without any
 * credential, expose the port with `{ public: true }` ({@link PortsService.expose}).
 *
 * @example
 * ```ts
 * const link = await sandbox.ports.previewLink(8080)
 * const response = await fetch(link.url, {
 *   headers: { 'X-Daytona-Preview-Token': link.token },
 * })
 * ```
 */
export interface PreviewLink {
  readonly url: string
  readonly token: string
  /** Absent when the preview token has no readable expiry. */
  readonly expiresAt?: string
}

/**
 * Private, time-limited URL for one sandbox port that carries its own token.
 *
 * The token is embedded in the hostname, so no request headers are needed, but
 * the URL is not credential-free: anyone who holds it can open the port until
 * it expires. For a URL that needs no credential, expose the port with
 * `{ public: true }` ({@link PortsService.expose}). The link expires at
 * `expiresAt` (RFC 3339). Expire it early with
 * {@link PortsService.expireSignedPreviewLinks}, which expires every signed
 * preview link of the sandbox.
 */
export interface SignedPreviewLink {
  readonly url: string
  readonly token: string
  /** When the link stops resolving (RFC 3339). The contract requires it: a
   * response without it is a `BadRequestError`. */
  readonly expiresAt: string
}

export interface SystemMetrics {
  readonly timestamp: string
  readonly cpuCount: number
  readonly cpuUtilization: number
  readonly memoryUsageBytes: number
  readonly memoryTotalBytes: number
  readonly diskUsageBytes: number
  readonly diskTotalBytes: number
}

export type ProcessKind = 'exec' | 'pty' | 'code' | 'session'
export type ProcessReportedKind = ProcessKind | 'unknown'
export const PROCESS_KINDS = TOOLBOX_PROCESS_KINDS
type _ProcessKindsMatchContract = AssertExact<IsExact<Exclude<ProcessReportedKind, 'unknown'>, (typeof TOOLBOX_PROCESS_KINDS)[number]>>

export type ProcessState = 'starting' | 'provisioning' | 'running' | 'terminal' | 'unknown'
export const PROCESS_STATES = TOOLBOX_PROCESS_STATES
type _ProcessStatesMatchContract = AssertExact<IsExact<Exclude<ProcessState, 'unknown'>, (typeof TOOLBOX_PROCESS_STATES)[number]>>

export type ProcessSignal = 'TERM' | 'KILL' | 'INT' | 'HUP' | 'QUIT' | 'USR1' | 'USR2'
export type ProcessReason = 'exited' | 'signaled' | 'timed_out' | 'lost' | 'failed' | 'unknown'
export const PROCESS_REASONS = TOOLBOX_PROCESS_REASONS
type _ProcessReasonsMatchContract = AssertExact<IsExact<Exclude<ProcessReason, 'unknown'>, (typeof TOOLBOX_PROCESS_REASONS)[number]>>

export type KeepLogs = 'until_cleanup' | 'on_exit_ttl' | 'none'
export type ProcessKeepLogs = KeepLogs | 'unknown'
export const PROCESS_KEEP_LOGS = TOOLBOX_KEEP_LOGS
type _ProcessKeepLogsMatchContract = AssertExact<IsExact<Exclude<ProcessKeepLogs, 'unknown'>, (typeof TOOLBOX_KEEP_LOGS)[number]>>

export type ProcessStdinMode = 'closed' | 'open' | 'unknown'
export const PROCESS_STDIN_MODES = TOOLBOX_PROCESS_STDIN_MODES
type _ProcessStdinModesMatchContract = AssertExact<IsExact<Exclude<ProcessStdinMode, 'unknown'>, (typeof TOOLBOX_PROCESS_STDIN_MODES)[number]>>

export type BuildLogDoneReason = 'terminal' | 'deadline' | 'not_applicable' | 'resource_deleted' | 'unknown'
export const BUILD_LOG_DONE_REASONS = API_BUILD_LOG_DONE_REASONS
type _BuildLogDoneReasonsMatchContract = AssertExact<IsExact<Exclude<BuildLogDoneReason, 'unknown'>, (typeof API_BUILD_LOG_DONE_REASONS)[number]>>

export type BuildLogGapReason = 'truncated' | 'unknown'
export const BUILD_LOG_GAP_REASONS = API_BUILD_LOG_GAP_REASONS
type _BuildLogGapReasonsMatchContract = AssertExact<IsExact<Exclude<BuildLogGapReason, 'unknown'>, (typeof API_BUILD_LOG_GAP_REASONS)[number]>>

export type DockerState = 'not_present' | 'disabled' | 'unmanaged' | 'deferred' | 'starting' | 'ready' | 'failed' | 'unsupported' | 'unknown'
export const DOCKER_STATES = TOOLBOX_DOCKER_STATES
type _DockerStatesMatchContract = AssertExact<IsExact<Exclude<DockerState, 'unknown'>, (typeof TOOLBOX_DOCKER_STATES)[number]>>

export type DockerOwner = 'none' | 'daemon' | 'entrypoint' | 'unknown'
export const DOCKER_OWNERS = TOOLBOX_DOCKER_OWNERS
type _DockerOwnersMatchContract = AssertExact<IsExact<Exclude<DockerOwner, 'unknown'>, (typeof TOOLBOX_DOCKER_OWNERS)[number]>>

export interface DockerStatus {
  readonly owner: DockerOwner
  readonly rawOwner: string
  readonly processId?: string
  readonly reason?: string
  readonly state: DockerState
  readonly rawState: string
}
export type PullVolumeStatus = 'pulled' | 'unchanged' | 'pending' | 'unknown'
export const PULL_VOLUME_STATUSES = TOOLBOX_PULL_VOLUME_STATUSES
type _PullVolumeStatusesMatchContract = AssertExact<IsExact<Exclude<PullVolumeStatus, 'unknown'>, (typeof TOOLBOX_PULL_VOLUME_STATUSES)[number]>>

export type ComputerUseDesktopFailureCode =
  | 'desktop_exited'
  | 'addon_crashed'
  | 'start_failed'
  | 'start_interrupted'
  | 'session_ended'
  | 'session_replaced'
  | 'state_corrupt'
  | 'state_persistence_failed'
  | 'unknown'
export const COMPUTER_USE_DESKTOP_FAILURE_CODES = TOOLBOX_COMPUTER_USE_DESKTOP_FAILURE_CODES
type _ComputerUseDesktopFailureCodesMatchContract = AssertExact<IsExact<Exclude<ComputerUseDesktopFailureCode, 'unknown'>, (typeof TOOLBOX_COMPUTER_USE_DESKTOP_FAILURE_CODES)[number]>>

export type ComputerUseActivityStatus = 'active' | 'inactive' | 'unknown'
export const COMPUTER_USE_ACTIVITY_STATUSES = TOOLBOX_COMPUTER_USE_ACTIVITY_STATUSES
type _ComputerUseActivityStatusesMatchContract = AssertExact<IsExact<Exclude<ComputerUseActivityStatus, 'unknown'>, (typeof TOOLBOX_COMPUTER_USE_ACTIVITY_STATUSES)[number]>>

export type ComputerUseDesktopEnvironment = 'xfce' | 'gnome' | 'unknown'
export const COMPUTER_USE_DESKTOP_ENVIRONMENTS = TOOLBOX_COMPUTER_USE_DESKTOP_ENVIRONMENTS
type _ComputerUseDesktopEnvironmentsMatchContract = AssertExact<IsExact<Exclude<ComputerUseDesktopEnvironment, 'unknown'>, (typeof TOOLBOX_COMPUTER_USE_DESKTOP_ENVIRONMENTS)[number]>>

export type ComputerUseDesktopState = 'not_started' | 'starting' | 'ready' | 'failed' | 'unknown'
export const COMPUTER_USE_DESKTOP_STATES = TOOLBOX_COMPUTER_USE_DESKTOP_STATES
type _ComputerUseDesktopStatesMatchContract = AssertExact<IsExact<Exclude<ComputerUseDesktopState, 'unknown'>, (typeof TOOLBOX_COMPUTER_USE_DESKTOP_STATES)[number]>>

/**
 * PTY terminal dimensions, in character cells. A size you pass has `cols` and
 * `rows` each an integer from 1 to 65535 (checked before the request); a
 * Windows sandbox takes at most 32767 and refuses a larger one with
 * `BadRequestError`. A size the sandbox reports (a process's `terminal`) may be
 * any positive 32-bit integer.
 */
export interface TerminalSize {
  readonly cols: number
  readonly rows: number
}

/**
 * Process metadata, as `process.get()` / `process.list()` report it.
 * Enum-backed fields are normalized to the values this release knows plus
 * `'unknown'`; the wire value is kept on the `raw*` sibling. `signal` is a
 * bare name (`'TERM'`), like {@link WaitResult.signal}. Timestamps are
 * RFC 3339 strings.
 */
export interface ProcessInfo {
  readonly id: string
  readonly kind: ProcessReportedKind
  readonly rawKind: string
  readonly state: ProcessState
  readonly rawState: string
  readonly cwd: string
  readonly stdin: ProcessStdinMode
  readonly rawStdin: string
  readonly keepLogs: ProcessKeepLogs
  readonly rawKeepLogs: string
  readonly createdAt: string
  readonly system: boolean
  readonly name?: string
  /** The tag the process was created with; a session command carries its session's tag. Never changes. */
  readonly tag?: string
  readonly pid?: number
  readonly sessionId?: string
  readonly argv?: readonly string[]
  readonly shellCommand?: string
  readonly code?: string
  readonly language?: string
  readonly shell?: string
  readonly resolvedShell?: string
  readonly login?: boolean
  readonly user?: string
  /** Server-side deadline in seconds. */
  readonly executionTimeoutSeconds?: number
  readonly terminal?: TerminalSize
  readonly exitCode?: number
  readonly signal?: string
  readonly reason?: ProcessReason
  readonly rawReason?: string
  readonly startedAt?: string
  readonly exitedAt?: string
  readonly truncatedHead: boolean
  readonly firstAvailableCursor?: string
  readonly lastCursor?: string
}

/**
 * How a process ended, or `reason: 'timed_out'` when the wait expired first.
 * `exitCode` and `signal` are set only when the sandbox reported them; the
 * SDK never fills them in. `reason` is normalized (`'unknown'` for a value
 * this release does not know, kept on `rawReason`).
 */
export interface WaitResult {
  readonly reason: ProcessReason
  readonly exitCode?: number
  readonly signal?: string
  readonly rawReason?: string
}

/**
 * What to execute, as the first argument of `process.start()` / `process.run()` /
 * `sandbox.exec()`: a shell command string, or an object naming exactly one of
 * `cmd` (shell) or `argv` (exec, no shell — the safe form for untrusted
 * arguments). Mirrors Python's `command=` / `argv=` keywords.
 */
export type ProcessCommand = string | { readonly cmd: string; readonly argv?: never } | { readonly argv: readonly string[]; readonly cmd?: never }

/** Retention for `run()` / `session.run()` / `sandbox.exec()`: the output is read back from the log, so `'none'` is not accepted. */
export type RunKeepLogs = Exclude<KeepLogs, 'none'>

export interface ProcessStartOptions {
  readonly name?: string
  /** Groups this process for `list({ tag })` and `killAll({ tag })`: a safe identifier (`[A-Za-z0-9._-]`, 1-128 characters, not `.` or `..`). */
  readonly tag?: string
  readonly cwd?: string
  /** Extra environment variables, readable by the process and everything it starts: pass credentials for HTTPS APIs as project secrets attached to the sandbox instead. */
  readonly env?: Readonly<Record<string, string>>
  readonly user?: string
  readonly shell?: string
  readonly login?: boolean
  /** `'open'` keeps stdin open for `handle.writeStdin()`; default `'closed'`. */
  readonly stdin?: StdinMode
  /** Server-side deadline in seconds; the sandbox kills the process tree when it expires. Omitted or `0` means no deadline. */
  readonly executionTimeoutSeconds?: number
  /** How long the sandbox keeps the process record and log (default `'on_exit_ttl'`). */
  readonly keepLogs?: KeepLogs
}

export interface RunOptions extends Omit<ProcessStartOptions, 'keepLogs' | 'stdin'> {
  /** Only `'closed'` (default): `run()` returns no handle to write to; use `start()` for open stdin. */
  readonly stdin?: 'closed'
  /** How long the sandbox keeps the process log (default `'on_exit_ttl'`). */
  readonly keepLogs?: RunKeepLogs
  /** Caller wait budget in seconds; omitted or `0` waits until the process ends. Expiry does not kill the process. */
  readonly timeoutSeconds?: number
  /**
   * Aborting it ends the call: the in-flight request is cancelled, nothing
   * more is sent, and the call rejects with the cancellation error
   * (`REQUEST_CANCELLED`, 499, with the signal's reason as `cause`). An
   * already aborted signal sends no request. The process keeps running in the
   * sandbox: to stop it, `start()` it instead and `kill()` its handle.
   */
  readonly signal?: AbortSignal
}

/** Options of `pty.start()` / `pty.attach()`. */
export interface PtyStartOptions {
  /** Terminal size; 80 columns by 24 rows when omitted (see {@link TerminalSize} for the limits). */
  readonly terminal?: TerminalSize
  readonly cwd?: string
  /** Extra environment; `TERM` defaults to `xterm-256color` unless set here. The PTY's process and everything it starts can read it: pass credentials for HTTPS APIs as project secrets attached to the sandbox instead. */
  readonly env?: Readonly<Record<string, string>>
  readonly name?: string
  readonly user?: string
  readonly shell?: string
  readonly login?: boolean
  /** Default `'open'`. */
  readonly stdin?: StdinMode
  /** Server-side deadline in seconds; omitted or `0` means no deadline. */
  readonly executionTimeoutSeconds?: number
  /** Default `'until_cleanup'`. */
  readonly keepLogs?: KeepLogs
  /** Groups the PTY for `list({ tag })` and `killAll({ tag })` (a safe identifier, as for `tag` on start). */
  readonly tag?: string
}

/** Options of `handle.attach()`. */
export interface PtyAttachOptions {
  /**
   * Replay the terminal's output written after this log cursor (from
   * `logs()` or `streamLogs()`) before live output. Omitted: live output
   * only. A cursor the sandbox no longer has, or does not accept, ends the
   * connection with `ConnectionError`.
   */
  readonly cursor?: string
}

export type StdinMode = 'closed' | 'open'

/** `process.run()` result: how the process ended plus its collected output. */
export interface ProcessResult extends WaitResult {
  readonly processId: string
  readonly output: string
  readonly stdout: string
  readonly stderr: string
  /** The log frames the output was collected from. */
  readonly logs: readonly LogFrame[]
}

/** One replayable process log frame. */
export interface LogFrame {
  readonly cursor: string
  readonly channel: 'stdout' | 'stderr' | 'pty' | 'setup' | (string & {})
  readonly data: string
  /** When the frame was written, in Unix milliseconds. */
  readonly timestampMs: number
}

/** One page of a process log (`logs()`). */
export interface LogPage {
  /** The frames in this page. */
  readonly items: readonly LogFrame[]
  /** The cursor to pass to the next `logs()` call to continue after this page. */
  readonly nextCursor: string
  /** Whether retention removed frames older than this page. */
  readonly truncatedHead: boolean
  /** Whether the process has ended and no frame follows this page. */
  readonly eof: boolean
  /** The cursor of the oldest frame still kept, when older ones were removed. */
  readonly firstAvailableCursor?: string
}

/** `streamLogs()`: one log frame. */
export interface StreamLogFrameEvent {
  readonly type: 'log'
  readonly cursor: string
  readonly frame: LogFrame
}

/** `streamLogs()`: the process became terminal. */
export interface StreamLogStateEvent {
  readonly type: 'state'
  readonly cursor: string
  readonly result: WaitResult
}

/** `streamLogs()`: frames before `firstAvailableCursor` were evicted. */
export interface StreamLogWarningEvent {
  readonly type: 'warning'
  readonly cursor: string
  readonly message: string
  readonly firstAvailableCursor: string
}

/** `streamLogs()`: the log is complete; the stream ends after this event. */
export interface StreamLogEofEvent {
  readonly type: 'eof'
  readonly cursor: string
}

export type StreamLogEvent = StreamLogFrameEvent | StreamLogStateEvent | StreamLogWarningEvent | StreamLogEofEvent

export interface LogsOptions {
  readonly cursor?: string
  readonly limit?: number
  /**
   * `'text'` (default) or `'base64'`: each frame's `data` is then standard
   * padded base64 (RFC 4648 section 4, `+/` alphabet with `=` padding), which
   * `Buffer.from(data, 'base64')` (Node.js) or `atob(data)` decodes.
   */
  readonly encoding?: 'text' | 'base64'
  /**
   * Aborting it cancels the read; the call rejects with the cancellation
   * error (`DaytonaError`, 499, `REQUEST_CANCELLED`, the signal's reason as
   * `cause`).
   */
  readonly signal?: AbortSignal
}

export interface StreamLogsOptions extends LogsOptions {
  /** Aborting it ends the stream with the runtime's `AbortError`, as `fetch` does. */
  readonly signal?: AbortSignal
}

/** Options of `process.killAll()`. */
export interface KillAllOptions {
  /** The tag whose processes to kill: a safe identifier (`[A-Za-z0-9._-]`, 1-128 characters, not `.` or `..`). */
  readonly tag: string
  /** How long to wait for them to exit, in seconds: more than 0 and at most 60 (default 10). */
  readonly timeoutSeconds?: number
}

export interface WaitProcessOptions {
  /** Caller wait budget in seconds; omitted or `0` waits until the process ends. */
  readonly timeoutSeconds?: number
  /**
   * Aborting it ends the wait: the in-flight request is cancelled and the
   * call rejects with the cancellation error (`REQUEST_CANCELLED`, 499,
   * with the signal's reason as `cause`). The process keeps running;
   * `kill()` stops it.
   */
  readonly signal?: AbortSignal
}

export interface KillOptions {
  /** Default `'TERM'`. A bare name, matched case-insensitively. */
  readonly signal?: ProcessSignal
  /** Send `escalateTo` if the process is still running this many seconds later (at most 600). */
  readonly escalateAfterSeconds?: number
  /** Default `'KILL'`; only with `escalateAfterSeconds`. */
  readonly escalateTo?: ProcessSignal
}

export interface ProcessListOptions {
  /** Only processes created with this tag (a safe identifier, as for `tag` on start). */
  readonly tag?: string
  readonly state?: 'running' | 'terminal' | 'all'
  readonly kind?: ProcessKind
  readonly sessionId?: string
  readonly name?: string
  readonly pid?: number
}

/** One filesystem entry (`fs.list()` / `fs.stat()`). */
export interface FileInfo {
  readonly name: string
  readonly path: string
  readonly size: number
  readonly isDir: boolean
  /** Symbolic file mode, e.g. `-rw-r--r--`. */
  readonly mode: string
  /** Octal permission bits, e.g. `0644`. */
  readonly permissions: string
  readonly owner: string
  readonly group: string
  /** RFC 3339 modification time. */
  readonly modifiedAt: string
  /** The modification time as the sandbox formats it; prefer `modifiedAt`. */
  readonly modTime: string
}

/** One matching line from `fs.grep()`. */
export interface FileMatch {
  readonly file: string
  /** One-based line number. */
  readonly line: number
  readonly content: string
}

/** One file's outcome from `fs.replace()`. */
export interface ReplaceResult {
  readonly file: string
  readonly success: boolean
  readonly error?: string
}

export interface FilePermissionsOptions {
  readonly mode?: string
  readonly owner?: string
  readonly group?: string
  /**
   * Total deadline of this call in seconds, replacing the client's
   * `requestTimeoutSeconds` (a slow sandbox file system can outlast it); `0`, or a
   * value above 2,147,483.647 (about 24.8 days), is no limit. Omitted, the
   * client's request timeout applies. A negative or non-finite value (or one
   * that is not a number) throws `BadRequestError` before any request. A
   * timeout ends the call, not the work in the sandbox.
   */
  readonly timeoutSeconds?: number
}

export interface BulkWriteFile {
  readonly path: string
  readonly bytes: number
}

export interface BulkWriteResult {
  readonly files: readonly BulkWriteFile[]
  readonly errors: readonly string[]
}

export interface BulkReadError {
  readonly path: string
  readonly code?: string
  readonly message: string
  readonly source?: string
}

export interface BulkReadResult {
  readonly files: Readonly<Record<string, Uint8Array>>
  readonly errors: readonly BulkReadError[]
}

/** One entry of {@link GitStatus.fileStatus}. */
export interface GitFileStatus {
  readonly name: string
  readonly staging: string
  readonly worktree: string
  /** For a rename, the original path; otherwise empty. */
  readonly extra: string
}

export interface GitStatus {
  readonly currentBranch: string
  readonly ahead: number
  readonly behind: number
  readonly branchPublished: boolean
  readonly fileStatus: readonly GitFileStatus[]
}

export interface GitCommitResponse {
  readonly hash: string
}

/** One commit from `git.history()`. */
export interface GitCommit {
  readonly hash: string
  readonly message: string
  readonly author: string
  readonly email: string
  /** RFC 3339 author timestamp. */
  readonly timestamp: string
}

export type GitConfigScope = 'global' | 'local'

export interface GitRemote {
  readonly name: string
  readonly url: string
}

/**
 * Options of `interpreter.run()` / `sandbox.runCode()`. Without `context` (or
 * `isolated`) runs share kernel state per `language` (default `'python'`).
 * `context` selects an interpreter context by handle, `toJSON()` identity or
 * id; an id needs `language`. `env` applies to context-free and isolated
 * runs; a context takes its environment when it is created.
 */
export interface InterpreterRunOptions {
  /**
   * `'python'`, `'typescript'` or `'javascript'` (case-sensitive). For a
   * context-free or isolated run, any other value throws
   * `UnsupportedOperationError` (400) before a kernel is provisioned, and
   * `KernelUnavailableError` (503) means a supported language's kernel failed
   * to install or start. With a context handle or `toJSON()` identity, a
   * language that differs from the context's language throws
   * `BadRequestError` before any request; a bare context id takes `language`
   * as the context's language.
   */
  readonly language?: 'python' | 'typescript' | 'javascript' | (string & {})
  readonly context?: string | InterpreterContextReference | InterpreterContextJSON
  readonly isolated?: boolean
  /**
   * The working directory of the context the run creates: an `isolated`
   * run's throwaway context, or the language's shared context when this
   * context-free run starts it (the language's first context-free run). A context's
   * directory is fixed when it is created: against one that already exists,
   * omit `cwd` or pass that context's directory; a different one throws
   * `UnsupportedOperationError` (400) and the code does not run. For another
   * directory, use `createContext({ cwd })`.
   */
  readonly cwd?: string
  /**
   * Environment of a context-free or isolated run; a context takes its
   * environment when it is created. The language's shared context keeps the
   * environment of the run that started it: a later context-free run with a
   * different non-empty `env` throws `UnsupportedOperationError` (400) and
   * the code does not run. The code can read these variables: pass
   * credentials for HTTPS APIs as project secrets attached to the sandbox
   * instead.
   */
  readonly env?: Readonly<Record<string, string>>
  /**
   * Caller wait budget in seconds; omitted or `0` waits unbounded. It is
   * enforced client-side and covers the whole run:
   *
   * - Time queued in the SDK behind another run of this client in the same
   *   context counts. A run whose budget runs out while queued in the SDK
   *   returns a result with `process.reason` `'timed_out'` without being
   *   submitted, and nothing is interrupted.
   * - The setup requests (creating an `isolated` run's throwaway context, then
   *   submitting the code) are bounded by the budget left. One that outlives
   *   it throws `ClientTimeoutError` (408, `REQUEST_TIMEOUT`), and an isolated
   *   run whose context creation used up the budget throws
   *   `RequestTimeoutError` (408, `REQUEST_TIMEOUT`) without running the code.
   *   The throwaway context is deleted (best effort) either way.
   * - When the budget runs out during the run, the SDK interrupts the kernel
   *   (like ^C) and waits up to about 15 more seconds for the run to stop
   *   before returning the interrupted result, so a run can take up to about
   *   15 seconds longer than `timeoutSeconds` (up to about 25 when an older
   *   sandbox cannot take the interrupt at once and the SDK keeps retrying
   *   it). A run already submitted to the sandbox that has not reached its
   *   kernel yet (the kernel is still starting, or the run waits in the
   *   sandbox behind a run from another client) ends at once with
   *   `process.reason` `'signaled'` and does not run. A TypeScript or JavaScript kernel that
   *   has not stopped the run 10 seconds after the interrupt is killed by the
   *   sandbox: the run normally ends `'signaled'` (it can still return
   *   `'timed_out'` when the sandbox is slow to clean up the killed kernel),
   *   the kernel's state is lost, and its context follows the rule for a
   *   kernel that stopped (see `interpreter.run()`).
   */
  readonly timeoutSeconds?: number
  /**
   * Aborting it ends the call: the in-flight request is cancelled and the
   * call rejects with the cancellation error (`REQUEST_CANCELLED`, 499, with
   * the signal's reason as `cause`). An already aborted signal sends no
   * request, and a run waiting behind another in its context leaves the
   * queue. The code keeps running in its kernel: an interrupt or a deleted
   * context stops it. An isolated run still tries to delete its context (best
   * effort) before it rejects, and once `timeoutSeconds` has expired the SDK's interrupt
   * request is not cut short by an abort.
   */
  readonly signal?: AbortSignal
}

/** Options of `context.run()`: the context fixes the language, working directory and environment. */
export interface InterpreterContextRunOptions {
  /**
   * The context's working directory is fixed when it is created: omit `cwd`
   * or pass that directory. A different one throws
   * `UnsupportedOperationError` (400) and the code does not run.
   */
  readonly cwd?: string
  /**
   * Caller wait budget in seconds; omitted or `0` waits unbounded. A run
   * whose budget runs out while queued behind another run in this context
   * returns a result with `process.reason` `'timed_out'` without starting; a
   * code submission that outlives the budget left throws `ClientTimeoutError`
   * (408, `REQUEST_TIMEOUT`); a run whose budget runs out while it runs is
   * interrupted, and the SDK waits up to about 15 more seconds (up to about
   * 25 when the interrupt has to be retried) for it to stop, as for
   * `interpreter.run()`.
   */
  readonly timeoutSeconds?: number
  /**
   * Aborting it ends the call: the in-flight request is cancelled, nothing
   * more is sent, and the call rejects with the cancellation error
   * (`REQUEST_CANCELLED`, 499, with the signal's reason as `cause`). An
   * already aborted signal sends no request. The code keeps running in its
   * kernel: an interrupt or a deleted context stops it.
   */
  readonly signal?: AbortSignal
}

/** An interpreter context's serialized identity (`context.toJSON()`), the same shape the Python SDK writes. */
export interface InterpreterContextJSON {
  readonly sandboxId: string
  readonly contextId: string
  readonly language: string
}

/** Anything that names an interpreter context (an `InterpreterContext` handle is one). */
export interface InterpreterContextReference {
  readonly sandboxId: string
  readonly contextId: string
  readonly language: string
}

export interface InterpreterContextOptions {
  /**
   * `'python'`, `'typescript'` or `'javascript'` (case-sensitive). Any other
   * value throws `UnsupportedOperationError` (400) before a kernel is
   * provisioned; `KernelUnavailableError` (503) means a supported language's
   * kernel failed to install or start.
   */
  readonly language: 'python' | 'typescript' | 'javascript' | (string & {})
  readonly contextId?: string
  /** The context's working directory, fixed for its life. */
  readonly cwd?: string
  /** The context's environment, fixed for its life. Code run in the context can read it: pass credentials for HTTPS APIs as project secrets attached to the sandbox instead. */
  readonly env?: Readonly<Record<string, string>>
}

export interface InterpreterProcess extends WaitResult {
  /**
   * The code execution's process; absent when the run timed out while queued
   * behind earlier runs of its context and was never submitted.
   */
  readonly processId?: string
}

export interface InterpreterLogs {
  readonly stdout: string
  readonly stderr: string
}

export interface InterpreterError {
  readonly name: string
  readonly value: string
  readonly traceback: readonly string[]
}

export interface InterpreterOutput {
  readonly data: Readonly<Record<string, unknown>>
  readonly isMainResult: boolean
  readonly text?: string
  readonly html?: string
  readonly png?: string
  readonly svg?: string
  readonly json?: unknown
}

export interface InterpreterResult {
  readonly process: InterpreterProcess
  readonly results: readonly InterpreterOutput[]
  readonly logs: InterpreterLogs
  readonly error?: InterpreterError
}

/**
 * Where an image came from. `unknown` is a source kind this SDK release does
 * not know (a later API added it): `rawType` is the wire `source.type`, and the
 * source's other fields are not read. Handle it as "some other source" rather
 * than as an error.
 */
export type ImageSource =
  | { readonly type: 'registry'; readonly ref: string }
  | { readonly type: 'dockerfile'; readonly dockerfile: string }
  | { readonly type: 'named'; readonly name: string }
  | { readonly type: 'manifest'; readonly name: string }
  | { readonly type: 'unknown'; readonly rawType: string }

/** The status of one image build; `unknown` for a value this release does not know (`rawStatus` keeps it). */
export type ImageBuildStatus = (typeof API_IMAGE_BUILD_STATUSES)[number] | 'unknown'
/**
 * Who caused a failed image build: the Dockerfile's build command, the build's
 * time limit, the image size limit, or the platform; `unknown` for a value
 * this release does not know (`rawCause` keeps it).
 */
export type ImageBuildCause = (typeof API_IMAGE_BUILD_CAUSES)[number] | 'unknown'
/** Where an image build's charge stands; `unknown` for a value this release does not know (`rawChargeStatus` keeps it). */
export type ImageBuildChargeStatus = (typeof API_IMAGE_BUILD_CHARGE_STATUSES)[number] | 'unknown'

/**
 * One build of an image: one run of its Dockerfile on a dedicated builder.
 * `cause` and `error` are set only for a failed build; `endedAt` and
 * `billable` are absent while the build runs. `durationSeconds` is how long
 * the build ran, or, while it runs, the time elapsed so far. A build that
 * failed because of the platform is not charged. Timestamps are RFC 3339
 * strings.
 */
export interface ImageBuild {
  readonly id: string
  readonly imageId: string
  readonly status: ImageBuildStatus
  readonly rawStatus: string
  /** The builder's reserved CPU, in cores. */
  readonly cpu: number
  /** The builder's reserved memory, in MiB. */
  readonly memoryMib: number
  /** The region the build ran in. */
  readonly region: string
  readonly startedAt: string
  readonly durationSeconds: number
  readonly chargeStatus: ImageBuildChargeStatus
  readonly rawChargeStatus: string
  readonly createdAt: string
  readonly updatedAt: string
  readonly cause?: ImageBuildCause
  readonly rawCause?: string
  readonly error?: string
  readonly endedAt?: string
  readonly billable?: boolean
}

export interface ListImageBuildsOptions {
  readonly cursor?: string
  readonly limit?: number
}


export type VolumeState = (typeof API_VOLUME_STATUSES)[number] | 'unknown'
export type VolumeType = (typeof API_VOLUME_TYPES)[number] | 'unknown'

export type {
  MacResources, MacModel, MacPrice, MacTermPrice, MacCatalogModel, MacCatalogRegion, MacCatalog,
  MacReservation, MacReservationStatus, MacReservationEndReason, MacReservationOrigin,
  MacReservationFeature, MacReservationSoftware,
  MacReservationBatch, ListReservationsOptions, CreateReservationOptions,
  CreateReservationsBulkOptions, RenewReservationOptions, UpdateReservationOptions,
} from './macTypes.js'
