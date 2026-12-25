/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * Process-wide WaitHub for sandbox state events.
 *
 * One hub per process per (apiUrl, apiKey) identity, shared across `Daytona`
 * instances via ref-counting; WebSockets are shared by waits for the same destination.
 */

import { nestedDeeperThan } from './jsonDepth.js'
import type { AxiosHeaderValue, AxiosInstance } from 'axios'
import { credentialSafeDiagnostics } from '../diagnostics.js'
import { createHttpClient, inBrowser, sandboxState, strictUriEncode } from './http.js'
import {
  BadRequestError,
  ClientClosedError,
  ClientTimeoutError,
  ConnectionError,
  DaytonaError,
  AuthenticationError,
  ForbiddenError,
  NotFoundError,
  RequestTimeoutError,
  QueueTimeoutError,
  SandboxTerminalStateError,
  ServiceUnavailableError,
  createDaytonaError,
} from './errors/DaytonaError.js'
import type { SandboxDto, SandboxEventsConfig, SandboxState } from './types.js'
import { MAX_TIMER_DELAY_MS, badRequest, optionalSeconds } from './options.js'
import { READ_RETRY_MAX_DELAY_MS, READ_RETRY_MIN_DELAY_MS, isRetryableReadError, retryAfterMs } from './readRetry.js'
import { assertSandboxResponse, metadataFromSandbox } from './sandboxMetadata.js'
import { ambientText, hasLoneSurrogate, strip } from './pyText.js'
import { pathSegment } from './pathSegment.js'

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const SUBPROTOCOL = 'daytona.events.v1'
const TICKET_PROTOCOL_PREFIX = 'daytona.ticket.'

/**
 * The opaque events destination from the `x-daytona-cell` response header.
 * `''` when it is not set.
 *
 * @internal
 */
export function eventDestinationFromHeaders(headers: { readonly [name: string]: AxiosHeaderValue | undefined } | undefined): string {
  if (headers === undefined) return ''
  // Case-insensitive: axios keeps a header name's wire case, and an HTTP/1.1
  // response may spell it `X-Daytona-Cell`.
  for (const [name, value] of Object.entries(headers)) {
    if (name.toLowerCase() === 'x-daytona-cell' && value !== undefined && value !== null) return String(value)
  }
  return ''
}
const BACKOFF_BASE_MS = 250
const BACKOFF_CAP_MS = 30_000
const MAX_IDS_PER_FRAME = 1_000
/** The server closes a socket on a client frame longer than this (`limits.max_frame_bytes`): subscribe and unsubscribe frames are packed by encoded size too. */
const MAX_FRAME_BYTES = 65_536
const FALLBACK_RETRY_MS = 60_000
/**
 * The hub's own settings, in milliseconds: {@link SandboxEventsConfig} after
 * {@link eventsHubConfig} converted its seconds. Internal.
 */
export interface EventsHubConfig {
  readonly enabled?: boolean
  readonly reconcileIntervalMs?: number
  readonly idleCloseMs?: number
}

/**
 * The hub settings for a public {@link SandboxEventsConfig} (seconds → ms).
 * `null` is unset: `enabled` and `idleCloseSeconds` keep their defaults (as
 * Python's `None` does for `idle_close`; Python's `enabled=None` turns events
 * off instead, the documented exception), and `reconcileIntervalSeconds`
 * disables the timer, as `0` (as Python's `reconcile_interval=None` does).
 */
export function eventsHubConfig(config: SandboxEventsConfig | null | undefined): EventsHubConfig {
  // Validated (finite, non-negative) here, at construction; large values clamp
  // to the timer maximum where the hub arms them.
  const ms = (name: string, seconds: number | null | undefined): number | undefined => {
    const valid = optionalSeconds(name, seconds ?? undefined)
    return valid === undefined ? undefined : valid * 1000
  }
  const enabled: unknown = config?.enabled
  if (enabled != null && typeof enabled !== 'boolean') throw badRequest('events.enabled must be a boolean')
  const reconcile = config?.reconcileIntervalSeconds
  return {
    enabled: config?.enabled ?? undefined,
    reconcileIntervalMs: reconcile === null ? 0 : ms('events.reconcileIntervalSeconds', reconcile),
    idleCloseMs: ms('events.idleCloseSeconds', config?.idleCloseSeconds),
  }
}

/** The server's close code for a credential that is no longer valid. */
const CLOSE_UNAUTHORIZED = 4401
const TRANSIENT_FAILURE_THRESHOLD = 3
/** Consecutive `4401` closes before the waiters are told the credential
 *  cannot open a socket (see the socket loop). */
const MAX_CREDENTIAL_REFUSALS = 3
/**
 * The default `idleCloseMs` in a non-browser runtime where the events socket
 * cannot be released from the event loop (see `loopHolds`). Closing is then
 * the only way a script that never calls `close()` can exit, and every close
 * costs the next wait a ticket. A close at most every 10 s (6 mints a
 * minute) keeps a client well under the server's ticket-mint limit, which is
 * per API key, or per user across that user's platform tokens (the contract's
 * `limits.ticket_mints_per_minute_per_credential`).
 */
export const DEFAULT_IDLE_CLOSE_WITHOUT_UNREF_MS = 10_000
/** The largest server frame either SDK hub accepts (1 MiB). */
export const MAX_SERVER_FRAME_BYTES = 1 << 20
/** How long to wait before re-subscribing an id a budget refused. */
const REFUSED_RETRY_MS = 2_000
const RECONCILE_JITTER = 0.10
const KNOWN_IDS_CAP = 10_000
const DEFAULT_OPEN_TIMEOUT_MS = 30_000
const DEFAULT_CLOSE_GRACE_MS = 1_000
/** Liveness: while a socket has waiters, one ping after this much silence (no frame of any kind)... */
const DEFAULT_CLIENT_PING_AFTER_MS = 5_000
/** ...and no frame within this long of it: the socket is dead, so it is closed
 *  and replaced, its waiters still registered. The final check waits as long
 *  for this id's own answer after its re-subscribe. */
const DEFAULT_PONG_DEADLINE_MS = 10_000
/** The final check: a bounded wait the event stream decides (a wait read in
 *  batches has none), still pending with min(this, budget / 4) of its budget
 *  left, re-subscribes its id, and is read once (unheld, in a
 *  batch) if this id's own answer does not arrive within min(the pong
 *  deadline, half the budget then left); another id's frame or a pong does
 *  not count. See the README's "How waits work". */
const FINAL_CHECK_RESERVE_MS = 15_000
/** Batched reads: at most this many ids per `GET /sandboxes/batch-wait`... */
const BATCH_MAX_IDS = 200
/** Confirming reads that fall due within this window for ids of one endpoint (one socket) go out together (contract `client_rules.confirm`). */
const CONFIRM_WINDOW_MS = 20
/** ...held for at most this long when every id waits for one status... */
const BATCH_HOLD_MS = 30_000
/** ...re-issued no sooner than this after the previous request of the batch
 *  began, growing to the maximum while none of its sandboxes changed. */
const BATCH_MIN_INTERVAL_MS = 1_000
const BATCH_MAX_INTERVAL_MS = 2_000
/** The API refuses a query string longer than this many bytes... */
const BATCH_MAX_QUERY_BYTES = 12_288
/** ...so the ids of one request stay under this many encoded bytes, leaving
 *  room for the other parameters. */
const BATCH_MAX_ID_BYTES = 11_000
/** A batch-wait response with this header left out the sandboxes of some
 *  endpoints it could not read: an id it omits is unknown, not missing. */
const CELLS_FAILED_HEADER = 'x-daytona-cells-failed'
/** A batched read's own slack past its hold. */
const BATCH_READ_SLACK_MS = 5_000
/** The server's subscribe budget per socket: ids per second and the burst it
 *  allows. Subscribe frames wait for it. */
const SUBSCRIBE_IDS_PER_SECOND = 8_000
const SUBSCRIBE_BURST = 32_000
/** @internal The client rules the hub follows, pinned to the contract by a drift test. */
/**
 * When a wait of `budgetMs` re-subscribes its id (ms after it began: when
 * min(`reserveMs`, budget / 4) is left, times `spread`, the mark's ±10%
 * jitter), and how long the socket may then stay
 * silent before the one read: min(`pongDeadlineMs`, half the budget left), so
 * the read runs inside the budget.
 */
export function finalCheckSchedule(budgetMs: number, reserveMs: number, pongDeadlineMs: number, spread = 1): [number, number] {
  const left = Math.min(reserveMs, budgetMs / 4) * spread
  return [budgetMs - left, Math.min(pongDeadlineMs, left / 2)]
}

/** The failures of batch-wait requests: a failed read of every sandbox in the batch, which says nothing about any one of them (a 404 there is not a missing sandbox). */
const batchRequestFailures = new WeakSet<object>()

/** Whether `error` is the failure of a batch-wait request rather than a missing sandbox. */
export function isBatchRequestFailure(error: unknown): boolean {
  return typeof error === 'object' && error !== null && batchRequestFailures.has(error)
}

/** A response header's value, case-insensitively, or `''`. */
function headerValue(headers: unknown, name: string): string {
  if (headers === null || typeof headers !== 'object') return ''
  const getter = (headers as { get?: unknown }).get
  if (typeof getter === 'function') {
    const value: unknown = getter.call(headers, name)
    if (typeof value === 'string') return value
  }
  for (const [key, value] of Object.entries(headers as Record<string, unknown>)) {
    if (key.toLowerCase() === name) return typeof value === 'string' ? value : Array.isArray(value) ? value.join(',') : ''
  }
  return ''
}

export const CLIENT_RULES = {
  backoffBaseMs: BACKOFF_BASE_MS,
  backoffCapMs: BACKOFF_CAP_MS,
  maxIdsPerFrame: MAX_IDS_PER_FRAME,
  clientPingAfterMs: DEFAULT_CLIENT_PING_AFTER_MS,
  clientPongDeadlineMs: DEFAULT_PONG_DEADLINE_MS,
  finalCheckReserveMs: FINAL_CHECK_RESERVE_MS,
  afterFailedConnects: 3,
  socketRetryMs: FALLBACK_RETRY_MS,
  batchMaxIds: BATCH_MAX_IDS,
  batchHoldMs: BATCH_HOLD_MS,
  batchMinIntervalMs: BATCH_MIN_INTERVAL_MS,
  batchMaxIntervalMs: BATCH_MAX_INTERVAL_MS,
  batchMaxQueryBytes: BATCH_MAX_QUERY_BYTES,
  subscribeIdsPerSecond: SUBSCRIBE_IDS_PER_SECOND,
  subscribeBurst: SUBSCRIBE_BURST,
} as const
const DEFAULT_SUBSCRIBE_FLUSH_MS = 50
const DEFAULT_STALE_AFTER_MIN_MS = 1_000
const DEFAULT_STALE_AFTER_SLOW_MS = 15_000
const DEFAULT_STALE_SLOW_AFTER_MS = 60_000
/**
 * An id a waiter holds that has heard no state frame (and sent no subscribe)
 * for its stale threshold is re-subscribed at the next sweep tick; the server
 * answers with a fresh snapshot. This bounds the delay a missed event adds to
 * a wait, which the reconcile timer alone does not. The threshold is half the
 * wait's age, at least `DEFAULT_STALE_AFTER_MIN_MS` and at most this: a young
 * wait (a create just past the server's hold, most of which start within a few
 * seconds) is re-subscribed about 1, 2, 4 and 8 s in, then every ~3 s. The
 * ceiling rises to `DEFAULT_STALE_AFTER_SLOW_MS` once the wait is older than
 * `DEFAULT_STALE_SLOW_AFTER_MS`: a long wait on a resting sandbox then costs a
 * snapshot every ~15 s, not every ~3 s.
 */
const DEFAULT_STALE_AFTER_MS = 3_000
const DEFAULT_STALE_SWEEP_TICK_MS = 1_000
/** Ids the sweep re-subscribes per 1 s tick at most, about 1,500 per second per
 *  socket (one client and region): well under the server's per-socket
 *  subscribe rate even with the tick's jitter, leaving room for fresh
 *  subscribes, final checks and refused retries. Past it the oldest go first
 *  and the rest wait a tick. */
const STALE_SWEEP_IDS_PER_SECOND = 1_500
const WAITER_PIN_INTERVAL_MS = MAX_TIMER_DELAY_MS
const WS_OPEN = 1
const WS_CLOSING = 2
const WS_CLOSED = 3


// ---------------------------------------------------------------------------
// Predicate types (exported for Sandbox.ts / Daytona.ts)
// ---------------------------------------------------------------------------

/**
 * Wait for a target state, rejecting terminal states. Creation waits use the
 * same predicate: `create()` succeeds only when the sandbox reaches `started`.
 */
export interface Predicate {
  readonly kind: 'target'
  readonly states: ReadonlySet<SandboxState>
  readonly terminalStates: ReadonlySet<SandboxState>
  /** Set for the wait after an accepted start, resume or restart that answered with a version. */
  readonly wake?: WakeFence
}

/** The wake a wait follows: the sandbox version the server answered the start, resume or restart with. */
export interface WakeFence {
  /** Observations of an older version predate the accepted wake and decide nothing. */
  readonly fence: number
  /**
   * States an observation without a version does not decide: it may predate
   * the wake (restart's first step, whose `started` is also the state before
   * the restart).
   */
  readonly versionedStates?: ReadonlySet<SandboxState>
}

export function targetPredicate(
  states: ReadonlySet<SandboxState>,
  terminalStates: ReadonlySet<SandboxState>,
  wake?: WakeFence,
): Predicate {
  return wake === undefined ? { kind: 'target', states, terminalStates } : { kind: 'target', states, terminalStates, wake }
}

type EvalResult = 'resolve' | 'reject' | 'keep'

/** The wire fields of the wake an observation shows: a frame's own, else those of the sandbox a read returned. */
function wakeFields(outcome: WaitOutcome, version?: number): { version?: number; startPending?: boolean; lastError?: string; cause?: string } {
  const detail = outcome.detail as (SandboxDto & { version?: unknown; start_pending?: unknown; last_error?: unknown }) | undefined
  const detailVersion = detail?.version
  const detailPending = detail?.start_pending
  const detailLastError = detail?.last_error
  return {
    version: version ?? outcome.version ?? (typeof detailVersion === 'number' && Number.isSafeInteger(detailVersion) ? detailVersion : undefined),
    startPending: outcome.startPending ?? (typeof detailPending === 'boolean' ? detailPending : undefined),
    lastError: outcome.lastError ?? (typeof detailLastError === 'string' && detailLastError !== '' ? detailLastError : undefined),
    cause: outcome.cause,
  }
}

const AT_REST: ReadonlySet<SandboxState> = new Set<SandboxState>(['stopped', 'paused'])

/**
 * Whether an observation predates the accepted wake a wait follows: its
 * version is known and below the fence. It decides nothing, and the handle
 * keeps what it knew. An observation without a version is never stale.
 */
export function staleForWake(predicate: Predicate, outcome: WaitOutcome, version?: number): boolean {
  if (predicate.wake === undefined) return false
  const seen = wakeFields(outcome, version).version
  return seen !== undefined && seen < predicate.wake.fence
}

/**
 * Judge an observation against a wait. `version` is the observation's
 * sandbox version when the caller knows it apart from the observation (a
 * frame's); a read's comes from its sandbox. Without a wake fence on the
 * predicate only the state counts.
 */
export function evaluate(predicate: Predicate, outcome: WaitOutcome, version?: number): EvalResult {
  const state = outcome.state
  // `unknown` — a status this SDK does not recognize — is neither a match nor terminal:
  // every wait keeps waiting through it.
  if (state === 'unknown') return 'keep'
  const wake = predicate.wake
  if (wake !== undefined) {
    const fields = wakeFields(outcome, version)
    // Older than the accepted wake: the previous attempt's state.
    if (staleForWake(predicate, outcome, version)) return 'keep'
    if (fields.version === undefined && wake.versionedStates?.has(state) === true) return 'keep'
    if (AT_REST.has(state)) {
      // At rest with the wake over: it timed out in the queue, or was
      // cancelled. Still pending: the sandbox has not been placed yet.
      if (fields.startPending === false) return 'reject'
      if (fields.startPending === true) return 'keep'
    }
  }
  if (predicate.states.has(state)) return 'resolve'
  if (predicate.terminalStates.has(state)) return 'reject'
  return 'keep'
}

interface Observation {
  readonly version?: number
  /** The `last_error` it named (`null` when it named none), or `undefined` when it left the field out. */
  readonly lastError?: string | null
}

const observations = new WeakMap<Error, Observation>()

/** The version of the observation a wait's terminal error was built from, when it had one. */
export function observationVersion(error: Error): number | undefined {
  return observations.get(error)?.version
}

/** The `last_error` the observation a wait's terminal error was built from named: `null` for an explicit none, `undefined` when it left it out. */
export function observedLastError(error: Error): string | null | undefined {
  return observations.get(error)?.lastError
}

function namedLastError(outcome: WaitOutcome): string | null | undefined {
  if (outcome.lastError !== undefined) return outcome.lastError
  if (outcome.lastErrorSent === true) return null
  const detail = outcome.detail as Record<string, unknown> | undefined
  const named = detail?.['last_error']
  return typeof named === 'string' || named === null ? named : undefined
}

/**
 * The error a wait rejected by `outcome` throws: a `QueueTimeoutError` when
 * a fenced wake came back to rest because no runner took it in time,
 * otherwise a `SandboxTerminalStateError`.
 */
export function terminalError(sandboxId: string, predicate: Predicate, outcome: WaitOutcome): SandboxTerminalStateError {
  const error = buildTerminalError(sandboxId, predicate, outcome)
  // A frame carries its version on the outcome, a read in its detail.
  observations.set(error, { version: wakeFields(outcome).version, lastError: namedLastError(outcome) })
  return error
}

function buildTerminalError(sandboxId: string, predicate: Predicate, outcome: WaitOutcome): SandboxTerminalStateError {
  const options = { rawState: outcome.rawState || undefined, reason: outcome.reason }
  if (predicate.wake !== undefined && AT_REST.has(outcome.state)) {
    const fields = wakeFields(outcome)
    if (fields.startPending === false && (fields.lastError === 'QUEUE_TIMEOUT' || fields.cause === 'start_timed_out')) {
      return new QueueTimeoutError(sandboxId, outcome.state, { ...options, reason: outcome.reason ?? 'QUEUE_TIMEOUT' })
    }
  }
  return new SandboxTerminalStateError(sandboxId, outcome.state, options)
}

// ---------------------------------------------------------------------------
// WebSocket factory (injectable for tests)
// ---------------------------------------------------------------------------

export type WebSocketFactory = (url: string, protocols: readonly string[]) => WebSocket | Promise<WebSocket>

/** The part of a Node socket the hub needs: whether it pins the event loop. */
export interface LoopHandle {
  ref(): void
  unref(): void
}

/**
 * Sockets whose transport the hub can release from the event loop.
 *
 * An open WebSocket keeps Node's event loop — and so the process — alive.
 * A socket with no waiter must not, or a script that never calls `close()`
 * hangs after its last wait; but closing it would make the next wait mint a
 * ticket and pay a handshake. So in Node the hub keeps the socket open and
 * `unref()`s its TCP socket while no waiter is registered, and `ref()`s it on
 * the next wait. The platform `WebSocket` (undici) exposes no socket; the
 * `ws` package does, through its `upgrade` event. A socket missing from this
 * map cannot be released, and falls back to the idle close.
 */
const loopHolds = new WeakMap<WebSocket, { handle: LoopHandle | undefined; held: boolean }>()

/** Register `ws`'s transport so the hub can release it (exported for tests). */
export function trackLoopHandle(ws: WebSocket, handle: LoopHandle): void {
  const hold = loopHolds.get(ws) ?? { handle: undefined, held: true }
  hold.handle = handle
  if (!hold.held) handle.unref()
  loopHolds.set(ws, hold)
}

function setLoopHold(ws: WebSocket | undefined, held: boolean): void {
  const hold = ws === undefined ? undefined : loopHolds.get(ws)
  if (hold === undefined || hold.held === held) return
  hold.held = held
  if (held) hold.handle?.ref()
  else hold.handle?.unref()
}

/** The `ws` package's constructor, as far as the hub uses it. */
type NodeWsCtor = new (
  url: string,
  protocols: string[],
  options: { maxPayload: number },
) => WebSocket & {
  on(event: 'upgrade', listener: (res: { socket: LoopHandle }) => void): unknown
  on(event: 'unexpected-response', listener: (req: UpgradeRequest, res: UpgradeResponse) => void): unknown
}

/** The upgrade request and a non-101 response, as `ws` hands them over. */
interface UpgradeRequest {
  destroy(error: Error): void
}
interface UpgradeResponse {
  readonly statusCode?: number
  readonly headers: Readonly<Record<string, string | string[] | undefined>>
  resume(): void
}

/** Sockets whose upgrade the server refused with 429, with the retry hint (ms). */
const upgradeRefusals = new WeakMap<WebSocket, number>()

/** The retry hint of a `Retry-After` header in seconds (0 when absent or not a number). */
function retryAfterHeaderMs(value: string | string[] | undefined): number {
  const text = Array.isArray(value) ? value[0] : value
  const seconds = text === undefined ? NaN : Number(text.trim())
  return Number.isFinite(seconds) && seconds > 0 ? seconds * 1000 : 0
}

// A variable specifier keeps browser bundlers from resolving a Node-only package.
const WS_PACKAGE = 'ws'
let nodeWs: Promise<NodeWsCtor | undefined> | undefined

function loadNodeWs(): Promise<NodeWsCtor | undefined> {
  const isNode = typeof process !== 'undefined' && typeof process.versions?.node === 'string'
  if (inBrowser() || !isNode) return Promise.resolve(undefined)
  nodeWs ??= (import(/* @vite-ignore */ WS_PACKAGE) as Promise<{ WebSocket?: NodeWsCtor; default?: NodeWsCtor }>)
    .then((m) => m.WebSocket ?? m.default)
    .catch(() => undefined)
  return nodeWs
}

/** @internal The hub's socket factory (exported for the child-process tests). */
export const defaultWsFactory: WebSocketFactory = async (url, protocols): Promise<WebSocket> => {
  const NodeWs = await loadNodeWs()
  if (NodeWs === undefined) return new WebSocket(url, protocols as string[])
  // `maxPayload`: the same 1 MiB ceiling `runWs` enforces, applied before the
  // frame is buffered.
  const ws = new NodeWs(url, [...protocols], { maxPayload: MAX_SERVER_FRAME_BYTES })
  loopHolds.set(ws, { handle: undefined, held: true })
  ws.on('unexpected-response', (req, res) => {
    // A non-101 answer: record a 429's retry hint, then fail the handshake
    // as `ws` would without this listener (an 'error', then a 'close').
    if (res.statusCode === 429) upgradeRefusals.set(ws, retryAfterHeaderMs(res.headers['retry-after']))
    res.resume()
    req.destroy(new ConnectionError(`Unexpected server response: ${res.statusCode ?? 'unknown'}`, { source: 'SDK' }))
  })
  ws.on('upgrade', (res) => {
    // A runtime whose `ws` stand-in hands back no real socket cannot release
    // it: forget the hold so the idle close applies instead of a hang.
    if (typeof res?.socket?.unref === 'function') trackLoopHandle(ws, res.socket)
    else loopHolds.delete(ws)
  })
  return ws
}

// ---------------------------------------------------------------------------
// Sentinel errors (internal to this module)
// ---------------------------------------------------------------------------

/** The ticket mint answered 429 (its rate or the socket cap): not a failed connect. */
class MintRefusedError extends Error {
  constructor(readonly retryAfterMs: number) {
    super('ticket mint rate limited')
    this.name = 'MintRefusedError'
  }
}

class PermanentFallbackError extends Error {
  constructor() {
    super('events endpoint unavailable (404 ticket)')
    this.name = 'PermanentFallbackError'
  }
}

class AuthErrorInternal extends Error {
  readonly cause: Error
  constructor(err: Error) {
    super(err.message)
    this.name = 'AuthErrorInternal'
    this.cause = err
  }
}

class ReconnectError extends Error {
  readonly credentialRefused: boolean

  constructor(message: string, options: { readonly credentialRefused?: boolean } = {}) {
    super(message)
    this.name = 'ReconnectError'
    this.credentialRefused = options.credentialRefused ?? false
  }
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/**
 * The region tag of a sandbox id, or `_` when it carries none.
 *
 * A UUID, in
 * any spelling the API accepts (see `sandboxIdentity`), has no tag; otherwise
 * the tag is everything after the FIRST `-` (base58 has none, so it is the
 * delimiter), unless that dash leads or trails the id. Leading and trailing
 * dashes do not identify a region.
 */
export function regionOf(sandboxId: string): string {
  if (sandboxId === '' || uuidHex(sandboxId) !== undefined) return '_'
  const dash = sandboxId.indexOf('-')
  if (dash <= 0 || dash === sandboxId.length - 1) return '_'
  return sandboxId.slice(dash + 1)
}

/**
 * The socket URL for a region, derived from the API URL.
 *
 * The API's base PATH is kept: an api served at `https://host/platform/api`
 * answers the upgrade at `/platform/api/events/{region}`, and dropping the
 * prefix would dial the host root — where nothing answers — while the ticket
 * was minted through the full path.
 */
export function toWsUrl(apiUrl: string, region: string): string {
  const segment = eventsRegionSegment(region)
  // Parsed, not concatenated: an apiUrl carrying a query or fragment would
  // otherwise put the route inside it (`?x=1/events/region-a`) and the socket
  // would never reach the endpoint.
  try {
    const parsed = new URL(apiUrl)
    const scheme = parsed.protocol === 'https:' ? 'wss' : 'ws'
    const base = parsed.pathname.replace(/\/$/, '')
    return `${scheme}://${parsed.host}${base}/events/${segment}`
  } catch {
    const stripped = apiUrl.replace(/\/$/, '')
    const scheme = /^https/i.test(stripped) ? 'wss' : 'ws'
    return `${scheme}://${stripped.replace(/^https?:\/\//i, '')}/events/${segment}`
  }
}

/**
 * The region as the one path segment of the events routes (the ticket mint
 * and the socket): blank, `.` and `..` are refused with `BadRequestError`, and
 * everything else is percent-encoded, as every path id (`pathSegment`).
 */
function eventsRegionSegment(region: string): string {
  return pathSegment(region, 'events region')
}

function normalizeHubUrlIdentity(rawUrl: string): string {
  const stripped = rawUrl.replace(/\/$/, '')
  try {
    const parsed = new URL(stripped)
    return `${parsed.protocol.toLowerCase()}//${parsed.host.toLowerCase()}${parsed.pathname.replace(/\/$/, '')}`
  } catch {
    return stripped.replace(
      /^([a-z][a-z0-9+.-]*:\/\/)([^/?#]+)/i,
      (_match, scheme: string, host: string) => `${scheme.toLowerCase()}${host.toLowerCase()}`,
    )
  }
}

function jittered(value: number): number {
  return value * (1 + RECONCILE_JITTER * (Math.random() * 2 - 1))
}

const BASE58_ALPHABET = '123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz'
const HYPHENATED_UUID = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/
const SIMPLE_UUID = /^[0-9a-fA-F]{32}$/

/** The lower-case hex of a UUID in the spellings the API accepts: 32 hex digits, the hyphenated 36-character form, that form in braces, or that form after a lower-case `urn:uuid:`; hex digits in either case. */
function uuidHex(text: string): string | undefined {
  if (SIMPLE_UUID.test(text)) return text.toLowerCase()
  let hyphenated = text
  if (text.length === 38 && text.startsWith('{') && text.endsWith('}')) hyphenated = text.slice(1, -1)
  else if (text.length === 45 && text.startsWith('urn:uuid:')) hyphenated = text.slice(9)
  return HYPHENATED_UUID.test(hyphenated) ? hyphenated.replace(/-/g, '').toLowerCase() : undefined
}

/** The 16 bytes (as hex) a base58 sandbox id body encodes, or `undefined`. */
function base58UuidHex(text: string): string | undefined {
  if (text.length === 0 || text.length > 22) return undefined
  let value = 0n
  for (const char of text) {
    const digit = BASE58_ALPHABET.indexOf(char)
    if (digit < 0) return undefined
    value = value * 58n + BigInt(digit)
  }
  let zeros = 0
  while (zeros < text.length && text[zeros] === '1') zeros++
  const body = value === 0n ? '' : value.toString(16)
  const hex = '00'.repeat(zeros) + (body.length % 2 === 1 ? `0${body}` : body)
  return hex.length === 32 ? hex : undefined
}

/**
 * The sandbox a sandbox id names, whatever its spelling: the API accepts a
 * bare UUID, and base58 of its 16 bytes with or without the `sbx_` prefix and
 * the region tag, and answers with its canonical spelling. Two ids of one
 * sandbox have one identity; an id that decodes to none is its own.
 */
/** Prefixes of the ids of other resource kinds the API knows (followed by base58 of a UUID's 16 bytes): it refuses a read of one as a sandbox with 400. */
const OTHER_KIND_PREFIXES: ReadonlyArray<readonly [string, string]> = [
  ['vol_', 'volume'],
  ['img_', 'image'],
  ['snap_', 'snapshot'],
  ['fn_', 'function'],
]

/** The resource kind a well-formed id of another kind names (`volume` for `vol_` plus base58 of a UUID, with or without a region tag), or undefined for any other id. */
export function otherKind(sandboxId: string): string | undefined {
  for (const [prefix, kind] of OTHER_KIND_PREFIXES) {
    if (sandboxId.startsWith(prefix)) {
      const rest = sandboxId.slice(prefix.length)
      const dash = rest.indexOf('-')
      // A separator needs a region tag after it.
      if (dash === rest.length - 1) return undefined
      const body = dash < 0 ? rest : rest.slice(0, dash)
      if (base58UuidHex(body) !== undefined) return kind
    }
  }
  return undefined
}

/** Throws the `BadRequestError` a read of `sandboxId` would give when no request can carry it, or it is a well-formed id of another kind: every wait and lifecycle call refuses it before any request. */
export function refuseUnreadableId(sandboxId: string): void {
  // The rule of every path id (`pathSegment`): not blank, not `.` or `..`
  // (either would resolve to another path), and no lone surrogate (it cannot
  // be URL-encoded: no request path or query can carry it).
  pathSegment(sandboxId, 'sandbox id')
  // No request can carry it (a subscribe frame or a batched read).
  if (idCost(sandboxId) > BATCH_MAX_ID_BYTES) throw idTooLong(sandboxId)
  // The API refuses a read of an id of another kind with 400, and a batched
  // read that carries it with 400 for every id in the batch.
  const kind = otherKind(sandboxId)
  if (kind !== undefined) throw new BadRequestError(`'${sandboxId}' is a ${kind} id, not a sandbox id`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
}

/** The sandbox a sandbox id names, whatever its spelling: the API accepts a UUID (32 hex digits, hyphenated, braced or as a lower-case `urn:uuid:`), and base58 of its 16 bytes with or without the `sbx_` prefix and the region tag, and answers with its canonical spelling. Two ids of one sandbox have one identity; an id that decodes to none is its own. */
export function sandboxIdentity(sandboxId: string): string {
  return decodedIdentity(sandboxId) ?? sandboxId
}

/** The identity a sandbox id decodes to, or `undefined` when it decodes to none (see `sandboxIdentity`). */
function decodedIdentity(sandboxId: string): string | undefined {
  const hex = uuidHex(sandboxId)
  if (hex !== undefined) return hex
  const body = sandboxId.startsWith('sbx_') ? sandboxId.slice(4) : sandboxId
  const dash = body.indexOf('-')
  if (dash >= 0 && dash < body.length - 1) {
    const decoded = base58UuidHex(body.slice(0, dash))
    if (decoded !== undefined) return decoded
  }
  return base58UuidHex(body)
}

// The server answers a held read at once when the sandbox's state satisfies
// its predicate: a loose `wait` on these states as well as the target,
// `wait_exact` on the failure states only.
const LOOSE_WAIT_ANSWERS: ReadonlySet<string> = new Set(['stopping', 'stopped', 'deleting', 'deleted', 'failed', 'lost'])
const EXACT_WAIT_ANSWERS: ReadonlySet<string> = new Set(['failed', 'lost'])

/** Whether the server answers a read held for `query` at once while the sandbox's wire status is `raw`. */
function answeredAtOnce(query: ReadQuery, raw: string): boolean {
  if (query === undefined) return false
  const [key, wire] = query
  if (raw === wire) return true
  return (key === 'wait_exact' ? EXACT_WAIT_ANSWERS : LOOSE_WAIT_ANSWERS).has(raw)
}

/** Terminal states no lag can show: a confirming read that shows one decides. */
const IRREVERSIBLE: ReadonlySet<SandboxState> = new Set<SandboxState>(['destroying', 'destroyed', 'error'])

/**
 * Whether a confirming read's terminal state decides a wait: one no lag can
 * show, or the reported state itself, shown again (an operation's own failure
 * state). Another terminal state may be the read lagging behind, except, for
 * a fenced wait, a read at or above the report's version that shows the wake
 * ended at rest (either resting state): it is no older than the report.
 */
function lagFree(predicate: Predicate, read: WaitOutcome, report: WaitOutcome, reportVersion: number): boolean {
  if (IRREVERSIBLE.has(read.state) || read.state === report.state) return true
  if (predicate.wake === undefined || !AT_REST.has(read.state)) return false
  const fields = wakeFields(read)
  return fields.startPending === false && fields.version !== undefined && fields.version >= reportVersion
}
/** Whether a wait takes no part of a confirmation's latest read, answered or failed: a fenced wait takes no batch-wait item that cannot serve it (`servesWake`), and no failed batch-wait (an omitted id included). */
function awaitsPlainRead(w: Waiter, confirm: Confirm): boolean {
  if (w.predicate.wake === undefined) return false
  if (confirm.read !== undefined) return !servesWake(confirm.read)
  return confirm.failed !== undefined && confirm.failedBatched === true
}

/**
 * The confirming read `read` of `report`, as a wait judges it. A read shows
 * no frame's `cause`: the report's carries over to the state it confirms.
 * For a fenced wait, only a read at the reported status and the report's
 * very version takes the report's wake fields (its `cause`, and each of
 * `start_pending` and `last_error` the read leaves out; a `last_error` it
 * names, null included, stands, and a `start_pending` that is not a boolean
 * counts as left out): a read at another version may follow a newer wake
 * the report says nothing of.
 */
function confirmedWake(predicate: Predicate, read: WaitOutcome, report: WaitOutcome, reportVersion: number): WaitOutcome {
  if (read.rawState !== report.rawState) return read
  if (predicate.wake !== undefined && wakeFields(read).version !== reportVersion) return read
  const outcome = withReportCause(read, report)
  return predicate.wake === undefined ? outcome : withReportWake(outcome, read, report)
}

/**
 * The confirming read as every wait on it observes it, merged once: a read
 * at the reported status and the report's very version takes the report's
 * cause and the wake fields it leaves out, whichever wait judges it.
 */
function observedRead(read: WaitOutcome, report: WaitOutcome, reportVersion: number): WaitOutcome {
  if (read.rawState !== report.rawState || wakeFields(read).version !== reportVersion) return read
  return withReportWake(withReportCause(read, report), read, report)
}

function withReportCause(read: WaitOutcome, report: WaitOutcome): WaitOutcome {
  return report.cause !== undefined && read.cause === undefined ? { ...read, cause: report.cause } : read
}

/** `merged` with each of the report's wake fields the read leaves out. */
function withReportWake(merged: WaitOutcome, read: WaitOutcome, report: WaitOutcome): WaitOutcome {
  let outcome = merged
  if (report.startPending !== undefined && !readNames(read, 'startPending', 'start_pending')) {
    outcome = { ...outcome, startPending: report.startPending, detail: withField(outcome.detail, 'start_pending', report.startPending) }
  }
  // The report's explicit null (no error recorded) carries over too.
  if ((report.lastError !== undefined || report.lastErrorSent === true) && !readNames(read, 'lastError', 'last_error')) {
    outcome = { ...outcome, lastError: report.lastError, lastErrorSent: true, detail: withField(outcome.detail, 'last_error', report.lastError ?? null) }
  }
  return outcome
}

/** The read's sandbox with a wake field the report filled in: a handle takes the read through it. */
function withField(detail: SandboxDto | undefined, field: 'start_pending' | 'last_error', value: boolean | string | null): SandboxDto | undefined {
  return detail === undefined ? undefined : { ...detail, [field]: value }
}

/** Whether a read names a wake field: `last_error` null included, `start_pending` only as a boolean. */
function readNames(read: WaitOutcome, field: 'startPending' | 'lastError', wireField: 'start_pending' | 'last_error'): boolean {
  if (read[field] !== undefined || (field === 'lastError' && read.lastErrorSent === true)) return true
  const detail = read.detail as Record<string, unknown> | undefined
  const named = detail?.[wireField]
  return field === 'startPending' ? typeof named === 'boolean' : named !== undefined
}

/**
 * While a refuted report keeps repeating it is read again after these pauses
 * (each lengthened by 0-20%), then every `CONFIRM_REREAD_MAX_MS`: the first read may have been
 * answered before the platform committed the report, and a commit of a status
 * the stream already shows sends no new frame.
 */
const CONFIRM_REREAD_MS: readonly number[] = [2_000, 4_000, 8_000, 16_000]
const CONFIRM_REREAD_MAX_MS = 30_000

/** The confirm and jitter rules the client follows (contract `client_rules.confirm`, `fallback.jitter`, `final_check.jitter`), pinned by a drift test. */
export const CONFIRM_RULES = {
  rereadMs: CONFIRM_REREAD_MS,
  rereadMaxMs: CONFIRM_REREAD_MAX_MS,
  /** The final-check mark: ±this. */
  jitter: RECONCILE_JITTER,
  /** Each confirm re-read back-off step: lengthened by 0 to this, never shortened, drawn once per confirming request. */
  rereadSpreadMax: 2 * RECONCILE_JITTER,
  /** Each batch interval, the socket retry and a refused mint's retry hint: lengthened by 0 to twice this. */
  batchJitterMax: 2 * RECONCILE_JITTER,
  /** The confirming reads' collection window. */
  windowMs: CONFIRM_WINDOW_MS,
} as const

/** The confirming reads of one terminal report of one sandbox on one socket (contract `client_rules.confirm`). */
interface Confirm {
  readonly key: string
  /** The report's version: an older frame, under another spelling of the sandbox, neither stops nor replaces it. */
  readonly version: number
  readonly report: WaitOutcome
  /** The spellings of the sandbox whose waits share these reads (confirms are keyed by identity: a report under another spelling joins them). */
  readonly ids: string[]
  reads: number
  /** The latest read, which a wait registering later is judged by. */
  read?: WaitOutcome
  /** When the latest read failed, its error: a wait registering later is handed it the same way. */
  failed?: unknown
  /** The read under way (or the latest) went out as a batch-wait. */
  readBatched?: boolean
  /** The failed latest read was a batch-wait. */
  failedBatched?: boolean
  /** Set once the reads have stopped (a read decided, every wait left, or every client read through refused it). */
  done: boolean
  /** The back-off lengthening (1.0-1.2) for the next re-read, taken from the window that read the report (ConfirmWindow.factor). */
  factor: number
  /** When the latest read's answer (or failure) arrived (epoch ms): the next re-read is counted from it, the same instant for every sandbox one request read, so they fall due together however long their waits take to resume. */
  answeredAtMs?: number
  /** Called when the reads are cancelled (the report changed, or its id's last wait left). */
  onCancel?: () => void
  /** The waits that judged the latest read for themselves: a read belongs to the report, and each wait judges it once against its own targets. */
  judged: Set<Waiter>
  timer?: ReturnType<typeof setTimeout>
  /** While the reads wait out a back-off: ends the pause and reads at once. */
  readNow?: () => void
  cancelled: boolean
}

/** One confirming read in a window: its settlement, its own timeout, and whether its report's reads were cancelled (the id's waits left). */
interface ConfirmEntry {
  readonly resolve: (value: readonly [SandboxDto, boolean]) => void
  readonly reject: (error: unknown) => void
  /** The deadline (epoch ms; `Infinity`: none of its own) bounding the request that reads it, set when the window flushes from the waits on the id then: the latest of their budgets. */
  boundAtMs: number
  /** The confirmation the read is for (its waits bound the request). */
  readonly confirm: Confirm
  left: boolean
  /** Called when the entry leaves: its request is aborted once every entry riding it has left. */
  onLeave?: () => void
}

/** The confirming reads that fell due within one collection window for the ids of one socket, read through one transport. */
interface ConfirmWindow {
  readonly reader: AxiosInstance
  /** The back-off lengthening (1.0-1.2, never shorter) of every report this window's requests read: drawn once, so ids read together fall due together and a window gathers them again. */
  readonly factor: number
  /** Sandbox id → its read's settlement (the detail and whether a plain read gave it) and the read's own timeout. */
  readonly entries: Map<string, ConfirmEntry>
  timer?: ReturnType<typeof setTimeout>
}

/** Stamp the reads one request answered with one arrival time. */
function answered(entries: Iterable<ConfirmEntry | undefined>): void {
  const now = Date.now()
  for (const entry of entries) if (entry !== undefined) entry.confirm.answeredAtMs = now
}

/** A confirming request cut short by a bound a wait still waiting did not set (it joined after the request went out): no read for it. */
const CUT_SHORT: unique symbol = Symbol('confirm request cut short')

/** A confirming request's timeout for a bound (`undefined`: the request timeout). */
function boundTimeoutMs(boundAtMs: number): number | undefined {
  return boundAtMs === Infinity ? undefined : Math.max(1, boundAtMs - Date.now())
}

/** A batch round's jitter: the interval is lengthened by up to 20% and never shortened, so the minimum interval stays a floor. */
function batchSpread(): number {
  return 1 + Math.random() * 2 * RECONCILE_JITTER
}

function backoffMs(attempt: number): number {
  const window = Math.min(BACKOFF_CAP_MS, BACKOFF_BASE_MS * Math.pow(2, attempt))
  return Math.random() * window
}

/**
 * The wait after a refused mint or upgrade (contract `mint_refused`): the larger of the retry hint lengthened by a random 0-20% and a full-jitter draw of the reconnect back-off, so a fleet refused together does not retry together.
 * @internal
 */
export function mintRefusedPauseMs(retryAfterMs: number, refusals: number): number {
  return Math.max(retryAfterMs * batchSpread(), backoffMs(refusals))
}

/**
 * The wait before the socket is tried again after three failed connects (contract `fallback.socket_retry_s`), lengthened by a random 0-20%, never shortened.
 * @internal
 */
export function fallbackRetryPauseMs(): number {
  return FALLBACK_RETRY_MS * batchSpread()
}

/**
 * `entries` of one subscribe or unsubscribe frame, split into frames of at most
 * `MAX_IDS_PER_FRAME` entries and `MAX_FRAME_BYTES` encoded bytes.
 * @internal
 */
export function frameChunks<T>(entries: readonly T[], kind: string): readonly (readonly T[])[] {
  const encoder = new TextEncoder()
  const base = encoder.encode(JSON.stringify({ type: kind, ids: [] })).length
  const frames: T[][] = []
  let current: T[] = []
  let size = base
  for (const entry of entries) {
    const bytes = encoder.encode(JSON.stringify(entry)).length
    let cost = bytes + (current.length > 0 ? 1 : 0)
    if (current.length > 0 && (current.length === MAX_IDS_PER_FRAME || size + cost > MAX_FRAME_BYTES)) {
      frames.push(current)
      current = []
      size = base
      cost = bytes
    }
    current.push(entry)
    size += cost
  }
  if (current.length > 0) frames.push(current)
  return frames
}

function eventsDisabledEnv(): boolean {
  const val =
    (typeof process !== 'undefined' ? process.env?.['DAYTONA_SANDBOX_EVENTS'] : undefined) ?? ''
  return ['0', 'false', 'off'].includes(ambientText(val).toLowerCase())
}

/** Whether the socket has an open connection now. */
function isOpen(sock: SocketState): boolean {
  return sock.ws !== undefined && sock.ws.readyState === WS_OPEN
}

function unrefTimer(t: ReturnType<typeof setTimeout> | ReturnType<typeof setInterval>): void {
  if (typeof t === 'object' && typeof (t as NodeJS.Timeout).unref === 'function') {
    ;(t as NodeJS.Timeout).unref()
  }
}

function sleepUnref(ms: number): Promise<void> {
  return new Promise((resolve) => {
    const t = setTimeout(resolve, ms)
    unrefTimer(t)
  })
}

function armTimerUntilDeadline(
  deadlineAtMs: number,
  arm: (timer: ReturnType<typeof setTimeout>) => void,
  expire: () => void,
): void {
  const schedule = (): void => {
    const timeLeft = deadlineAtMs - Date.now()
    if (timeLeft <= 0) {
      expire()
      return
    }
    const t = setTimeout(schedule, Math.min(timeLeft, MAX_TIMER_DELAY_MS))
    unrefTimer(t)
    arm(t)
  }
  schedule()
}

function clampTimerDelayMs(ms: number | undefined): number | undefined {
  // `Infinity` would become a 1 ms timer in Node too, so it clamps like any
  // other over-limit delay; NaN is treated as unset (the caller's default).
  if (ms === undefined || Number.isNaN(ms)) return undefined
  if (ms <= MAX_TIMER_DELAY_MS) return ms
  return MAX_TIMER_DELAY_MS
}

/** The wire `wait=` value of a batched read, when one target maps to one wire
 *  status; `undefined` means an unheld read. */
function predicateFallbackWaitState(predicate: Predicate): string | undefined {
  if (predicate.states.size !== 1) return undefined
  for (const [sdkState, wireState] of [
    ['started', 'running'],
    ['stopped', 'stopped'],
    ['paused', 'paused'],
    ['destroyed', 'deleted'],
  ] as const) {
    if (predicate.states.has(sdkState)) return wireState
  }
  return undefined
}

/** The terminal states the exact `wait_exact=deleted` long poll still answers
 *  on: `deleted` itself and `failed`/`lost` (public `error`). */
const EXACT_DELETED_ANSWERS: ReadonlySet<SandboxState> = new Set<SandboxState>(['destroyed', 'error'])

/**
 * The query parameter that long-polls for `wireState` in a wait that rejects
 * on `terminalStates`, given the wire status last `observed`. `deleted` uses
 * the exact form: the loose `wait=deleted` is already met by `deleting`, so a
 * deletion that takes a while to finish would answer every poll at once
 * instead of holding it. The exact form answers on `failed` and `lost` too,
 * but on no other state, so a wait that also rejects on another state keeps
 * the loose form and sees it at once.
 *
 * `stopped` switches to the exact form once the sandbox was seen `stopping`:
 * the loose `wait=stopped` is met by `stopping` too, so it would answer every
 * poll of the stop at once. Before that read the loose form stays, so a
 * deletion of a sandbox that has not started stopping is still seen at once;
 * one that starts during the stop is seen when the held poll ends (a
 * `deleting` sandbox satisfies only the loose form).
 */
export function waitQueryKey(wireState: string, terminalStates: Iterable<SandboxState>, observed?: string): 'wait' | 'wait_exact' {
  if (wireState === 'stopped') return observed === 'stopping' ? 'wait_exact' : 'wait'
  if (wireState !== 'deleted') return 'wait'
  for (const state of terminalStates) if (!EXACT_DELETED_ANSWERS.has(state)) return 'wait'
  return 'wait_exact'
}

// ---------------------------------------------------------------------------
// Waiter
// ---------------------------------------------------------------------------

/** What a wait resolved with: the decoded state and the wire status. */
export interface WaitOutcome {
  readonly state: SandboxState
  readonly rawState: string
  /** The sandbox's error message as of this observation; absent when it has none. */
  readonly reason?: string
  /** The sandbox as a read returned it (unlike a frame, which carries only the state and the error message): a batched read's item, or with `fullRead` a plain read (one that confirmed a terminal report, or a wake-fenced wait's read of a sandbox whose batch-wait item could not serve it). */
  readonly detail?: SandboxDto
  readonly fullRead?: boolean
  /** A frame's `start_pending`, when it carried one (a read's is on `detail`). */
  readonly startPending?: boolean
  /** A frame's `last_error`, when it carried one (a read's is on `detail`). */
  readonly lastError?: string
  /** The frame carried `last_error`: with no `lastError`, a null that clears it. */
  readonly lastErrorSent?: boolean
  /** An event frame's `cause`, when it carried one. */
  readonly cause?: string
  /** The sandbox version a handle's own read showed, or, on an observation the hub hands a wait, its frame's (a batched read's is on `detail`). */
  readonly version?: number
}

/** The wake fields a frame carried, held with its state. */
type FrameWakeFields = Pick<WaitOutcome, 'startPending' | 'lastError' | 'lastErrorSent' | 'cause'>

/** What a batched read holds for: the query key and the wire status, or none for an unheld read. */
export type ReadQuery = readonly ['wait' | 'wait_exact', string] | undefined

function withReason(outcome: WaitOutcome, reason: string | undefined): WaitOutcome {
  return reason === undefined ? outcome : { ...outcome, reason }
}

function withWakeFields(outcome: WaitOutcome, fields: FrameWakeFields | undefined): WaitOutcome {
  return fields === undefined ? outcome : { ...outcome, ...fields }
}

/** The wake fields a frame carries, each only when well-formed (unknown fields and values are ignored). */
function frameWakeFields(frame: Record<string, unknown>): FrameWakeFields | undefined {
  const fields: { startPending?: boolean; lastError?: string; lastErrorSent?: boolean; cause?: string } = {}
  if (typeof frame['start_pending'] === 'boolean') fields.startPending = frame['start_pending']
  const lastError = frame['last_error']
  if (typeof lastError === 'string') fields.lastError = lastError
  if (typeof lastError === 'string' || lastError === null) fields.lastErrorSent = true
  if (typeof frame['cause'] === 'string' && frame['cause'] !== '') fields.cause = frame['cause']
  return Object.keys(fields).length === 0 ? undefined : fields
}

interface Waiter {
  readonly sandboxId: string
  readonly predicate: Predicate
  readonly resolve: (outcome: WaitOutcome) => void
  readonly reject: (err: Error) => void
  readonly deadlineAtMs: number | undefined
  readonly observe?: (outcome: WaitOutcome) => void
  /** The transport the waiter's batched reads go through (its client's). */
  readonly reader: AxiosInstance
  /** The region a wait names when its id carries none. */
  readonly regionHint: string | undefined
  readQuery: () => ReadQuery
  /** A held target needs confirming too (restart, whose steps end where the sandbox began). */
  readonly confirmHeld: boolean
  /** Since when the waiter waits for a snapshot to confirm a state. */
  confirmSince: number | undefined
  /** A terminal report a read is confirming for this waiter: it throws if the budget runs out first. */
  pendingReport: WaitOutcome | undefined
  timeoutTimer: ReturnType<typeof setTimeout> | undefined
  finalCheckTimer: ReturnType<typeof setTimeout> | undefined
  /** While the final check waits for its re-subscribe's answer: reads at once (a LIMIT for the id). */
  finalLimited?: () => void
  /** Stops the final check's wait for its re-subscribe to go out (`whenSubscribeSent`). */
  stopSubscribeWatch: (() => void) | undefined
  /** The batch the waiter is read in, when it is. */
  slot: BatchSlot | undefined
  /** A fenced wait a batch-wait item could not serve (`servesWake`): it reads its sandbox plainly from then on. */
  plainReads?: boolean
  readOnce: boolean
  /** The last failed batched read: the cause of the wait's timeout. */
  lastError: DaytonaError | undefined
  /** When the waiter's latest batched read began. */
  lastReadAt: number | undefined
  lastRaw: string | undefined
  settled: boolean
  /** Removes the closed-signal listener. */
  detach: (() => void) | undefined
}

/**
 * A per-id `LIMIT`: one subscribe of `sandboxId` will get no answer. Which one
 * is unknown (the refusal carries no order), so the newest outstanding send is
 * dropped: every entry left is at or before the send its answer really
 * answers, so an answer can only be judged older than it is, never newer, and
 * refused retries do not pile up.
 */
function refusedSubscribe(sock: SocketState, sandboxId: string): void {
  const sent = sock.sentAt.get(sandboxId)
  if (sent === undefined) return
  sent.pop()
  if (sent.length === 0) sock.sentAt.delete(sandboxId)
}

/** Waiters read together: one transport, one query, at most `BATCH_MAX_IDS` ids. */
interface BatchSlot {
  readonly key: string
  /** The socket endpoint its waiters rode when they joined: one request never holds sandboxes of two endpoints. */
  readonly endpoint: SocketKey
  readonly reader: AxiosInstance
  readonly query: ReadQuery
  readonly waiters: Waiter[]
  /** The sandboxes it reads, by identity: the spelling its request carries and how many of its waiters wait on it. A sandbox costs its id bytes once, however many waits it has. */
  readonly ids: Map<string, { readonly spelling: string; waits: number }>
  idBytes: number
  running: boolean
  /** A read of the batch is on the wire: waiters that join it are read in a re-issued request. */
  inFlight: boolean
  intervalMs: number
  readonly statuses: Map<string, string>
  /** Ends the read on the wire once no waiter waits for it (or the hub closes). */
  abort?: AbortController
  /** Called when a waiter joins the batch while its read is on the wire. */
  joined?: () => void
  /** A waiter joined during the current round: the next one is due at the minimum interval. */
  joinedDuringRound: boolean
  /** Ends the pause before the batch's next round early (a newcomer joined an idle batch). */
  wake?: () => void
  /** The sandboxes the request on the wire carries (by identity), its hold, and when it went out (undefined before): a newcomer on one of them whose budget outlasts the hold rides that request, with no re-issue. */
  asked: Set<string>
  /** The newcomers that rode the request on the wire: only they, besides the waiters it read, take its answer. A newcomer that signalled a re-issue does not, even when the answer arrives before the re-issue aborts the request. */
  riders: Set<Waiter>
  holdMs: number
  sentAt?: number
  /** Whether a final check's one read opened the batch: its first read then gathers the waiters that join meanwhile (gatherUntil), counted from when the batch was created and when a waiter last joined it. */
  readonly gather: boolean
  readonly createdAt: number
  joinedAt: number
  /** Reads its one sandbox with plain `GET /sandboxes/{id}`: for a wake-fenced wait whose batch-wait item could not serve it (`servesWake`). */
  readonly plain: boolean
}

/**
 * Whether a batch-wait item can decide a wake-fenced wait: it carries
 * `start_pending` and a positive `version` (an older server omits the wake
 * fields; version 0 marks an item the server could not version). A plain
 * read always can.
 */
function servesWake(outcome: WaitOutcome): boolean {
  if (outcome.fullRead === true) return true
  return itemServesWake(outcome.detail)
}

function itemServesWake(detail: SandboxDto | undefined): boolean {
  const item = detail as (SandboxDto & { version?: unknown; start_pending?: unknown }) | undefined
  return typeof item?.start_pending === 'boolean' && typeof item.version === 'number' && item.version > 0
}

/** The id bytes `waiter` adds to `slot` (`0` when it already reads the sandbox), or `undefined` when it does not fit. */
function slotCost(slot: BatchSlot, waiter: Waiter): number | undefined {
  if (slot.ids.has(sandboxIdentity(waiter.sandboxId))) return 0
  if (slot.plain) return undefined
  const cost = idCost(waiter.sandboxId)
  return slot.ids.size >= BATCH_MAX_IDS || slot.idBytes + cost > BATCH_MAX_ID_BYTES ? undefined : cost
}

/**
 * Whether `waiter` can take the answer of the request `slot` has on the wire: it carries the waiter's sandbox, has gone out, and its hold ends no later than the waiter's budget.
 * That answer may predate the waiter's own operation, so a waiter it could mislead never rides: one confirming held states (`restart()`, whose steps end where the sandbox began), and one with a terminal state a lagging read can show (an operation's own failure state, such as `started` for a pause, which is also the state before it).
 */
function ridesRequest(slot: BatchSlot, waiter: Waiter): boolean {
  // The final check's one read never rides either: it reads the sandbox as it
  // is after its re-subscribe went unanswered, and an answer to an earlier
  // request may predate that.
  if (waiter.readOnce || waiter.confirmHeld || [...waiter.predicate.terminalStates].some((state) => !IRREVERSIBLE.has(state))) return false
  if (slot.sentAt === undefined || !slot.asked.has(sandboxIdentity(waiter.sandboxId))) return false
  return waiter.deadlineAtMs === undefined || waiter.deadlineAtMs >= slot.sentAt + slot.holdMs
}

/** The waiters a round's outcome reaches: those it read that the batch still reads, and the newcomers that rode it. */
function answeredWaiters(slot: BatchSlot, waiters: readonly Waiter[]): Waiter[] {
  const read = new Set(waiters)
  const riders = [...slot.riders].filter((waiter) => !read.has(waiter))
  return [...waiters, ...riders].filter((waiter) => waiter.slot === slot && !waiter.settled)
}

function slotAdd(slot: BatchSlot, waiter: Waiter): void {
  slot.waiters.push(waiter)
  const identity = sandboxIdentity(waiter.sandboxId)
  const entry = slot.ids.get(identity)
  if (entry === undefined) {
    slot.ids.set(identity, { spelling: waiter.sandboxId, waits: 1 })
    slot.idBytes += idCost(waiter.sandboxId)
  } else entry.waits += 1
  waiter.slot = slot
}

/** A new batch opened by a final check's one read waits until no waiter has joined it for this long, and at most BATCH_GATHER_MAX_MS, so final checks that fall due a few ms apart share it (other new batches read at once). */
const BATCH_GATHER_QUIET_MS = 5
const BATCH_GATHER_MAX_MS = 50

/** When a new batch's first read goes out: once no waiter has joined it for the quiet time, at most the gather maximum after it was created, and never later than half the budget its earliest waiter had left then. */
function gatherUntil(slot: BatchSlot): number {
  let due = Math.min(slot.joinedAt + BATCH_GATHER_QUIET_MS, slot.createdAt + BATCH_GATHER_MAX_MS)
  for (const waiter of slot.waiters) {
    if (!waiter.settled && waiter.deadlineAtMs !== undefined) due = Math.min(due, slot.createdAt + Math.max(0, waiter.deadlineAtMs - slot.createdAt) / 2)
  }
  return due
}

/** A batched read was re-issued for waiters that joined it. */
const REISSUE = Symbol('reissue')

const readerIds = new WeakMap<AxiosInstance, number>()
let nextReaderId = 0

function readerId(reader: AxiosInstance): number {
  let id = readerIds.get(reader)
  if (id === undefined) {
    id = ++nextReaderId
    readerIds.set(reader, id)
  }
  return id
}

/** The failed read of a sandbox a partial batch answer omitted. */
function unreadError(sandboxId: string): ServiceUnavailableError {
  return new ServiceUnavailableError(`sandbox ${sandboxId} was not read: some endpoints went unread`, { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'SDK' })
}

function idCost(sandboxId: string): number {
  return encodeURIComponent(sandboxId).length + 3
}

function timeoutError(sandboxId: string, cause?: unknown): RequestTimeoutError {
  return new RequestTimeoutError(
    `sandbox ${sandboxId} did not reach the requested state before timeout`,
    { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause },
  )
}

// ---------------------------------------------------------------------------
// Socket state
// ---------------------------------------------------------------------------

/**
 * A socket's key: a learned destination (the `X-Daytona-Cell` value of a
 * response) or a region tag. The two are kept apart, as the Go SDK's
 * `endpointKey` keeps them: a learned value equal to a region tag is still its
 * own socket, so a region tag's socket only ever serves that region. The
 * string is injective: the kind's letter, a colon, then the value.
 */
type SocketKey = string & { readonly __socketKey: true }

function regionKey(region: string): SocketKey {
  // SAFETY: the brand marks a string built by a key constructor; the "r:" kind prefix keeps it apart from every learned key.
  return `r:${region}` as SocketKey
}

function learnedKey(destination: string): SocketKey {
  // SAFETY: the brand marks a string built by a key constructor; the "l:" kind prefix keeps it apart from every region key.
  return `l:${destination}` as SocketKey
}

/** The socket serves a learned destination, not a region's own stream. */
function isLearnedKey(key: SocketKey): boolean {
  return key.startsWith('l:')
}

interface SocketState {
  key: SocketKey
  readonly region: string
  readonly subscriptions: Set<string>
  /** How many of `subscriptions` have a live waiter: kept at every change of either (subscribeId, unsubscribeId, clearSubscriptions, the waiter add and remove paths), so hasAnyWaiterFor is O(1). A scan of a set that many waits just left walks the entries they left behind. */
  waiting: number
  consecutiveFailures: number
  /** Consecutive `4401` closes. A fresh ticket is the right answer to the
   *  first one; repeating it without end is not. */
  credentialRefusals: number
  mintRefusals: number
  permanentFallback: boolean
  /** The socket's waiters are read with batched reads (fallback, or a refused mint) until it opens. */
  reading: boolean
  loopRunning: boolean
  reconcileTimer: ReturnType<typeof setInterval> | undefined
  staleTimer: ReturnType<typeof setTimeout> | undefined
  ws: WebSocket | undefined
  readonly versions: Map<string, number>
  readonly rawStates: Map<string, string>
  /** The error message the latest frame carried, per id; absent when it carried none. */
  readonly reasons: Map<string, string>
  /** The wake fields (`start_pending`, `last_error`, `cause`) the frame of the state held carried. */
  readonly wakes: Map<string, FrameWakeFields>
  /** Pending `idleCloseMs` close; undefined when the knob is off or a
   *  waiter is live. */
  idleTimer: ReturnType<typeof setTimeout> | undefined
  closeGraceTimer: ReturnType<typeof setTimeout> | undefined
  clientPingTimer: ReturnType<typeof setTimeout> | undefined
  /** When the liveness ping went out, while it is unanswered. */
  pingSentAt: number | undefined
  /** Ends the running socket as dead (set while `runWs` runs). */
  declareDead: (() => void) | undefined
  reconnectAttempt: number
  readonly refusedRetryIds: Set<string>
  refusedRetryTimer: ReturnType<typeof setTimeout> | undefined
  readonly pendingSubscribeIds: Set<string>
  readonly pendingUnsubscribeIds: Set<string>
  /** Ids whose pending unsubscribe a re-subscribe cancelled in this window: the
   *  server still holds them, so a dropped re-subscribe must unsubscribe after all. */
  readonly unsubscribeReplacedIds: Set<string>
  subscribeFlushTimer: ReturnType<typeof setTimeout> | undefined
  /** When the flush timer is due, and when a flush last ran: a flush brought forward for a short final-check window never runs sooner than one flush delay after the last one (enqueueSubscribeIds). */
  subscribeFlushDueAt: number
  lastFlushAt: number
  readonly snapshotPending: Map<string, number>
  /** When each subscribed id was last sent a subscribe or given a state frame. */
  readonly heardAt: Map<string, number>
  /** When the current wait on each subscribed id began (its stale threshold grows with the wait's age). */
  readonly waitedSince: Map<string, number>
  /** The last decoded state per subscribed id: a new waiter on an id the
   *  socket already holds is judged against it at once (a sandbox resting in
   *  its target state emits no further event). */
  readonly states: Map<string, SandboxState>
  /** Resolved when a waiter registers; the socket loop parks on it while it
   *  has nothing to subscribe instead of polling. */
  wake: (() => void) | undefined
  clientClosing: boolean
  lastFrameAt: number
  /** When each id's latest subscribe went out on this socket. */
  readonly lastSent: Map<string, number>
  /** The tail of this socket's subscribe and unsubscribe sends, which go out one at a time, in order. */
  sendChain: Promise<void>
  /** The terminal report of each id a confirming read refuted (wire status and version): a frame or held state repeating it decides nothing. */
  readonly refuted: Map<string, string>
  /** The confirming reads under way (or done) for each id's latest report. */
  readonly confirms: Map<string, Confirm>
  /** When a frame repeating an id's refuted report last arrived, until one that does not: the final check then still reads. */
  readonly repeatedAt: Map<string, number>
  /** When each id's unanswered subscribes went out, oldest first: the server
   *  answers them in order, and one answer may stand for several
   *  (answeredSubscribe pairs it with the oldest). */
  readonly sentAt: Map<string, number[]>
  /** The send time of the latest subscribe of each id a snapshot or a per-id NOT_FOUND answered (answeredSubscribe): the final check's answer. */
  readonly answeredAt: Map<string, number>
  /** When each id was last refused with LIMIT (per id, or the whole socket). */
  readonly limitedAt: Map<string, number>
  subscribeTokens: number
  subscribeTokensAt: number
}

// ---------------------------------------------------------------------------
// Waiter utilities
// ---------------------------------------------------------------------------

/** What a batched read holds for when the caller names nothing: the
 *  predicate's one target, given the wire status the waiter last saw. */
function defaultReadQuery(waiter: Waiter): ReadQuery {
  const wire = predicateFallbackWaitState(waiter.predicate)
  if (wire === undefined) return undefined
  return [waitQueryKey(wire, waiter.predicate.terminalStates, waiter.lastRaw), wire]
}

/** Take `w` out of `waiters`: true when that left its id with none. */
function removeWaiter(waiters: Map<string, Waiter[]>, w: Waiter): boolean {
  const list = waiters.get(w.sandboxId)
  if (!list) return false
  const idx = list.indexOf(w)
  if (idx < 0) return false
  list.splice(idx, 1)
  if (list.length > 0) return false
  waiters.delete(w.sandboxId)
  return true
}

// ---------------------------------------------------------------------------
// WaitHub
// ---------------------------------------------------------------------------

/** @internal */
export class WaitHub {
  private readonly api: AxiosInstance
  private readonly apiUrl: string
  private readonly sockets: Map<SocketKey, SocketState>
  /** Called whenever a subscribe frame goes out on any socket (a final check's re-subscribe may ride a socket created after it was queued). */
  private readonly subscribeSentListeners = new Set<() => void>()
  private readonly learned: Map<string, string>
  /** The latest freshness stamp (`stamp()`). */
  private lastStamp = 0
  private readonly waiters: Map<string, Waiter[]>
  private readonly known: Map<string, true>
  private readonly config: { readonly enabled: boolean; readonly reconcileIntervalMs: number; readonly idleCloseMs: number | undefined }
  private readonly wsFactory: WebSocketFactory
  private readonly openTimeoutMs: number
  private readonly closeGraceMs: number
  private readonly clientPingAfterMs: number
  private readonly pongDeadlineMs: number
  private readonly finalCheckReserveMs: number
  private readonly batchMinIntervalMs: number
  private readonly batchMaxIntervalMs: number
  private readonly slots: Map<string, BatchSlot[]>
  /** Confirming reads collecting, by transport and socket. */
  private readonly confirmWindows = new Map<AxiosInstance, Map<string, ConfirmWindow>>()
  /** A 429 or 503 holds every batch back until then. */
  private batchPausedUntil: number
  /** The retry hint behind that pause: each batch resumes up to 10% of it later. */
  private batchPauseMs = 0
  private readonly subscribeFlushMs: number
  private readonly staleAfterMinMs: number
  private readonly staleAfterMs: number
  private readonly staleAfterSlowMs: number
  private readonly staleSlowAfterMs: number
  private readonly staleSweepTickMs: number
  private readonly staleSweepMaxIds: number
  private readonly confirmRereadMs: readonly number[]
  private readonly confirmRereadMaxMs: number
  private refCount: number
  private waiterPin: ReturnType<typeof setInterval> | undefined
  closed: boolean

  constructor(
    apiUrl: string,
    apiKey: string,
    config: EventsHubConfig,
    wsFactory: WebSocketFactory,
    api?: AxiosInstance,
    timings: {
      readonly openTimeoutMs?: number
        readonly closeGraceMs?: number
        readonly clientPingAfterMs?: number
        readonly pongDeadlineMs?: number
        readonly finalCheckReserveMs?: number
        readonly batchMinIntervalMs?: number
        readonly batchMaxIntervalMs?: number
        readonly subscribeFlushMs?: number
        readonly staleAfterMinMs?: number
        readonly staleAfterMs?: number
        readonly staleAfterSlowMs?: number
        readonly staleSlowAfterMs?: number
        readonly staleSweepTickMs?: number
        readonly staleSweepMaxIds?: number
        readonly confirmRereadMs?: readonly number[]
        readonly confirmRereadMaxMs?: number
      } = {},
  ) {
    this.apiUrl = apiUrl.replace(/\/$/, '')
    // The SDK's own client (identity headers, typed errors), not a bare axios
    // instance: a 404 on the ticket must arrive as `NotFoundError`.
    this.api = api ?? createHttpClient(this.apiUrl, apiKey, 30_000)
    this.config = {
      enabled: config.enabled ?? true,
      // Leave room for the ±10% jitter so a clamped interval stays a valid timer.
      reconcileIntervalMs: Math.min(
        clampTimerDelayMs(config.reconcileIntervalMs ?? 60_000) ?? 60_000,
        Math.floor(MAX_TIMER_DELAY_MS / (1 + RECONCILE_JITTER)),
      ),
      // Unset means "the runtime's default", resolved per socket in
      // `idleCloseFor`: none where the socket can be released from the event
      // loop (Node) or never pins it (browsers).
      idleCloseMs: clampTimerDelayMs(config.idleCloseMs),
    }
    this.wsFactory = wsFactory
    this.openTimeoutMs = timings.openTimeoutMs ?? DEFAULT_OPEN_TIMEOUT_MS
    this.closeGraceMs = timings.closeGraceMs ?? DEFAULT_CLOSE_GRACE_MS
    this.sockets = new Map()
    this.learned = new Map()
    this.waiters = new Map()
    this.known = new Map()
    this.refCount = 0
    this.waiterPin = undefined
    this.closed = false
    this.clientPingAfterMs = timings.clientPingAfterMs ?? DEFAULT_CLIENT_PING_AFTER_MS
    this.pongDeadlineMs = timings.pongDeadlineMs ?? DEFAULT_PONG_DEADLINE_MS
    this.finalCheckReserveMs = timings.finalCheckReserveMs ?? FINAL_CHECK_RESERVE_MS
    this.batchMinIntervalMs = timings.batchMinIntervalMs ?? BATCH_MIN_INTERVAL_MS
    this.batchMaxIntervalMs = timings.batchMaxIntervalMs ?? BATCH_MAX_INTERVAL_MS
    this.slots = new Map()
    this.batchPausedUntil = 0
    this.subscribeFlushMs = clampTimerDelayMs(timings.subscribeFlushMs) ?? DEFAULT_SUBSCRIBE_FLUSH_MS
    this.staleAfterMinMs = timings.staleAfterMinMs ?? DEFAULT_STALE_AFTER_MIN_MS
    this.staleAfterMs = timings.staleAfterMs ?? DEFAULT_STALE_AFTER_MS
    this.staleAfterSlowMs = timings.staleAfterSlowMs ?? DEFAULT_STALE_AFTER_SLOW_MS
    this.staleSlowAfterMs = timings.staleSlowAfterMs ?? DEFAULT_STALE_SLOW_AFTER_MS
    this.staleSweepTickMs = timings.staleSweepTickMs ?? DEFAULT_STALE_SWEEP_TICK_MS
    this.confirmRereadMs = timings.confirmRereadMs ?? CONFIRM_REREAD_MS
    this.confirmRereadMaxMs = timings.confirmRereadMaxMs ?? CONFIRM_REREAD_MAX_MS
    this.staleSweepMaxIds =
      timings.staleSweepMaxIds ?? Math.max(1, Math.floor((STALE_SWEEP_IDS_PER_SECOND * this.staleSweepTickMs) / 1_000))
    credentialSafeDiagnostics(this, () => ({ type: 'WaitHub' }))
  }

  /** Whether waits ride the socket at all (config, then the environment). */
  get enabled(): boolean {
    return this.config.enabled && !eventsDisabledEnv()
  }

  attach(): void {
    this.refCount++
  }

  async detach(): Promise<void> {
    this.refCount--
    if (this.refCount <= 0) await this.closeHub()
  }

  private async closeHub(): Promise<void> {
    if (this.closed) return
    this.closed = true
    this.clearWaiterPin()
    for (const sock of this.sockets.values()) {
      clearReconcileTimer(sock)
      clearStaleTimer(sock)
      this.clearIdleClose(sock)
      this.clearClientPing(sock)
      clearCloseGraceTimer(sock)
      this.clearPendingSubscribeFlush(sock)
      if (sock.refusedRetryTimer !== undefined) {
        clearTimeout(sock.refusedRetryTimer)
        sock.refusedRetryTimer = undefined
      }
      sock.refusedRetryIds.clear()
      // A confirming read in flight is aborted (its request too), and its
      // back-off timer cleared.
      this.dropConfirms(sock)
      sock.wake?.()
      if (sock.ws !== undefined) {
        try {
          this.closeSocket(sock)
        } catch {
          // ignore
        }
      }
    }
    for (const slots of this.slots.values()) {
      for (const slot of slots) {
        slot.abort?.abort()
        slot.wake?.()
      }
    }
    for (const byReader of this.confirmWindows.values()) {
      for (const window of byReader.values()) {
        if (window.timer !== undefined) clearTimeout(window.timer)
        for (const entry of window.entries.values()) entry.reject(new ClientClosedError())
      }
    }
    this.confirmWindows.clear()
    // The hub closes when its last client does.
    const err = new ClientClosedError()
    for (const list of this.waiters.values()) {
      for (const w of list) {
        this.clearWaiterTimers(w)
        w.settled = true
        w.reject(err)
      }
    }
    this.waiters.clear()
    for (const sock of this.sockets.values()) sock.waiting = 0
    this.slots.clear()
    this.clearWaiterPin()
  }

  private armWaiterPin(): void {
    if (this.waiters.size === 0 || this.waiterPin !== undefined) return
    this.waiterPin = setInterval(() => {}, WAITER_PIN_INTERVAL_MS)
  }

  private clearWaiterPin(): void {
    if (this.waiters.size > 0 || this.waiterPin === undefined) return
    clearInterval(this.waiterPin)
    this.waiterPin = undefined
  }

  private removeWaiter(waiter: Waiter): void {
    if (removeWaiter(this.waiters, waiter)) this.countWaiting(waiter.sandboxId, -1)
    this.clearWaiterPin()
  }

  // The live-waiter count of each socket (SocketState.waiting) follows every
  // change of its subscriptions and of the waiters of an id.

  private subscribeId(sock: SocketState, sandboxId: string): void {
    if (sock.subscriptions.has(sandboxId)) return
    sock.subscriptions.add(sandboxId)
    if ((this.waiters.get(sandboxId)?.length ?? 0) > 0) sock.waiting++
  }

  private unsubscribeId(sock: SocketState, sandboxId: string): void {
    if (!sock.subscriptions.delete(sandboxId)) return
    if ((this.waiters.get(sandboxId)?.length ?? 0) > 0) sock.waiting--
  }

  private clearSubscriptions(sock: SocketState): void {
    sock.subscriptions.clear()
    sock.waiting = 0
  }

  /** The id gained its first waiter (`delta` 1) or lost its last (-1): every socket that subscribes it counts that. */
  private countWaiting(sandboxId: string, delta: number): void {
    for (const sock of this.sockets.values()) {
      if (sock.subscriptions.has(sandboxId)) sock.waiting += delta
    }
  }

  private clearWaiterTimers(waiter: Waiter): void {
    if (waiter.timeoutTimer !== undefined) {
      clearTimeout(waiter.timeoutTimer)
      waiter.timeoutTimer = undefined
    }
    waiter.finalLimited = undefined
    if (waiter.finalCheckTimer !== undefined) {
      clearTimeout(waiter.finalCheckTimer)
      waiter.finalCheckTimer = undefined
    }
    waiter.stopSubscribeWatch?.()
    this.stopReading(waiter)
    waiter.detach?.()
    waiter.detach = undefined
  }

  private takeWaiters(sandboxId: string): Waiter[] {
    const waiters = this.waiters.get(sandboxId) ?? []
    if (this.waiters.delete(sandboxId) && waiters.length > 0) this.countWaiting(sandboxId, -1)
    this.clearWaiterPin()
    return waiters
  }

  private rememberKnown(sandboxId: string): void {
    if (this.known.has(sandboxId)) this.known.delete(sandboxId)
    this.known.set(sandboxId, true)
    if (this.known.size <= KNOWN_IDS_CAP) return
    const oldest = this.known.keys().next().value
    if (typeof oldest === 'string') this.known.delete(oldest)
  }

  // ------------------------------------------------------------------
  // Remembering events destinations
  // ------------------------------------------------------------------

  /**
   * Record a region's events destination. The region is keyed as
   * `socketKeyFor` keys a wait (the id's tag, else `regionHint`), so a sandbox
   * whose id carries no tag learns its region's destination too; with neither,
   * nothing is learned.
   */
  learn(sandboxId: string, destination: string, regionHint?: string): void {
    if (!destination) return
    const [, region] = this.socketKeyFor(sandboxId, regionHint)
    if (region === '_' || strip(region).toLowerCase() === 'local') return
    const previousDestination = this.learned.get(region)
    if (previousDestination === destination) return
    this.learned.set(region, destination)
    this.rekeySocket(region, previousDestination, destination)
    this.regroupMoved()
  }

  private rekeySocket(region: string, previousDestination: string | undefined, destination: string): void {
    const destinationKey = learnedKey(destination)
    const destinationSocket = this.sockets.get(destinationKey)

    if (previousDestination !== undefined) {
      const previousKey = learnedKey(previousDestination)
      const previousSocket = this.sockets.get(previousKey)
      if (previousSocket === undefined) return // no wait rode the previous destination
      const targetSocket = destinationSocket ?? this.ensureSocket(destinationKey, region)
      if ([...this.learned.values()].includes(previousDestination)) {
        // Another region still uses the previous destination: only this
        // region's ids move, and that socket stays for the others.
        const moving = [...previousSocket.subscriptions].filter(
          (sid) => (this.waiters.get(sid)?.length ?? 0) > 0 && this.routingRegion(sid) === region,
        )
        this.moveIds(previousSocket, targetSocket, moving)
      } else {
        this.moveSocketSubscriptions(previousKey, previousSocket, targetSocket, false)
      }
      return
    }

    const regionalKey = regionKey(region)
    const regionalSocket = this.sockets.get(regionalKey)
    if (regionalSocket === undefined) return

    if (destinationSocket === undefined) {
      // Reuse the regional socket under the learned destination key.
      this.sockets.delete(regionalKey)
      regionalSocket.key = destinationKey
      this.sockets.set(destinationKey, regionalSocket)
    } else {
      this.moveSocketSubscriptions(regionalKey, regionalSocket, destinationSocket, true)
    }
  }

  private moveSocketSubscriptions(
    sourceKey: SocketKey,
    source: SocketState,
    destination: SocketState,
    preserveState: boolean,
  ): void {
    const movedIds = [...source.subscriptions]

    for (const sid of movedIds) {
      this.subscribeId(destination, sid)
      const sourceVersion = source.versions.get(sid)
      const destinationVersion = destination.versions.get(sid)
      if (sourceVersion !== undefined && (destinationVersion === undefined || sourceVersion > destinationVersion)) {
        destination.versions.set(sid, sourceVersion)
      }
      const pendingVersion = source.snapshotPending.get(sid)
      if (pendingVersion !== undefined) destination.snapshotPending.set(sid, pendingVersion)
      const waitedSince = source.waitedSince.get(sid)
      // The newer start of the two, as a new waiter would set it.
      if (waitedSince !== undefined) destination.waitedSince.set(sid, Math.max(waitedSince, destination.waitedSince.get(sid) ?? waitedSince))
      if (preserveState && source.refuted.get(sandboxIdentity(sid)) === reportKey(source.rawStates.get(sid) ?? '', sourceVersion ?? -1)) {
        // A held report a read refuted on the source: the move drops that
        // refutation (confirmations are per socket), so the state is not
        // carried either; the destination's own snapshot decides, and is
        // confirmed again if it repeats the report. Nothing older than the
        // recorded version stays held there.
        if (destination.versions.get(sid) === sourceVersion) {
          destination.states.delete(sid)
          destination.rawStates.delete(sid)
          destination.reasons.delete(sid)
          destination.wakes.delete(sid)
        }
      } else if (preserveState) {
        const sourceState = source.states.get(sid)
        if (sourceState !== undefined) destination.states.set(sid, sourceState)
        const sourceRawState = source.rawStates.get(sid)
        if (sourceRawState !== undefined) destination.rawStates.set(sid, sourceRawState)
        // The reason belongs to the state it came with: a source state
        // without one clears the destination's.
        const sourceReason = source.reasons.get(sid)
        if (sourceReason !== undefined) destination.reasons.set(sid, sourceReason)
        else if (sourceState !== undefined) destination.reasons.delete(sid)
        const sourceWake = source.wakes.get(sid)
        if (sourceWake !== undefined) destination.wakes.set(sid, sourceWake)
        else if (sourceState !== undefined) destination.wakes.delete(sid)
      }
      if (source.refusedRetryIds.has(sid)) destination.refusedRetryIds.add(sid)
    }

    this.clearPendingSubscribeFlush(source)
    this.clearSubscriptions(source)
    source.heardAt.clear()
    source.waitedSince.clear()
    source.states.clear()
    source.rawStates.clear()
    source.reasons.clear()
    source.wakes.clear()
    source.versions.clear()
    source.snapshotPending.clear()
    source.refusedRetryIds.clear()
    if (source.refusedRetryTimer !== undefined) {
      clearTimeout(source.refusedRetryTimer)
      source.refusedRetryTimer = undefined
    }
    source.sentAt.clear()
    source.lastSent.clear()
    this.dropConfirms(source)
    // Batched reads follow the waiters to their new socket's mode.
    for (const sid of movedIds) {
      for (const waiter of this.waiters.get(sid) ?? []) {
        if (destination.reading) this.readWaiter(waiter)
        else if (!waiter.readOnce) this.stopReading(waiter)
      }
    }
    destination.wake?.()
    // A final check waiting for its re-subscribe looks at its new socket.
    this.notifySubscribes()
    if (destination.ws !== undefined && destination.ws.readyState === WS_OPEN && movedIds.length > 0) {
      void this.sendSubscribeIds(destination, movedIds)
    }
    // A connected destination with no waiter until now runs no sweep.
    if (destination.ws !== undefined && destination.ws.readyState === WS_OPEN && this.hasAnyWaiterFor(destination)) {
      this.armStaleSweep(destination)
    }
    if (!destination.permanentFallback) this.ensureSocketLoop(destination)
    clearReconcileTimer(source)
    clearStaleTimer(source)
    this.clearIdleClose(source)
    this.closeSocket(source)
    this.sockets.delete(sourceKey)
    if (destination.refusedRetryIds.size > 0) this.scheduleRefusedRetry(destination)
  }

  // ------------------------------------------------------------------
  // Routing
  // ------------------------------------------------------------------

  /** The socket key for the id (its region's learned destination, else its region tag; the two kinds never alias) and the region its socket dials. */
  private socketKeyFor(sandboxId: string, regionHint?: string): [SocketKey, string] {
    let region = regionOf(sandboxId)
    if (region === '_' && regionHint) region = regionHint
    const destination = this.learned.get(region)
    const key = destination === undefined ? regionKey(region) : learnedKey(destination)
    return [key, region]
  }

  /** The region a sandbox's waits are routed by: its id's tag, else the region hint they were placed with (as `socketKeyFor` keys them), so an untagged id finds the endpoint its region learned. */
  private routingRegion(sandboxId: string): string {
    const hint = (this.waiters.get(sandboxId) ?? []).find((w) => w.regionHint)?.regionHint
    return this.socketKeyFor(sandboxId, hint)[1]
  }

  private ensureSocket(key: SocketKey, region: string): SocketState {
    let sock = this.sockets.get(key)
    if (sock === undefined) {
      sock = {
        key,
        region,
        subscriptions: new Set(),
        waiting: 0,
        consecutiveFailures: 0,
        credentialRefusals: 0,
        mintRefusals: 0,
        reconnectAttempt: 0,
        permanentFallback: false,
        reading: false,
        loopRunning: false,
        reconcileTimer: undefined,
        staleTimer: undefined,
        ws: undefined,
        versions: new Map(),
        rawStates: new Map(),
        reasons: new Map(),
        wakes: new Map(),
        idleTimer: undefined,
        closeGraceTimer: undefined,
        clientPingTimer: undefined,
        pingSentAt: undefined,
        declareDead: undefined,
        refusedRetryIds: new Set(),
        refusedRetryTimer: undefined,
        pendingSubscribeIds: new Set(),
        pendingUnsubscribeIds: new Set(),
        unsubscribeReplacedIds: new Set(),
        subscribeFlushTimer: undefined,
        subscribeFlushDueAt: 0,
        lastFlushAt: -Infinity,
        snapshotPending: new Map(),
        heardAt: new Map(),
        waitedSince: new Map(),
        states: new Map(),
        wake: undefined,
        clientClosing: false,
        lastFrameAt: Date.now(),
        lastSent: new Map(),
        sendChain: Promise.resolve(),
        refuted: new Map(),
        confirms: new Map(),
        repeatedAt: new Map(),
        sentAt: new Map(),
        answeredAt: new Map(),
        limitedAt: new Map(),
        subscribeTokens: SUBSCRIBE_BURST,
        subscribeTokensAt: Date.now(),
      }
      this.sockets.set(key, sock)
    }
    return sock
  }

  private ensureSocketLoop(sock: SocketState): void {
    if (!sock.loopRunning) {
      sock.loopRunning = true
      void this.socketLoop(sock)
    }
  }

  // ------------------------------------------------------------------
  // Public wait entry point
  // ------------------------------------------------------------------

  /**
   * Wait for a predicate on `sandboxId`.
   *
   * While the waiter's socket is open or reconnecting, only the socket
   * decides. A terminal state that is not a target, `destroyed` included,
   * whether a frame reports it or the hub already held it, is confirmed by a
   * confirming read shared by every wait on the sandbox (by identity) on the
   * socket, batched with the others that fall due together (a plain read when
   * alone: `reportTerminal`), and that read decides; a report it refuted
   * decides nothing when repeated, held or not. With `confirmHeld`, a held
   * target is confirmed by re-subscribing the id, whose snapshot decides. A
   * bounded wait the event stream decides (a wait read in batches has none),
   * still pending when min(15 s, budget / 4) is left, re-subscribes its id once (the final check), and is read once through the
   * batched reads, unheld, if this id's own answer does not arrive within
   * min(the pong deadline, half the budget left). The README's "How waits
   * work" states the full rules. When the socket cannot
   * open (fallback, a refused mint) or events are off, the waiter is read with
   * `GET /sandboxes/batch-wait` together with the other waiters, held for
   * `readQuery()` (a newcomer joins a batch on the wire, which is re-issued
   * with it); a read decides like a frame, with no confirmation, and an id the
   * read omits is `NotFoundError`, unless the response says some endpoints
   * could not be read or carries an item no request named (then it is read
   * again next round). Answers match ids by `sandboxIdentity`. A failed
   * batch request is a failed read of every id in it, never a not-found. The reads go through `reader`, the
   * waiting client's API instance (the hub's own when none is given).
   */
  async wait(
    sandboxId: string,
    predicate: Predicate,
    options: {
      readonly timeout?: number
      readonly regionHint?: string
      readonly onObserved?: (outcome: WaitOutcome) => void
      readonly confirmHeld?: boolean
      readonly readQuery?: () => ReadQuery
      readonly reader?: AxiosInstance
      /** The owning client's closed signal: ends the wait with `ClientClosedError`. */
      readonly signal?: AbortSignal
    } = {},
  ): Promise<WaitOutcome> {
    const { timeout, regionHint, onObserved } = options
    if (this.closed || options.signal?.aborted === true) throw new ClientClosedError()
    // The wait fails up front, as a read of the id would.
    refuseUnreadableId(sandboxId)
    const start = Date.now()
    const deadline = timeout === undefined || timeout === 0 ? undefined : start + timeout
    if (deadline !== undefined && timeout !== undefined && timeout < 0) throw timeoutError(sandboxId)

    const waiter = this.registerWaiter(sandboxId, predicate, deadline, onObserved, { ...options, regionHint })
    // A budget already spent at registration (or a client closed meanwhile)
    // settled the waiter there: nothing is subscribed or read for it.
    if (waiter.settled) return waiter.promise
    const confirmHeld = options.confirmHeld === true

    if (!this.enabled) {
      this.readWaiter(waiter)
    } else {
      const [key, region] = this.socketKeyFor(sandboxId, regionHint)
      const sock = this.ensureSocket(key, region)
      let held = sock.subscriptions.has(sandboxId) && !sock.snapshotPending.has(sandboxId)
        ? sock.states.get(sandboxId)
        : undefined
      if (held !== undefined && this.judgeRefutedRepeat(sock, sandboxId, sock.rawStates.get(sandboxId) ?? '', sock.versions.get(sandboxId) ?? -1)) {
        // A held repeat of a report a read refuted decides nothing, not even
        // for a wait whose target it is: the stored read judges the new wait
        // instead, as for a frame repeating it.
        held = undefined
      }
      if (held !== undefined) {
        const outcome = withWakeFields(withReason({ state: held, rawState: sock.rawStates.get(sandboxId) ?? '', version: sock.versions.get(sandboxId) }, sock.reasons.get(sandboxId)), sock.wakes.get(sandboxId))
        const verdict = evaluate(predicate, outcome, sock.versions.get(sandboxId))
        if (verdict === 'resolve' && !confirmHeld) {
          this.dropWaiter(waiter)
          return outcome
        }
        if (verdict === 'resolve') {
          // A held target may predate the operation (a start, or a restart,
          // which ends where it began): the snapshot of a fresh subscribe decides.
          waiter.confirmSince = this.stamp()
          this.enqueueSubscribeIds(sock, [sandboxId])
        } else if (verdict === 'reject') {
          // A held terminal state, `destroyed` included, may be provisional
          // even when a fresh snapshot repeats it: one read decides (none for
          // a report a read already refuted). The wait observes it first, as
          // it does a live report: a failed read leaves the report deciding.
          if (!staleForWake(predicate, outcome)) {
            waiter.lastRaw = outcome.rawState || waiter.lastRaw
            waiter.observe?.(outcome)
          }
          this.reportTerminal(sock, sandboxId, outcome, sock.versions.get(sandboxId) ?? -1)
        }
      } else if (confirmHeld && sock.subscriptions.has(sandboxId) && sock.snapshotPending.has(sandboxId)) {
        // A snapshot of a subscribe sent before this step is on its way (the
        // held state is hidden meanwhile): it may predate the operation, so
        // only the snapshot of a fresh subscribe, or a live event, decides.
        waiter.confirmSince = this.stamp()
        this.enqueueSubscribeIds(sock, [sandboxId])
      }
      this.clearIdleClose(sock)
      setLoopHold(sock.ws, true)
      const fresh = !sock.subscriptions.has(sandboxId)
      this.subscribeId(sock, sandboxId)
      // The newest waiter's start: a fresh wait (a start() next to an old
      // background wait, say) gets the young schedule, not the old wait's.
      // The young schedule re-subscribes sooner, so the older wait on the
      // same id is never checked less often for it.
      sock.waitedSince.set(sandboxId, start)
      this.scheduleClientPing(sock)
      if (fresh) this.enqueueSubscribeIds(sock, [sandboxId])
      if (sock.reading) this.readWaiter(waiter)
      if (!sock.permanentFallback) {
        this.ensureSocketLoop(sock)
        sock.wake?.()
        if (sock.ws !== undefined && sock.ws.readyState === WS_OPEN) this.armStaleSweep(sock)
      }
      if (deadline !== undefined) {
        const [resubscribeAfter, silence] = finalCheckSchedule(deadline - start, this.finalCheckReserveMs, this.pongDeadlineMs, jittered(1))
        if (resubscribeAfter < deadline - start) {
          const t = setTimeout(() => { this.finalCheck(waiter, silence) }, Math.max(0, start + resubscribeAfter - Date.now()))
          unrefTimer(t)
          waiter.finalCheckTimer = t
        }
      }
    }
    return waiter.promise
  }

  // ------------------------------------------------------------------
  // Waiter management
  // ------------------------------------------------------------------

  private registerWaiter(
    sandboxId: string,
    predicate: Predicate,
    deadline: number | undefined,
    observe: ((outcome: WaitOutcome) => void) | undefined,
    options: { readonly confirmHeld?: boolean; readonly readQuery?: () => ReadQuery; readonly reader?: AxiosInstance; readonly signal?: AbortSignal; readonly regionHint?: string },
  ): Waiter & { promise: Promise<WaitOutcome> } {
    let outerResolve!: (outcome: WaitOutcome) => void
    let outerReject!: (err: Error) => void
    const promise = new Promise<WaitOutcome>((resolve, reject) => {
      outerResolve = resolve
      outerReject = reject
    })
    const waiter: Waiter & { promise: Promise<WaitOutcome> } = {
      sandboxId,
      predicate,
      resolve: outerResolve,
      reject: outerReject,
      deadlineAtMs: deadline,
      observe,
      reader: options.reader ?? this.api,
      regionHint: options.regionHint,
      readQuery: () => undefined,
      confirmHeld: options.confirmHeld === true,
      confirmSince: undefined,
      pendingReport: undefined,
      timeoutTimer: undefined,
      finalCheckTimer: undefined,
      stopSubscribeWatch: undefined,
      slot: undefined,
      readOnce: false,
      lastError: undefined,
      lastReadAt: undefined,
      lastRaw: undefined,
      settled: false,
      detach: undefined,
      promise,
    }
    waiter.readQuery = options.readQuery ?? ((): ReadQuery => defaultReadQuery(waiter))
    const list = this.waiters.get(sandboxId) ?? []
    list.push(waiter)
    this.waiters.set(sandboxId, list)
    if (list.length === 1) this.countWaiting(sandboxId, 1)
    this.armWaiterPin()
    if (deadline !== undefined) {
      armTimerUntilDeadline(deadline, (t) => { waiter.timeoutTimer = t }, () => {
        const report = waiter.pendingReport
        // The budget ran out before the confirming read decided: the report
        // itself is the outcome.
        if (report !== undefined) this.settle(waiter, report, 'reject')
        else this.failWaiter(waiter, timeoutError(sandboxId, waiter.lastError))
      })
    }
    const signal = options.signal
    if (signal !== undefined) {
      const onClose = (): void => { this.failWaiter(waiter, new ClientClosedError()) }
      if (signal.aborted) {
        queueMicrotask(onClose)
      } else {
        signal.addEventListener('abort', onClose, { once: true })
        waiter.detach = (): void => { signal.removeEventListener('abort', onClose) }
      }
    }
    return waiter
  }

  /** Take a waiter that never waited out of the hub (no promise to settle). */
  private dropWaiter(waiter: Waiter): void {
    waiter.settled = true
    this.clearWaiterTimers(waiter)
    this.removeWaiter(waiter)
  }

  /** Take a decided waiter out of the hub, and its subscription when it was the last. */
  private finishWaiter(waiter: Waiter): void {
    waiter.settled = true
    this.clearWaiterTimers(waiter)
    this.removeWaiter(waiter)
    // The socket that holds the id now: a learned destination may have moved
    // it since this wait registered.
    this.maybeUnsubscribeForId(waiter.sandboxId)
  }

  private settle(waiter: Waiter, outcome: WaitOutcome, verdict: EvalResult): void {
    if (verdict === 'keep' || waiter.settled) return
    this.finishWaiter(waiter)
    if (verdict === 'resolve') {
      waiter.resolve(outcome)
      return
    }
    waiter.reject(terminalError(waiter.sandboxId, waiter.predicate, outcome))
  }

  private failWaiter(waiter: Waiter, error: Error): void {
    if (waiter.settled) return
    this.finishWaiter(waiter)
    waiter.reject(error)
  }

  private maybeUnsubscribeForId(sandboxId: string): void {
    for (const sock of this.sockets.values()) {
      if (sock.subscriptions.has(sandboxId)) {
        this.maybeUnsubscribe(sock, sandboxId)
        break
      }
    }
  }

  private findSocketForSandbox(sandboxId: string): SocketState | undefined {
    for (const sock of this.sockets.values()) {
      if (sock.subscriptions.has(sandboxId)) return sock
    }
    return undefined
  }

  // ------------------------------------------------------------------
  // Final check (client_rules.final_check)
  // ------------------------------------------------------------------

  private finalCheck(waiter: Waiter, silenceMs: number): void {
    waiter.finalCheckTimer = undefined
    if (waiter.settled || waiter.slot !== undefined) return
    const sock = this.findSocketForSandbox(waiter.sandboxId)
    if (sock === undefined || sock.reading) return
    // Batched into the next subscribe frame with every other waiter's (sent
    // at once when the window is shorter than the flush delay); the silence
    // window starts when that frame goes out. A frame that does not go out
    // within the same window, counted from now, on a socket with no open
    // connection (it dropped and its reconnect hangs), is no answer either:
    // the one read runs then, or when the connection closes later with the
    // frame still unsent. While a connection is open the delay is the
    // client's own pacing: the check waits for the send.
    const queuedAt = this.stamp()
    const sendWithinMs = waiter.deadlineAtMs === undefined ? silenceMs : Math.min(silenceMs, Math.max(0, waiter.deadlineAtMs - queuedAt) / 2)
    this.enqueueSubscribeIds(sock, [waiter.sandboxId], sendWithinMs)
    const unsent = (): void => {
      if (waiter.settled || waiter.slot !== undefined) return
      const current = this.findSocketForSandbox(waiter.sandboxId)
      if (current === undefined || current.reading) return
      this.readWaiter(waiter, true)
    }
    this.whenSubscribeSent(waiter, queuedAt, queuedAt + sendWithinMs, unsent, (resubscribedAt) => {
      // The id moved to another socket before its re-subscribe went out there:
      // a send or an answer of that socket (its own watches') answers none of
      // this wait's requests. The check starts over on that socket.
      if (this.findSocketForSandbox(waiter.sandboxId) !== sock) {
        this.finalCheck(waiter, silenceMs)
        return
      }
      const left = waiter.deadlineAtMs === undefined ? silenceMs : Math.max(0, waiter.deadlineAtMs - resubscribedAt) / 2
      // Only this id's own answer counts: a snapshot or a per-id NOT_FOUND
      // answering the re-subscribe. Another id's frame, a pong or a LIMIT
      // does not; a LIMIT for the id (it gets no snapshot) reads at once.
      const decide = (limited: boolean): void => {
        waiter.finalCheckTimer = undefined
        waiter.finalLimited = undefined
        if (waiter.settled || waiter.slot !== undefined) return
        // A reconnect keeps the socket (an answer on its new connection
        // counts); a move to another socket starts the check over there.
        const current = this.findSocketForSandbox(waiter.sandboxId)
        if (current === undefined || current.reading) return
        if (current !== sock) {
          this.finalCheck(waiter, silenceMs)
          return
        }
        // A snapshot repeating a refuted report answers nothing: the read
        // still runs.
        const answered = (current.answeredAt.get(waiter.sandboxId) ?? -Infinity) >= resubscribedAt
        if (limited || !answered || (current.repeatedAt.get(sandboxIdentity(waiter.sandboxId)) ?? -Infinity) >= resubscribedAt) {
          this.readWaiter(waiter, true)
        }
      }
      if ((sock.limitedAt.get(waiter.sandboxId) ?? -Infinity) >= resubscribedAt) {
        decide(true)
        return
      }
      // Re-armed until the clock reaches the window's end: a timer given a
      // fractional delay can fire up to 1 ms early, and an answer in that
      // last millisecond still counts.
      armTimerUntilDeadline(resubscribedAt + Math.min(silenceMs, left), (t) => { waiter.finalCheckTimer = t }, () => decide(false))
      waiter.finalLimited = (): void => {
        if (waiter.finalCheckTimer !== undefined) clearTimeout(waiter.finalCheckTimer)
        decide(true)
      }
    })
  }

  /** A LIMIT for ids whose final check waits for its answer: no snapshot will come, so each such waiter is read once now. */
  private finalCheckRefused(sock: SocketState, sandboxIds: Iterable<string>): void {
    const now = this.stamp()
    for (const sandboxId of sandboxIds) {
      sock.limitedAt.set(sandboxId, now)
      for (const waiter of this.waiters.get(sandboxId) ?? []) waiter.finalLimited?.()
    }
  }

  /**
   * A freshness stamp: the wall clock in milliseconds, made strictly
   * increasing, so a subscribe sent in the same millisecond as a step's
   * registration still orders before or after it. Every time the freshness
   * rules compare (subscribe sends, a step's confirmation, a final check's
   * queueing, LIMITs and refuted repeats) is one of these.
   */
  private stamp(): number {
    this.lastStamp = Math.max(Date.now(), this.lastStamp + 0.001)
    return this.lastStamp
  }

  /**
   * Call `then` with when a subscribe of the waiter's id went out on its
   * socket at or after `since`, or `unsent` when none has by `sendBy` and the
   * socket has no open connection then (or when its connection closes later,
   * the subscribe still unsent); neither once the waiter is decided, its id
   * is read in batches, or its budget runs out first.
   */
  private whenSubscribeSent(waiter: Waiter, since: number, sendBy: number, unsent: () => void, then: (sentAt: number) => void): void {
    const check = (): boolean => {
      if (waiter.settled || waiter.slot !== undefined) return true
      const sock = this.findSocketForSandbox(waiter.sandboxId)
      if (sock === undefined || sock.reading) return true
      if (waiter.deadlineAtMs !== undefined && Date.now() >= waiter.deadlineAtMs) return true
      const sent = sock.lastSent.get(waiter.sandboxId)
      if (sent !== undefined && sent >= since) {
        then(sent)
        return true
      }
      if (Date.now() >= sendBy && !isOpen(sock)) {
        unsent()
        return true
      }
      return false
    }
    if (check()) return
    let guard: ReturnType<typeof setTimeout> | undefined
    // Listens on the hub, not one socket: a reconnect or a learned endpoint
    // can move the id to a socket created after this call. Woken by a send,
    // a connection's close or a move (notifySubscribes), and by `guard`.
    const stop = (): void => {
      this.subscribeSentListeners.delete(notify)
      if (waiter.stopSubscribeWatch === stop) waiter.stopSubscribeWatch = undefined
      if (guard !== undefined) {
        if (waiter.finalCheckTimer === guard) waiter.finalCheckTimer = undefined
        clearTimeout(guard)
        guard = undefined
      }
    }
    const notify = (): void => {
      if (check()) stop()
    }
    // Wakes at `sendBy`, or with the waiter's budget if that comes first (or
    // the listening ends when the waiter settles: clearWaiterTimers calls
    // stopSubscribeWatch). Timers can fire before a fractional target (Node
    // truncates the delay): one that does is armed again. Past `sendBy` on
    // an open connection, a send, the connection's close, a move or the
    // waiter's own timeout ends the listening.
    const arm = (): void => {
      guard = undefined
      const delayMs = Math.ceil(Math.min(sendBy, waiter.deadlineAtMs ?? Infinity) - Date.now())
      if (delayMs <= 0) return
      const t = setTimeout(() => {
        if (waiter.finalCheckTimer === t) waiter.finalCheckTimer = undefined
        if (check()) {
          stop()
          return
        }
        arm()
      }, delayMs)
      unrefTimer(t)
      guard = t
      waiter.finalCheckTimer = t
    }
    arm()
    waiter.stopSubscribeWatch = stop
    this.subscribeSentListeners.add(notify)
  }

  /** Wake every final check waiting for its re-subscribe to go out: a frame went out, a connection closed, or routing moved ids. */
  private notifySubscribes(): void {
    for (const notify of [...this.subscribeSentListeners]) notify()
  }

  // ------------------------------------------------------------------
  // Batched reads (client_rules.fallback)
  // ------------------------------------------------------------------

  /**
   * Read `waiter` with the batched reads until it is decided (or for one read
   * with `once`: the final check's, unheld, of the sandbox as it is now). A
   * waiter already read keeps its batch: the final check's one read stays
   * one, whatever the socket does before its answer, and ends with that
   * answer (`endReadOnce`). A waiter whose last seen state the server
   * answers a held read on at once starts in the unheld reads, as an answer
   * moves it there (`observeRead`).
   */
  private readWaiter(waiter: Waiter, once = false): void {
    if (waiter.slot !== undefined) return
    if (waiter.settled || this.closed) return
    waiter.readOnce = once
    const query = once ? undefined : waiter.readQuery()
    this.place(waiter, answeredAtOnce(query, waiter.lastRaw ?? '') ? undefined : query)
  }

  private place(waiter: Waiter, query: ReadQuery): void {
    // A fenced wake's reads are never held: a held read answers no resting
    // state, which can end the wake. It shares unheld batch-wait rounds.
    if (waiter.predicate.wake !== undefined) query = undefined
    const cost = idCost(waiter.sandboxId)
    if (cost > BATCH_MAX_ID_BYTES) {
      // No batch can carry it, and the API refuses the query string: the wait
      // fails, with no request sent.
      this.failWaiter(waiter, new BadRequestError(`sandbox id is too long to read: ${cost - 3} encoded bytes, at most ${BATCH_MAX_ID_BYTES - 3}`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' }))
      return
    }
    // One request never holds sandboxes of two socket endpoints.
    const [endpoint] = this.socketKeyFor(waiter.sandboxId, waiter.regionHint)
    const plain = waiter.predicate.wake !== undefined && waiter.plainReads === true
    const identity = sandboxIdentity(waiter.sandboxId)
    // A plain read carries one sandbox: its slot is keyed by it, so finding
    // it costs nothing however many fenced waits read other sandboxes.
    const key = `${readerId(waiter.reader)}:${JSON.stringify(endpoint)}:${JSON.stringify(query ?? null)}${plain ? `:plain:${identity}` : ''}`
    const slots = this.slots.get(key) ?? []
    this.slots.set(key, slots)
    // A batch on the wire takes newcomers too: they join its next round,
    // which re-issues the read with them (runBatch), so waits that register at
    // different times still share one request per query.
    // A wait on a sandbox a batch already reads joins that batch at no cost.
    let slot = slots.find((each) => each.ids.has(identity)) ?? slots.find((each) => slotCost(each, waiter) !== undefined)
    if (slot === undefined) {
      const now = Date.now()
      slot = { key, endpoint, reader: waiter.reader, query, waiters: [], ids: new Map(), asked: new Set(), riders: new Set(), holdMs: 0, idBytes: 0, running: false, inFlight: false, intervalMs: this.batchMinIntervalMs, statuses: new Map(), joinedDuringRound: false, gather: waiter.readOnce, createdAt: now, joinedAt: now, plain }
      slots.push(slot)
    }
    slotAdd(slot, waiter)
    slot.joinedAt = Date.now()
    if (slot.inFlight && ridesRequest(slot, waiter)) {
      // The request on the wire already carries its sandbox and is answered
      // before its budget ends: its answer reaches this wait too, so it is
      // not re-issued.
      slot.riders.add(waiter)
    } else if (slot.inFlight) {
      slot.joinedDuringRound = true
      slot.joined?.()
    } else if (slot.running) {
      // An idle batch whose interval grew: the newcomer pulls the next round
      // in to the minimum interval after the last one began.
      slot.joinedDuringRound = true
      slot.wake?.()
    }
    if (!slot.running) {
      slot.running = true
      void this.runBatch(slot)
    }
  }

  /**
   * The answer of one batch-wait request, or `REISSUE` when a waiter joined
   * the batch meanwhile: once the minimum interval since the request began,
   * lengthened by the round's `spread`, has passed, it is cancelled and
   * re-issued with the newcomers.
   */
  private raceJoin<T>(slot: BatchSlot, request: Promise<T>, startedMs: () => number, spread: number): Promise<T | typeof REISSUE> {
    return new Promise((resolve, reject) => {
      let timer: ReturnType<typeof setTimeout> | undefined
      const done = (): void => {
        if (timer !== undefined) clearTimeout(timer)
        // Only this call's callback: a re-issued request may have installed
        // its own by the time this (aborted) one settles.
        if (slot.joined === joined) slot.joined = undefined
      }
      // Re-checked each time the timer fires: the request may have gone out
      // (a slow credential) after the timer was set, which moves the mark.
      const check = (): void => {
        timer = undefined
        const left = startedMs() + this.batchMinIntervalMs * spread - Date.now()
        if (left <= 0) {
          done()
          resolve(REISSUE)
          return
        }
        timer = setTimeout(check, left)
        unrefTimer(timer)
      }
      const joined = (): void => {
        if (timer === undefined) check()
      }
      slot.joined = joined
      request.then((value) => { done(); resolve(value) }, (error: unknown) => { done(); reject(error instanceof Error ? error : new ConnectionError(String(error), { cause: error })) })
    })
  }

  /** After a routing move, every batch's moved waiters are placed again at once (replaceMoved), so they share their new endpoint's next request. */
  private regroupMoved(): void {
    for (const slots of [...this.slots.values()]) for (const slot of [...slots]) this.replaceMoved(slot)
  }

  /**
   * Before a round, place again every waiter of `slot` whose socket endpoint
   * changed since it joined (a routing move: a learned endpoint, a region
   * retry), so one request never holds sandboxes of two endpoints and the
   * waits of one endpoint share its batch (the Go SDK's `prepare`). The final
   * check's one read stays where it is: it is never re-sent.
   */
  private replaceMoved(slot: BatchSlot): void {
    for (const waiter of [...slot.waiters]) {
      if (waiter.readOnce || waiter.settled) continue
      if (this.socketKeyFor(waiter.sandboxId, waiter.regionHint)[0] === slot.endpoint) continue
      // With the query it was read with (one its last read may have made
      // unheld): a move changes no state, so it sends no held request.
      this.stopReading(waiter)
      this.place(waiter, slot.query)
    }
  }

  private stopReading(waiter: Waiter): void {
    const slot = waiter.slot
    waiter.slot = undefined
    waiter.readOnce = false
    if (slot === undefined) return
    const index = slot.waiters.indexOf(waiter)
    if (index >= 0) {
      slot.waiters.splice(index, 1)
      const identity = sandboxIdentity(waiter.sandboxId)
      const entry = slot.ids.get(identity)
      if (entry !== undefined && --entry.waits <= 0) {
        // The sandbox's last wait left: its bytes are free again.
        slot.ids.delete(identity)
        slot.idBytes -= idCost(entry.spelling)
      }
    }
    if (slot.waiters.length === 0) {
      slot.abort?.abort()
      // Its pause between rounds ends now: the loop sees it has no waiter.
      slot.wake?.()
      const slots = this.slots.get(slot.key)
      if (slots !== undefined) {
        const at = slots.indexOf(slot)
        if (at >= 0) slots.splice(at, 1)
        if (slots.length === 0) this.slots.delete(slot.key)
      }
    }
  }

  /**
   * One batch's rounds: a read of its ids, then the next no sooner than its
   * interval after this one began (1 s, growing to 2 s while none of its
   * sandboxes changed, each round lengthened by 0-20% and never shortened),
   * never before a shared 429/503 pause
   * ends. A waiter that joins while a read is on the wire is read in a
   * re-issued request, no sooner than the minimum interval after the read on
   * the wire began.
   */
  private async runBatch(slot: BatchSlot): Promise<void> {
    let started: number | undefined
    // The read back-off (doubling from READ_RETRY_MIN_DELAY_MS) and the pause
    // it asks for: at least the server's retry hint.
    let backoffMs = 0
    let retryPauseMs = 0
    // A retry hint counted from when its answer arrived (an epoch-ms time):
    // a slow failure must not spend the hint before it arrives.
    let retryNotBefore = 0
    // After an answer that arrived once the next round was already due (a
    // read held past its interval), that round's lengthening is waited from
    // the answer: it would otherwise be re-sent at once, and clients refused
    // together would renew their held reads in step.
    let quietUntil = 0
    let spread = 1
    let reissue = false
    try {
      // Waiters registered in the same turn share the first read; batches
      // that formed apart merge at their next round (absorbSiblings).
      for (let turn = 0; turn < 8; turn++) await Promise.resolve()
      while (slot.waiters.length > 0 && !this.closed) {
        let due = this.batchPausedUntil
        // Each batch resumes after the shared pause with its own spread.
        if (due > Date.now()) due += Math.random() * RECONCILE_JITTER * this.batchPauseMs
        if (started === undefined) {
          // The first read of a batch a final check opened gathers the
          // waiters that join meanwhile.
          if (slot.gather) due = Math.max(due, gatherUntil(slot))
        } else if (!reissue) {
          // A waiter that joined the last round is read at the minimum interval.
          const interval = (slot.joinedDuringRound ? this.batchMinIntervalMs : slot.intervalMs) * spread
          due = Math.max(due, started + interval, started + retryPauseMs * spread, retryNotBefore)
          if (!slot.joinedDuringRound) due = Math.max(due, quietUntil)
        }
        const pause = due - Date.now()
        if (pause > 0) {
          await new Promise<void>((resolve) => {
            const timer = setTimeout(() => { slot.wake = undefined; resolve() }, Math.min(pause, MAX_TIMER_DELAY_MS))
            unrefTimer(timer)
            slot.wake = () => {
              slot.wake = undefined
              clearTimeout(timer)
              resolve()
            }
          })
          continue
        }
        const now = Date.now()
        for (const waiter of [...slot.waiters]) {
          // Spent: no read is sent for it.
          if (waiter.deadlineAtMs !== undefined && waiter.deadlineAtMs <= now) this.failWaiter(waiter, timeoutError(waiter.sandboxId, waiter.lastError))
        }
        this.replaceMoved(slot)
        this.absorbSiblings(slot)
        const waiters = slot.waiters.filter((waiter) => !waiter.settled)
        if (waiters.length === 0) break
        reissue = false
        slot.joinedDuringRound = false
        // The round starts when its request goes out (the adapter's onSend),
        // not when it was scheduled, so the next round is never sent less
        // than the interval after it; scheduled now until then.
        const sent = { at: Date.now() }
        started = sent.at
        spread = batchSpread()
        for (const waiter of waiters) waiter.lastReadAt = started
        let found: Map<string, SandboxDto>
        let partial: boolean
        let refused: Map<string, Error>
        slot.asked = new Set(waiters.map((waiter) => sandboxIdentity(waiter.sandboxId)))
        slot.riders = new Set()
        const budgets = waiters.flatMap((waiter) => (waiter.deadlineAtMs === undefined ? [] : [Math.max(1, waiter.deadlineAtMs - sent.at)]))
        slot.holdMs = slot.query === undefined ? 0 : Math.min(BATCH_HOLD_MS, ...budgets)
        slot.sentAt = undefined
        slot.inFlight = true
        const abort = new AbortController()
        slot.abort = abort
        try {
          const request = this.batchRead(slot, waiters, abort.signal, () => {
            sent.at = Date.now()
            slot.sentAt = sent.at
            started = sent.at
            for (const waiter of waiters) waiter.lastReadAt = sent.at
          })
          const answer = await this.raceJoin(slot, request, () => sent.at, spread)
          if (answer === REISSUE) {
            // A waiter joined: re-issue at once with it.
            request.catch(() => undefined)
            abort.abort()
            slot.sentAt = undefined
            slot.inFlight = false
            slot.abort = undefined
            reissue = true
            continue
          }
          ;({ found, partial, refused } = answer)
        } catch (error) {
          slot.sentAt = undefined
          slot.inFlight = false
          slot.abort = undefined
          if (abort.signal.aborted) continue
          // Only the waiters still read by this batch take its outcome: one the
          // socket took back meanwhile waits on.
          const members = answeredWaiters(slot, waiters)
          if (!(error instanceof DaytonaError)) {
            // Not an SDK error: every waiter of the batch gets it rather than
            // waiting out its budget.
            for (const waiter of members) this.failWaiter(waiter, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
            continue
          }
          const failure: DaytonaError = error
          // A fenced wait reads its sandbox plainly instead of a failed batch-wait.
          if (!slot.plain) {
            for (const waiter of members) if (waiter.predicate.wake !== undefined) this.readPlainly(waiter, failure)
          }
          // Annotated, so the check does not narrow `failure` in the branch after it.
          // Every 429 from batch-wait is transient (contract fallback.rule;
          // the route never answers LIMIT_EXCEEDED); a plain read's
          // LIMIT_EXCEEDED is a refusal, as for any read.
          const retryable: boolean = (!slot.plain && error.statusCode === 429) || isRetryableReadError(failure)
          if (retryable) {
            for (const waiter of members) {
              if (waiter.slot !== slot) continue
              waiter.lastError = failure
              // The final check's one read is not retried.
              if (waiter.readOnce) this.endReadOnce(waiter)
            }
            const hint = retryAfterMs(error)
            if (hint > 0) retryNotBefore = Date.now() + hint
            if ((error.statusCode === 429 || error.statusCode === 503) && hint > 0) {
              // One pause for every batch; each resumes with its own spread on top.
              this.batchPausedUntil = Math.max(this.batchPausedUntil, Date.now() + hint)
              this.batchPauseMs = hint
            }
            backoffMs = Math.min(Math.max(READ_RETRY_MIN_DELAY_MS, backoffMs * 2), READ_RETRY_MAX_DELAY_MS)
            retryPauseMs = Math.max(hint, backoffMs)
            continue
          }
          // The batch request failed for good (any answer that is not 2xx and
          // not transient): every waiter of it fails with that error at once,
          // the final check's included, never as a not-found (a delete must
          // not report `destroyed`).
          batchRequestFailures.add(failure)
          for (const waiter of members) if (waiter.slot === slot) this.failWaiter(waiter, failure)
          continue
        }
        slot.sentAt = undefined
        slot.inFlight = false
        slot.abort = undefined
        backoffMs = 0
        retryPauseMs = 0
        retryNotBefore = 0
        quietUntil = 0
        let changed = false
        const answeredAt = Date.now()
        for (const waiter of answeredWaiters(slot, waiters)) {
          // An answer that arrives once the budget is spent does not decide
          // the wait: its own timer ends it with the timeout.
          if (waiter.deadlineAtMs !== undefined && answeredAt >= waiter.deadlineAtMs) continue
          const identity = sandboxIdentity(waiter.sandboxId)
          const refusal = refused.get(identity)
          if (refusal !== undefined) {
            // Its own item broke the contract: only this wait fails.
            this.failWaiter(waiter, refusal)
            continue
          }
          const detail = found.get(identity)
          if (!slot.plain && waiter.predicate.wake !== undefined && !itemServesWake(detail)) {
            // An item without the wake fields (or none at all) cannot decide
            // the fence: the wait reads its sandbox plainly.
            this.readPlainly(waiter)
            continue
          }
          if (detail === undefined && partial) {
            // Some endpoints went unread: the id is unknown, read again next
            // round (the final check's one read ends here). A read that was
            // not had: the wait's timeout carries it as its cause.
            waiter.lastError = unreadError(waiter.sandboxId)
            if (waiter.readOnce) this.endReadOnce(waiter)
            continue
          }
          if (detail === undefined) {
            this.failWaiter(waiter, new NotFoundError(`sandbox ${waiter.sandboxId} was not found`, { statusCode: 404, code: 'NOT_FOUND', source: 'SDK' }))
            changed = true
            continue
          }
          const raw = String(detail.status ?? '')
          if (slot.statuses.get(waiter.sandboxId) !== raw) changed = true
          slot.statuses.set(waiter.sandboxId, raw)
          try {
            this.observeRead(waiter, detail, slot.plain)
          } catch (error) {
            // A sandbox the handle cannot take (a field that breaks the
            // contract) fails its own wait, not the batch.
            this.failWaiter(waiter, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
          }
        }
        slot.intervalMs = changed ? this.batchMinIntervalMs : Math.min(slot.intervalMs * 2, this.batchMaxIntervalMs)
        // The read was held past the next round's due time: that round waits
        // its lengthening from this answer, so reads held together (a fleet
        // refused together) are not renewed in step.
        if (started !== undefined && answeredAt >= started + slot.intervalMs * spread) quietUntil = answeredAt + (spread - 1) * slot.intervalMs
        const live = new Set(slot.waiters.map((waiter) => waiter.sandboxId))
        for (const id of [...slot.statuses.keys()]) if (!live.has(id)) slot.statuses.delete(id)
      }
    } catch (error) {
      // An unexpected failure of the loop itself fails its waiters rather
      // than restarting it at once.
      for (const waiter of [...slot.waiters]) this.failWaiter(waiter, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
    } finally {
      slot.inFlight = false
      slot.abort = undefined
      slot.running = false
      // A waiter placed while the loop was ending gets a loop of its own.
      if (slot.waiters.length > 0 && !this.closed) {
        slot.running = true
        void this.runBatch(slot)
      }
    }
  }

  /** Move a fenced wait out of its batch-wait to plain reads of its sandbox (its next read at once). */
  private readPlainly(waiter: Waiter, cause?: DaytonaError): void {
    if (waiter.settled) return
    const readOnce = waiter.readOnce
    this.stopReading(waiter)
    waiter.plainReads = true
    if (cause !== undefined) waiter.lastError = cause
    waiter.readOnce = readOnce
    this.place(waiter, undefined)
  }

  /**
   * Fold the waiters of idle batches of the same transport and query into
   * `slot` before it reads, up to its size, so batches that formed while
   * others were on the wire merge again. A waiter read less than the minimum
   * interval ago stays where it is.
   */
  private absorbSiblings(slot: BatchSlot): void {
    // A plain read takes no other sandbox, and its key is its own sandbox's.
    if (slot.plain) return
    const now = Date.now()
    for (const sibling of [...(this.slots.get(slot.key) ?? [])]) {
      if (sibling === slot || sibling.inFlight) continue
      for (const waiter of [...sibling.waiters]) {
        if (slotCost(slot, waiter) === undefined) continue
        if (waiter.lastReadAt !== undefined && now - waiter.lastReadAt < this.batchMinIntervalMs) continue
        const readOnce = waiter.readOnce
        this.stopReading(waiter)
        slotAdd(slot, waiter)
        waiter.readOnce = readOnce
      }
    }
  }

  /**
   * The sandboxes a batch-wait answers, by identity (`sandboxIdentity`: the API
   * answers with the canonical spelling of an id); whether an id it omits may
   * still exist (the response left some endpoints unread,
   * `X-Daytona-Cells-Failed`, or it carries an item no request named); and the
   * items that broke the contract, by identity.
   */
  private async batchRead(slot: BatchSlot, waiters: readonly Waiter[], signal: AbortSignal, onSend?: () => void): Promise<{ found: Map<string, SandboxDto>; partial: boolean; refused: Map<string, Error> }> {
    let holdMs: number | undefined
    for (const waiter of waiters) {
      if (waiter.deadlineAtMs !== undefined) holdMs = Math.min(holdMs ?? Infinity, Math.max(1, Math.ceil(waiter.deadlineAtMs - Date.now())))
    }
    // One spelling per sandbox, whatever the number of its waits.
    const ids = new Map<string, string>()
    for (const waiter of waiters) {
      const identity = sandboxIdentity(waiter.sandboxId)
      if (!ids.has(identity)) ids.set(identity, slot.ids.get(identity)?.spelling ?? waiter.sandboxId)
    }
    if (slot.plain) return this.plainRequest(slot.reader, [...ids.values()][0]!, slot.query, { holdMs, signal, onSend })
    return this.batchRequest(slot.reader, [...ids.values()], slot.query, { holdMs, signal, onSend })
  }

  /** The request options of a read held for `query` (at most `holdMs`), or unheld (undefined) with `timeoutMs`. */
  private readConfig(
    query: ReadQuery | undefined,
    options: { readonly holdMs?: number; readonly timeoutMs?: number; readonly signal: AbortSignal; readonly onSend?: () => void },
    params: Record<string, string | number>,
  ): { params?: Record<string, string | number>; timeout?: number; signal: AbortSignal; daytona?: { onSend: () => void } } {
    const { signal, onSend } = options
    let holdMs: number | undefined
    if (query !== undefined) {
      const [key, wire] = query
      params[key] = wire
      holdMs = Math.min(BATCH_HOLD_MS, options.holdMs ?? BATCH_HOLD_MS)
      params['timeout_ms'] = holdMs
    }
    // `daytona.onSend` is called by the SDK's adapter as the request goes out.
    const config: { params?: Record<string, string | number>; timeout?: number; signal: AbortSignal; daytona?: { onSend: () => void } } = { signal }
    if (Object.keys(params).length > 0) config.params = params
    if (onSend !== undefined) config.daytona = { onSend }
    if (holdMs !== undefined) config.timeout = holdMs + BATCH_READ_SLACK_MS
    else if (options.timeoutMs !== undefined) config.timeout = options.timeoutMs
    return config
  }

  /** One plain `GET /sandboxes/{id}` of `id`, answered as `batchRequest` answers: a 404 is a missing sandbox. */
  private async plainRequest(
    reader: AxiosInstance,
    id: string,
    query: ReadQuery | undefined,
    options: { readonly holdMs?: number; readonly timeoutMs?: number; readonly signal: AbortSignal; readonly onSend?: () => void },
  ): Promise<{ found: Map<string, SandboxDto>; partial: boolean; refused: Map<string, Error> }> {
    const found = new Map<string, SandboxDto>()
    const refused = new Map<string, Error>()
    let item: SandboxDto
    try {
      item = (await reader.get<SandboxDto>(`/sandboxes/${strictUriEncode(id)}`, this.readConfig(query, options, {}))).data
    } catch (error) {
      if (error instanceof NotFoundError) return { found, partial: false, refused }
      throw error
    }
    const identity = sandboxIdentity(id)
    try {
      // The whole sandbox, as a handle takes it.
      assertSandboxResponse(item)
      metadataFromSandbox(item)
      found.set(identity, item)
    } catch (error) {
      refused.set(identity, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
    }
    return { found, partial: false, refused }
  }

  /** One `GET /sandboxes/batch-wait` of `ids`: held for `query` (at most `holdMs`), or unheld (undefined) with `timeoutMs`. Returns what `batchRead` does. */
  private async batchRequest(
    reader: AxiosInstance,
    ids: readonly string[],
    query: ReadQuery | undefined,
    options: { readonly holdMs?: number; readonly timeoutMs?: number; readonly signal: AbortSignal; readonly onSend?: () => void },
  ): Promise<{ found: Map<string, SandboxDto>; partial: boolean; refused: Map<string, Error> }> {
    const config = this.readConfig(query, options, { ids: ids.join(',') })
    let response: { data: unknown; headers: unknown }
    try {
      response = await reader.get<unknown>('/sandboxes/batch-wait', config)
    } catch (error) {
      // The request itself answered 404: the API (or a proxy in front of it)
      // serves no batched reads. That is a failed read of every sandbox in the
      // batch, never a missing sandbox.
      if (error instanceof NotFoundError) throw batchRouteMissing(error)
      throw error
    }
    const body = response.data
    const items = body !== null && typeof body === 'object' ? (body as { sandboxes?: unknown }).sandboxes : undefined
    if (!Array.isArray(items)) throw new BadRequestError('malformed response: sandboxes must be a list', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    const requested = new Set(ids.map(sandboxIdentity))
    // A requested id the SDK cannot decode may be a spelling of a sandbox the
    // API can: then any item no request named may be its answer.
    const undecoded = ids.some((id) => decodedIdentity(id) === undefined)
    const found = new Map<string, SandboxDto>()
    const refused = new Map<string, Error>()
    let partial = headerValue(response.headers, CELLS_FAILED_HEADER) !== ''
    for (const item of items) {
      const itemId = item !== null && typeof item === 'object' ? (item as { id?: unknown }).id : undefined
      if (typeof itemId !== 'string' || itemId === '') {
        // No wait can tell it answers it: it is skipped, and an id the answer
        // omits may be the one it was, so none is concluded missing this round.
        partial = true
        continue
      }
      const identity = sandboxIdentity(itemId)
      // An item no request named, in a spelling that names no sandbox
      // identity, or beside a requested id the SDK cannot decode: an id the
      // answer omits may be its other spelling, so none is concluded missing
      // this round, whether or not the item itself is well formed. (When
      // every requested id and the item decode, the item is another sandbox
      // and answers none of these waits.)
      if (!requested.has(identity) && (undecoded || decodedIdentity(itemId) === undefined)) partial = true
      try {
        // The whole sandbox, as a handle takes it: a field that breaks the
        // contract refuses the item before any wait shares it.
        assertSandboxResponse(item)
        metadataFromSandbox(item)
      } catch (error) {
        refused.set(identity, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
        continue
      }
      found.set(identity, item)
    }
    return { found, partial, refused }
  }

  private observeRead(waiter: Waiter, detail: SandboxDto, fullRead = false): void {
    const raw = String(detail.status ?? '')
    const reason = typeof detail.error === 'string' && detail.error !== '' ? detail.error : undefined
    const outcome: WaitOutcome = withReason(fullRead ? { state: sandboxState(raw), rawState: raw, detail, fullRead } : { state: sandboxState(raw), rawState: raw, detail }, reason)
    if (!staleForWake(waiter.predicate, outcome)) {
      waiter.lastRaw = raw
      waiter.observe?.(outcome)
    }
    const verdict = evaluate(waiter.predicate, outcome)
    if (verdict !== 'keep') {
      this.settle(waiter, outcome, verdict)
      return
    }
    waiter.confirmSince = undefined
    if (waiter.readOnce) {
      this.endReadOnce(waiter)
      return
    }
    let query = waiter.readQuery()
    // The server would answer a read held for this query at once while the
    // sandbox stays like this: the id moves to the unheld reads, so one
    // sandbox does not turn its held batch into polling. A fenced wake's
    // reads are unheld throughout (`place`).
    if (answeredAtOnce(query, raw) || waiter.predicate.wake !== undefined) query = undefined
    const slot = waiter.slot
    if (slot !== undefined && JSON.stringify(slot.query ?? null) !== JSON.stringify(query ?? null)) {
      // A held read follows what the waiter last saw (`wait_exact` once a
      // stop was seen `stopping`).
      this.stopReading(waiter)
      this.place(waiter, query)
    }
  }

  /** End the final check's one read once it is answered: the wait goes on with batched reads if no socket can decide now, else on the socket. */
  private endReadOnce(waiter: Waiter): void {
    this.stopReading(waiter)
    if (this.findSocketForSandbox(waiter.sandboxId)?.reading === true) this.readWaiter(waiter)
  }

  private startSocketReads(sock: SocketState): void {
    sock.reading = true
    for (const sid of [...sock.subscriptions]) {
      for (const waiter of [...(this.waiters.get(sid) ?? [])]) this.readWaiter(waiter)
    }
  }

  private stopSocketReads(sock: SocketState): void {
    if (!sock.reading || sock.permanentFallback) return
    sock.reading = false
    for (const sid of [...sock.subscriptions]) {
      for (const waiter of this.waiters.get(sid) ?? []) {
        if (!waiter.readOnce) this.stopReading(waiter)
      }
    }
  }

  // ------------------------------------------------------------------
  // Socket loop (one floating Promise per socket key)
  // ------------------------------------------------------------------

  private async socketLoop(sock: SocketState): Promise<void> {
    while (!this.closed) {
      if (!this.hasAnyWaiterFor(sock)) {
        if (this.sockets.get(sock.key) !== sock) break
        await new Promise<void>((resolve) => {
          sock.wake = resolve
        })
        sock.wake = undefined
        sock.reconnectAttempt = 0
        continue
      }
      try {
        await this.connectAndRun(sock)
        sock.reconnectAttempt = 0
        sock.credentialRefusals = 0
      } catch (err) {
        if (this.closed) break
        if (err instanceof AuthErrorInternal) {
          this.failSocketWaiters(sock, err.cause)
          break
        }
        if (err instanceof PermanentFallbackError) {
          // This base URL serves no socket: its waiters are read in batches
          // for as long as they wait.
          sock.permanentFallback = true
          this.startSocketReads(sock)
          break
        }
        if (err instanceof MintRefusedError) {
          // A 429 from the mint or the upgrade: not a failed connect. The
          // wait is the larger of the retry hint lengthened by 0-20% and a
          // full-jitter back-off draw; the count resets only when a socket
          // opens. The waiters are read in batches meanwhile when the next
          // mint is more than the batch minimum interval away
          // (pauseBeforeConnect).
          const pause = mintRefusedPauseMs(err.retryAfterMs, sock.mintRefusals)
          sock.mintRefusals++
          await this.pauseBeforeConnect(sock, pause)
          continue
        }
        if (err instanceof ReconnectError && err.credentialRefused) {
          if (sock.credentialRefusals >= MAX_CREDENTIAL_REFUSALS) {
            this.failSocketWaiters(
              sock,
              new AuthenticationError(
                'the credential was refused by the events socket; mint a new one and retry',
                { statusCode: 401, code: 'UNAUTHORIZED', source: 'SDK' },
              ),
            )
            break
          }
          await this.pauseBeforeConnect(sock, backoffMs(sock.credentialRefusals - 1))
          continue
        }
        sock.credentialRefusals = 0
        sock.consecutiveFailures++
        // The server's retry hint is a floor: only the backoff itself is
        // capped.
        const hintMs = err instanceof DaytonaError ? retryAfterMs(err) : 0
        if (sock.consecutiveFailures >= TRANSIENT_FAILURE_THRESHOLD) {
          // The waiters are read in batches until the socket opens again,
          // tried after the fallback window (jittered, never sooner), or
          // after the server's retry hint when that is longer.
          this.startSocketReads(sock)
          await this.sleepFor(sock, Math.max(fallbackRetryPauseMs(), hintMs))
          sock.consecutiveFailures = 0
          continue
        }
        const pauseMs = backoffMs(sock.reconnectAttempt)
        sock.reconnectAttempt++
        await this.pauseBeforeConnect(sock, Math.max(pauseMs, hintMs))
      }
    }
    sock.ws = undefined
    sock.loopRunning = false
  }

  /**
   * Wait `pauseMs` before the next connect. When that is more than the batch
   * minimum interval away (a retry hint, a refused mint, the reconnect
   * back-off), the socket's waiters are read in batches meanwhile: no wait
   * sits idle while the next connect is far away. The first frame on the next
   * socket stops those reads.
   */
  private async pauseBeforeConnect(sock: SocketState, pauseMs: number): Promise<void> {
    if (pauseMs > this.batchMinIntervalMs) this.startSocketReads(sock)
    await this.sleepFor(sock, pauseMs)
  }

  /**
   * Sleep `ms` in timer-sized steps until the clock reads the end: a pause
   * longer than the longest timer (a retry hint of weeks) is kept whole, as
   * Python and Go keep it, never cut to one timer. The socket's `wake` ends a
   * step early, its timer cleared: closing the hub ends the sleep at once,
   * and any other wake (a new waiter) re-arms it for what is left of the same
   * end.
   */
  private async sleepFor(sock: SocketState, ms: number): Promise<void> {
    if (Number.isNaN(ms)) return
    const until = Date.now() + ms
    for (let left = ms; left > 0 && !this.closed; left = until - Date.now()) {
      await new Promise<void>((resolve) => {
        const timer = setTimeout(() => {
          sock.wake = undefined
          resolve()
        }, Math.min(Math.ceil(left), MAX_TIMER_DELAY_MS))
        unrefTimer(timer)
        sock.wake = () => {
          sock.wake = undefined
          clearTimeout(timer)
          resolve()
        }
      })
    }
  }

  private async connectAndRun(sock: SocketState): Promise<void> {
    const ticket = await this.mintTicket(sock)
    if (this.closed) return
    const url = toWsUrl(this.apiUrl, sock.region)
    const protocols = [SUBPROTOCOL, `${TICKET_PROTOCOL_PREFIX}${ticket}`]

    const ws = await this.wsFactory(url, protocols)
    if (this.closed) {
      ws.onerror = (): void => {}
      try {
        const terminate = (ws as unknown as { terminate?: () => void }).terminate
        if (typeof terminate === 'function') terminate.call(ws)
        else ws.close()
      } catch {}
      return
    }
    sock.clientClosing = false
    sock.ws = ws
    this.clearPendingSubscribeFlush(sock)
    sock.pingSentAt = undefined
    sock.lastFrameAt = Date.now()
    this.clearClientPing(sock)
    clearCloseGraceTimer(sock)
    // Every waiter may have left while the ticket was minted; the new socket
    // must not then hold the process open.
    if (!this.hasAnyWaiterFor(sock)) setLoopHold(ws, false)

    // Wait for the socket to open (or fail)
    await new Promise<void>((resolve, reject) => {
      const timeout = setTimeout(() => {
        ws.onopen = null
        ws.onclose = null
        // Keep an error listener: closing a still-connecting `ws` socket
        // emits 'error' later, and an EventEmitter with none throws it as an
        // uncaught exception (a black-holed upgrade would crash the process).
        ws.onerror = (): void => {}
        try {
          const terminate = (ws as unknown as { terminate?: () => void }).terminate
          if (typeof terminate === 'function') terminate.call(ws)
          else ws.close()
        } catch {
          // Already torn down; the timeout is still the failure to report.
        }
        reject(new ReconnectError('WebSocket open timed out'))
      }, this.openTimeoutMs)
      unrefTimer(timeout)
      const onOpen = (): void => {
        clearTimeout(timeout)
        ws.onopen = null
        ws.onerror = (): void => {}
        ws.onclose = null
        resolve()
      }
      // An upgrade the server refused with 429 (its socket cap, claimed at
      // the upgrade) is handled as a refused mint.
      const refused = (): MintRefusedError | undefined => {
        const hint = upgradeRefusals.get(ws)
        return hint === undefined ? undefined : new MintRefusedError(hint)
      }
      const onError = (ev: Event): void => {
        clearTimeout(timeout)
        ws.onopen = null
        ws.onerror = (): void => {}
        ws.onclose = null
        reject(refused() ?? new Error(`WebSocket open failed: ${String(ev)}`))
      }
      const onClose = (ev: CloseEvent): void => {
        clearTimeout(timeout)
        ws.onopen = null
        ws.onerror = (): void => {}
        ws.onclose = null
        reject(refused() ?? new Error(`WebSocket closed before open: code ${ev.code}`))
      }
      if (ws.readyState === WS_OPEN) {
        clearTimeout(timeout)
        resolve()
        return
      }
      if (ws.readyState === WS_CLOSED || ws.readyState === WS_CLOSING) {
        clearTimeout(timeout)
        reject(new Error('WebSocket already closed'))
        return
      }
      ws.onopen = onOpen
      ws.onerror = onError
      ws.onclose = onClose
    })

    if (this.sockets.get(sock.key) !== sock) {
      sock.ws = undefined
      try {
        ws.close(1000, 'orphaned')
      } catch {}
      return
    }
    // The refused-mint back-off resets only when a socket opens.
    sock.mintRefusals = 0

    // The subscribe budget is per socket: a new one starts with the full
    // burst, and with no send of the old socket queued ahead of its own.
    sock.subscribeTokens = SUBSCRIBE_BURST
    sock.subscribeTokensAt = Date.now()
    sock.sendChain = Promise.resolve()
    // Waits read in batches keep reading until the socket proves itself with
    // its first frame (noteSocketFrame).
    // The failure count is reset by the first frame (`runWs`), not by the
    // open: a server that answers 101 and then says nothing must still reach
    // the fallback threshold.
    this.startReconcileTimer(sock)
    this.armStaleSweep(sock)

    try {
      // The frame handlers are installed before the resubscribe, which waits
      // for the subscribe budget: answers to its first frames are handled
      // as they arrive, never dropped for want of a handler.
      const running = this.runWs(sock, ws)
      void this.resubscribeAll(sock).catch(() => undefined)
      this.scheduleClientPing(sock)
      await running
    } finally {
      clearReconcileTimer(sock)
      clearStaleTimer(sock)
      clearCloseGraceTimer(sock)
      this.invalidateSocketCache(sock)
      sock.ws = undefined
      this.clearPendingSubscribeFlush(sock)
      // A final check whose re-subscribe is still unsent past its window
      // reads now: no answer can come on a closed connection.
      this.notifySubscribes()
      try {
        ws.close()
      } catch {
        // ignore
      }
    }
  }

  private invalidateSocketCache(sock: SocketState): void {
    // A closed socket answers none of its subscribes.
    sock.sentAt.clear()
    sock.lastSent.clear()
    sock.answeredAt.clear()
    // The LIMIT refusals stay (limitedAt): a final check that has not handled
    // one yet still reads at once. So do the confirmations: a report the new
    // connection repeats is the same report (its read, its refutation and its
    // back-off hold); one it changes drops them per id.
    for (const sid of sock.subscriptions) {
      sock.states.delete(sid)
      sock.rawStates.delete(sid)
      sock.reasons.delete(sid)
      sock.wakes.delete(sid)
    }
  }

  // ------------------------------------------------------------------
  // Ticket minting
  // ------------------------------------------------------------------

  private async mintTicket(sock: SocketState): Promise<string> {
    let segment: string
    try {
      segment = eventsRegionSegment(sock.region)
    } catch {
      // No events route can carry this region: its waiters are read in
      // batches, as for a region the API serves no socket for.
      throw new PermanentFallbackError()
    }
    try {
      const resp = await this.api.post<{ ticket?: unknown }>(`/events/${segment}/ticket`)
      const data = resp.data
      if (!data || typeof data !== 'object') throw new Error('ticket response is not JSON object')
      const ticket = String((data as Record<string, unknown>)['ticket'] ?? '')
      if (!ticket) throw new Error('ticket response missing ticket field')
      return ticket
    } catch (err) {
      // Already-translated DaytonaErrors from the axios interceptor
      if (err instanceof NotFoundError || (err instanceof Error && (err as { statusCode?: number }).statusCode === 404)) {
        throw new PermanentFallbackError()
      }
      // This endpoint serves no socket for the region, for good.
      if (err instanceof DaytonaError && err.statusCode === 501 && err.code === 'WORKLOAD_PLANE_ELSEWHERE') throw new PermanentFallbackError()
      if (err instanceof AuthenticationError) throw new AuthErrorInternal(err)
      if (err instanceof ForbiddenError) throw new AuthErrorInternal(err)
      if (err instanceof DaytonaError && err.statusCode === 429) throw new MintRefusedError(retryAfterMs(err))
      throw err
    }
  }

  // ------------------------------------------------------------------
  // WebSocket frame loop
  // ------------------------------------------------------------------

  private runWs(sock: SocketState, ws: WebSocket): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      let settled = false

      // No frame of any kind within the pong deadline of the liveness ping:
      // the socket is dead. Its waiters stay registered and the next socket
      // resubscribes them.
      sock.declareDead = (): void => {
        // Detach first: closing fires `onclose`, which would otherwise settle
        // this as a clean client close — no failure counted, and an immediate
        // reconnect in a tight loop against a silent server.
        cleanup()
        try {
          this.closeSocket(sock)
        } catch {
          // Already closing; the timeout is the failure to report.
        }
        // terminate() releases the ws package's ref'd 30 s closeTimeout so
        // the process can exit promptly after a liveness timeout.
        try {
          const terminate = (ws as unknown as { terminate?: () => void }).terminate
          if (typeof terminate === 'function') terminate.call(ws)
        } catch { /* already torn down */ }
        reject(new ReconnectError('WebSocket liveness timeout'))
      }

      const cleanup = (): void => {
        if (settled) return
        settled = true
        sock.declareDead = undefined
        ws.onmessage = null
        // Never leave a `ws` socket without an error listener: a transport
        // error during the close that follows would otherwise be thrown as
        // an uncaught EventEmitter error and crash the process.
        ws.onerror = (): void => {}
        ws.onclose = null
      }

      ws.onmessage = (event: MessageEvent): void => {
        this.noteSocketFrame(sock)
        const raw = event.data
        if (typeof raw !== 'string') return
        // No real frame is anywhere near this (the largest is a snapshot
        // carrying an error string); one past it is a broken or hostile
        // server, and parsing it would only cost memory. Same ceiling as the
        // Python hub's `max_size`.
        // `length` counts UTF-16 units; a unit is at most 3 UTF-8 bytes, so
        // only a frame that might be over the byte cap pays for encoding.
        if (
          raw.length > MAX_SERVER_FRAME_BYTES ||
          (raw.length * 3 > MAX_SERVER_FRAME_BYTES &&
            new TextEncoder().encode(raw).byteLength > MAX_SERVER_FRAME_BYTES)
        ) {
          try {
            ws.close(1009, 'message too big')
          } catch {
            // already closing
          }
          return
        }
        let frame: Record<string, unknown>
        try {
          frame = JSON.parse(raw) as Record<string, unknown>
        } catch {
          return
        }
        // A frame nested deeper than every JSON body may be is skipped like
        // an undecodable one (`JSON_MAX_DEPTH`, as in Python).
        if (nestedDeeperThan(frame)) return
        if (typeof frame !== 'object' || frame === null || Array.isArray(frame)) return

        const ftype = frame['type']

        if (ftype === 'ping') {
          try {
            ws.send(JSON.stringify({ type: 'pong' }))
          } catch {
            // ignore send errors
          }
          return
        }

        if (ftype === 'pong') return

        if (ftype === 'snapshot' || ftype === 'event') {
          const sid = frame['id']
          if (typeof sid !== 'string') return
          const wireState = String(frame['status'] ?? '')
          const version = frame['version']
          if (typeof version !== 'number') return

          this.rememberKnown(sid)
          const answered = ftype === 'snapshot' ? this.answeredSubscribe(sock, sid) : undefined

          const pendingVersion = sock.snapshotPending.get(sid)
          // While a snapshot is pending, an event older than the state held
          // is dropped, and so is one at its version that repeats it or that
          // follows a reconnect (no state held: the snapshot decides). One at
          // its version with another status corrects it (version_rule).
          if (ftype === 'event' && pendingVersion !== undefined) {
            const heldRaw = sock.rawStates.get(sid)
            if (version < pendingVersion || (version === pendingVersion && (heldRaw === undefined || heldRaw === wireState))) return
          }
          if (ftype === 'snapshot' || pendingVersion !== undefined) sock.snapshotPending.delete(sid)

          const held = sock.versions.get(sid) ?? -1
          if (version < held) {
            const heldState = sock.states.get(sid)
            if (answered !== undefined && sock.subscriptions.has(sid) && heldState !== undefined) {
              // An older snapshot still answers the subscribe: the newer
              // state the socket holds is current.
              this.dispatchState(sock, sid, withWakeFields(withReason({ state: heldState, rawState: sock.rawStates.get(sid) ?? '' }, sock.reasons.get(sid)), sock.wakes.get(sid)), answered, held, true)
            }
            return
          }
          // A frame for an id this socket no longer holds (unsubscribed, or
          // moved to another socket after a stale destination mapping) must not resolve
          // the id's waiters: they now listen elsewhere.
          if (!sock.subscriptions.has(sid)) return
          sock.versions.set(sid, version)
          sock.heardAt.set(sid, Date.now())

          const decoded = sandboxState(wireState)
          sock.states.set(sid, decoded)
          sock.rawStates.set(sid, wireState)
          const reason = typeof frame['error'] === 'string' && frame['error'] !== '' ? frame['error'] : undefined
          if (reason === undefined) sock.reasons.delete(sid)
          else sock.reasons.set(sid, reason)
          const wake = frameWakeFields(frame)
          if (wake === undefined) sock.wakes.delete(sid)
          else sock.wakes.set(sid, wake)
          this.dispatchState(sock, sid, withWakeFields(withReason({ state: decoded, rawState: wireState }, reason), wake), answered, version)
          return
        }

        if (ftype === 'error') {
          const sid = frame['id']
          const code = frame['code']
          if (code === 'LIMIT' && sid === null) {
            this.finalCheckRefused(sock, [...sock.subscriptions])
            this.retrySocketLevelLimit(sock)
            return
          }
          if (typeof sid !== 'string') return
          // Only NOT_FOUND is ordered with the snapshots it stands in for; a
          // per-id LIMIT or MALFORMED travels apart from them
          // (answeredSubscribe). A LIMIT means one subscribe of the id gets
          // no answer: drop the newest send (refusedSubscribe).
          if (code === 'NOT_FOUND') this.answeredSubscribe(sock, sid)
          else if (code === 'LIMIT') refusedSubscribe(sock, sid)
          if (!sock.subscriptions.has(sid)) return
          const wasKnown = Boolean(frame['was_known'])
          if (code === 'NOT_FOUND') {
            this.dispatchNotFound(sock, sid, wasKnown)
          } else if (code === 'LIMIT') {
            // The server refused this id and will send no snapshot for it;
            // waiting for one is waiting forever. Retry it after a pause,
            // which is what the frame means; a final check waiting for its
            // answer reads at once.
            this.finalCheckRefused(sock, [sid])
            this.retryRefused(sock, sid)
          } else if (code === 'MALFORMED') {
            // The id itself does not parse: retrying cannot help.
            this.failWaiters(
              sid,
              new BadRequestError(
                `the server rejected sandbox id '${sid}' as malformed`,
                { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' },
              ),
            )
            this.releaseSubscription(sock, sid)
          }
        }
      }

      ws.onerror = (): void => {
        cleanup()
        clearCloseGraceTimer(sock)
        reject(new ReconnectError('WebSocket transport error'))
      }

      ws.onclose = (event: CloseEvent): void => {
        cleanup()
        clearCloseGraceTimer(sock)
        if (sock.clientClosing) {
          sock.clientClosing = false
          sock.credentialRefusals = 0
          resolve()
          return
        }
        if (event.code === CLOSE_UNAUTHORIZED) {
          sock.credentialRefusals += 1
          reject(new ReconnectError(`WebSocket closed: code ${event.code}`, { credentialRefused: true }))
          return
        }
        sock.credentialRefusals = 0
        reject(new ReconnectError(`WebSocket closed: code ${event.code}`))
      }

      // Handle already-closed socket
      if (ws.readyState === WS_CLOSED || ws.readyState === WS_CLOSING) {
        cleanup()
        clearCloseGraceTimer(sock)
        if (sock.clientClosing) {
          sock.clientClosing = false
          resolve()
        } else {
          reject(new ReconnectError('WebSocket already closed'))
        }
      }
    })
  }

  // ------------------------------------------------------------------
  // Frame dispatch helpers
  // ------------------------------------------------------------------

  /**
   * When the subscribe a snapshot (or a per-id `NOT_FOUND`) answers went out.
   *
   * Per the contract's `subscribe` semantics, one socket sends an id's
   * snapshots in the order of its subscribes, and may drop a queued snapshot
   * that a newer subscribe of the same id superseded. So each snapshot answers
   * a subscribe at least as recent as the oldest one outstanding, and pairing
   * it with the oldest is conservative: a snapshot is never taken as fresher
   * than it is; at worst a confirmation waits for the next one. ("Arrival
   * order is unspecified" in the contract is about snapshots versus live
   * events, which versions order.) The queue is per socket and cleared when
   * the socket closes. Only `NOT_FOUND` among the errors is ordered with the
   * snapshots, so only it pops the oldest. A per-id `LIMIT` travels apart
   * from the snapshot answers and carries no order (the server can write
   * subscribe #2's `LIMIT` before subscribe #1's queued snapshot), so it is
   * no answer to pop the oldest; it drops the newest send instead
   * (`refusedSubscribe`). A retried subscribe appends its own send time.
   */
  private answeredSubscribe(sock: SocketState, sandboxId: string): number | undefined {
    const sent = sock.sentAt.get(sandboxId)
    if (sent === undefined || sent.length === 0) return undefined
    const answered = sent.shift()
    if (sent.length === 0) sock.sentAt.delete(sandboxId)
    if (answered !== undefined) sock.answeredAt.set(sandboxId, Math.max(answered, sock.answeredAt.get(sandboxId) ?? answered))
    return answered
  }

  /**
   * Resolve or reject waiters on a frame. A target state decides. A terminal
   * state that is not a waiter's target, `destroyed` included, is provisional
   * until the platform commits it: one read of the sandbox (batched with
   * others due within the collection window, a plain read when alone),
   * shared by every wait on the id, decides (`reportTerminal`); a frame repeating a
   * report a read refuted decides nothing. With `confirmHeld`, a held target
   * is confirmed first: the id is re-subscribed and the snapshot that answers
   * that subscribe decides. `answered` is when the subscribe a snapshot
   * answers went out (undefined for an event); `replay` re-evaluates the
   * state the socket holds for an older snapshot that answered a subscribe.
   */
  private dispatchState(sock: SocketState, sandboxId: string, frameOutcome: WaitOutcome, answered: number | undefined, version: number, replay = false): void {
    const list = this.waiters.get(sandboxId)
    if (!list) return
    // The frame's version travels with what a wait observes or settles on:
    // a handle keeps the fields of a newer wake it accepted.
    const outcome: WaitOutcome = { ...frameOutcome, version }
    const identity = sandboxIdentity(sandboxId)
    if (sock.refuted.get(identity) === reportKey(outcome.rawState, version)) {
      // The report a read refuted, repeated (a stale sweep, a final check, a
      // reconnect, another spelling of the sandbox): it decides nothing; its
      // re-reads go on.
      sock.repeatedAt.set(identity, this.stamp())
      if (!replay) this.judgeRefutedRepeat(sock, sandboxId, outcome.rawState, version)
      return
    }
    sock.repeatedAt.delete(identity)
    const current = sock.confirms.get(identity)
    if (current !== undefined && current.key !== reportKey(outcome.rawState, version) && version >= current.version) {
      // The report changed (another status, a higher version): its
      // confirming reads stop. A new terminal report starts its own. Versions
      // are kept per spelling, so an older frame under another spelling of
      // the sandbox changes nothing.
      this.dropConfirm(sock, sandboxId)
    }
    let report = false
    for (const w of [...list]) {
      const stale = staleForWake(w.predicate, outcome, version)
      if (!replay && !stale) {
        w.lastRaw = outcome.rawState || w.lastRaw
        w.observe?.(outcome)
      }
      const verdict = evaluate(w.predicate, outcome, version)
      if (!stale && w.confirmSince !== undefined && answered !== undefined && answered >= w.confirmSince) {
        // The snapshot of a subscribe sent since the confirmation began; one
        // older than the wake fence settles nothing, so it confirms nothing.
        w.confirmSince = undefined
        if (replay && verdict !== 'keep') w.observe?.(outcome)
        if (verdict === 'reject') report = true
        else this.settle(w, outcome, verdict)
      } else if (replay) {
        continue
      } else if (w.confirmHeld && w.confirmSince !== undefined && answered !== undefined && answered < w.confirmSince) {
        // A snapshot as of before this wait: it confirms nothing.
        continue
      } else if (verdict === 'resolve') {
        // A target decides at once, also while a report is being confirmed.
        this.settle(w, outcome, verdict)
      } else if (verdict === 'reject') {
        report = true
      }
    }
    if (report) this.reportTerminal(sock, sandboxId, outcome, version)
  }

  // ------------------------------------------------------------------
  // Confirming reads (client_rules.confirm)
  // ------------------------------------------------------------------

  /**
   * Confirm a terminal report (a frame's, or a state the hub held) with one
   * read of the sandbox (batched with others due within the collection
   * window, a plain read when alone), shared by every wait on the id. A
   * report a read already refuted decides nothing; one being read now waits
   * for that read.
   */
  /** Whether `(rawState, version)` repeats the sandbox's report a read refuted on `sock`; if it does, a wait that has not judged the latest read yet judges it now (no new read). */
  private judgeRefutedRepeat(sock: SocketState, sandboxId: string, rawState: string, version: number): boolean {
    const identity = sandboxIdentity(sandboxId)
    if (sock.refuted.get(identity) !== reportKey(rawState, version)) return false
    const current = sock.confirms.get(identity)
    if (current !== undefined && (current.read !== undefined || current.failed !== undefined)) {
      if (!current.ids.includes(sandboxId)) current.ids.push(sandboxId)
      if (current.read !== undefined) this.applyRead(current, this.unjudged(current))
      else this.applyFailure(current, this.unjudged(current))
      this.readForFenced(sock, sandboxId, current)
      // A wait the refuted report would end or fail depends on its re-reads
      // (a commit sends no new frame): they go on (on the back-off) if they
      // had stopped.
      if (current.done && !current.cancelled && this.concernsAWait(current)) this.runConfirmReads(sock, sandboxId, current)
    }
    return true
  }

  private reportTerminal(sock: SocketState, sandboxId: string, report: WaitOutcome, version: number): void {
    const key = reportKey(report.rawState, version)
    const identity = sandboxIdentity(sandboxId)
    const current = sock.confirms.get(identity)
    if (current !== undefined && current.key === key) {
      // Another spelling of the sandbox shares the reads of its report.
      if (!current.ids.includes(sandboxId)) current.ids.push(sandboxId)
      if (current.failed !== undefined) {
        // The latest read failed: that failed read is the outcome for the
        // waits since, too.
        this.applyFailure(current, this.unjudged(current))
        this.readForFenced(sock, sandboxId, current)
        return
      }
      if (current.read !== undefined) {
        // Already read: that read decides for the waits since, too, each by
        // its own targets (a report it refuted for one wait may resolve
        // another). One it refutes for a wait that came later is refuted
        // from now on, and that wait depends on its re-reads (a commit sends
        // no new frame): they start if none are under way.
        if (this.applyRead(current, this.unjudged(current))) {
          sock.refuted.set(identity, key)
          if (current.done && !current.cancelled) this.runConfirmReads(sock, sandboxId, current)
        }
        this.readForFenced(sock, sandboxId, current)
        return
      }
      if (!current.done) {
        this.cover(current)
        return
      }
      // No read under way and none had (its waits all left, or every client
      // it read through refused it): the report is read again.
    }
    if (sock.refuted.get(identity) === key) return
    // An older report under another spelling than the one being confirmed
    // starts no read and stops none: the newer report stands.
    if (current !== undefined && version < current.version) return
    if (current !== undefined) cancelConfirm(current)
    const confirm: Confirm = { key, version, report, ids: [sandboxId], reads: 0, judged: new Set(), cancelled: false, done: false, factor: batchSpread() }
    sock.confirms.set(identity, confirm)
    this.cover(confirm)
    this.runConfirmReads(sock, sandboxId, confirm)
  }

  /** Run a confirmation's reads (the first, then the back-off re-reads) in the background. */
  private runConfirmReads(sock: SocketState, sandboxId: string, confirm: Confirm, atOnce = false): void {
    confirm.done = false
    void this.confirmReads(sock, sandboxId, confirm, atOnce)
      .catch((error: unknown) => {
        // Never a floating rejection: the report's remaining waits take it.
        const failure = error instanceof Error ? error : new ConnectionError(String(error), { cause: error })
        for (const w of this.confirmWaiters(confirm)) {
          if (evaluate(w.predicate, confirm.report, confirm.version) === 'reject') this.failWaiter(w, failure)
        }
      })
      .finally(() => {
        confirm.done = true
      })
  }

  /** Whether a wait still waiting on `confirm` has the report's state as its target: the report was refuted, and only a re-read can show the platform committed it (a commit of a status the stream already shows sends no frame), so the back-off goes on for it. */
  private awaitsReport(confirm: Confirm): boolean {
    return this.confirmWaiters(confirm).some((w) => evaluate(w.predicate, confirm.report, confirm.version) === 'resolve')
  }

  /** Whether the report is a target or a terminal state of a wait still waiting on `confirm`: only such a wait needs its re-reads. */
  private concernsAWait(confirm: Confirm): boolean {
    return this.confirmWaiters(confirm).some((w) => evaluate(w.predicate, confirm.report, confirm.version) !== 'keep')
  }

  /** Drop every confirmation of a socket, as dropConfirm does one: the reports they were confirming are pending for no wait any more. */
  private dropConfirms(sock: SocketState): void {
    for (const sandboxId of [...sock.confirms.keys()]) this.dropConfirm(sock, sandboxId)
    sock.refuted.clear()
    sock.repeatedAt.clear()
  }

  private dropConfirm(sock: SocketState, sandboxId: string): void {
    const identity = sandboxIdentity(sandboxId)
    const confirm = sock.confirms.get(identity)
    if (confirm !== undefined) cancelConfirm(confirm)
    sock.confirms.delete(identity)
    sock.refuted.delete(identity)
    for (const w of confirm !== undefined ? this.confirmWaiters(confirm) : this.liveWaiters(sandboxId)) w.pendingReport = undefined
  }

  /** Mark the waits a report is pending for: they throw it if their budget runs out before the confirming read decides. */
  private cover(confirm: Confirm): void {
    for (const w of this.confirmWaiters(confirm)) {
      if (evaluate(w.predicate, confirm.report, confirm.version) === 'reject') w.pendingReport = confirm.report
    }
  }

  /** The waits still waiting on a confirmation, every spelling's. */
  private confirmWaiters(confirm: Confirm): Waiter[] {
    return confirm.ids.flatMap((id) => this.liveWaiters(id))
  }

  private liveWaiters(sandboxId: string): Waiter[] {
    return [...(this.waiters.get(sandboxId) ?? [])].filter((w) => !w.settled)
  }

  /**
   * The confirming reads of one report: one at once and, while each read
   * refutes the report and the stream keeps repeating it, more on a back-off
   * (2 s, 4 s, 8 s, 16 s, then every 30 s, each lengthened by a random 0-20%
   * and never shortened, the lengthening drawn once per collection window): the platform may commit the
   * report after a read refuted it, and that commit sends no new frame. They
   * stop when the report changes (`dropConfirm`), a read decides, or the last
   * wait the report concerns leaves.
   */
  private async confirmReads(sock: SocketState, sandboxId: string, confirm: Confirm, atOnce = false): Promise<void> {
    let retryAtOnce = atOnce
    const began = Date.now()
    for (;;) {
      if (confirm.reads > 0 && !retryAtOnce) {
        const base = this.confirmRereadMs[confirm.reads - 1] ?? this.confirmRereadMaxMs
        // Counted from when the last read's answer arrived, not from when
        // this task resumed: ids one request read stay due at the same
        // instant, so the next window gathers them again. Reads restarted
        // after they stopped count from the restart.
        const answeredAt = confirm.answeredAtMs
        const from = answeredAt === undefined ? Date.now() : Math.max(answeredAt, began)
        let early = false
        await new Promise<void>((resolve) => {
          confirm.timer = setTimeout(resolve, Math.max(0, from + base * confirm.factor - Date.now()))
          unrefTimer(confirm.timer)
          confirm.readNow = (): void => {
            early = true
            clearTimeout(confirm.timer)
            resolve()
          }
        })
        confirm.timer = undefined
        confirm.readNow = undefined
        // A read brought forward keeps the back-off where it was.
        if (early) retryAtOnce = true
        if (confirm.cancelled || this.closed || sock.confirms.get(sandboxIdentity(sandboxId)) !== confirm) return
        // Only waits the report is neither a target nor a terminal state of
        // remain: the stream decides them.
        if (!this.concernsAWait(confirm)) return
      }
      const waiters = this.confirmWaiters(confirm)
      if (waiters.length === 0) return
      if (!retryAtOnce) confirm.reads++
      const verdict = await this.confirmRead(sock, sandboxId, confirm, waiters)
      if (verdict === 'done') return
      // 'retry': the read's own client refused it (another wait's reads), or
      // it was no read for a wait that joined after it went out.
      retryAtOnce = verdict === 'retry'
    }
  }

  /** One confirming read: `refuted` when some wait goes on through the report, `retry` when the read's own client refused it and other waits remain (read again through one of theirs), else `done`. */
  private async confirmRead(sock: SocketState, sandboxId: string, confirm: Confirm, waiters: readonly Waiter[]): Promise<'refuted' | 'done' | 'retry'> {
    const reader = waiters[0]?.reader ?? this.api
    let detail: SandboxDto
    let fullRead: boolean
    try {
      ;[detail, fullRead] = await this.confirmFetch(sock, sandboxId, reader, confirm)
    } catch (error) {
      if (confirm.cancelled) return 'done'
      // No read for the waits that joined after the request went out: read
      // again, bounded by their budgets too.
      if (error === CUT_SHORT) return 'retry'
      if (error instanceof AuthenticationError || error instanceof ForbiddenError || error instanceof ClientClosedError) {
        // The read's own client refused it (or is closed): only the waits
        // reading through it fail; the others read through their own.
        for (const w of this.confirmWaiters(confirm)) {
          if ((w.reader ?? this.api) === reader) this.failWaiter(w, error)
        }
        return this.confirmWaiters(confirm).length > 0 ? 'retry' : 'done'
      }
      // The failed read is the outcome for every wait on the id now, those
      // that joined while it was on the wire included, and for a wait that
      // joins later (reportTerminal).
      confirm.read = undefined
      confirm.failed = error
      confirm.failedBatched = confirm.readBatched === true
      confirm.judged = new Set()
      this.applyFailure(confirm, this.unjudged(confirm))
      // A fenced wait a batch-wait could not serve is read at once, plainly.
      if (this.fencedUnread(confirm)) return 'retry'
      // A failed read decides nothing for a wait whose target is the
      // (refuted) report: its re-reads go on.
      return this.awaitsReport(confirm) ? 'refuted' : 'done'
    }
    if (confirm.cancelled) return 'done'
    const raw = String(detail.status ?? '')
    const outcome = withReason({ state: sandboxState(raw), rawState: raw, detail, fullRead }, typeof detail.error === 'string' && detail.error !== '' ? detail.error : undefined)
    confirm.read = outcome
    confirm.failed = undefined
    confirm.judged = new Set()
    const refuted = this.applyRead(confirm, this.confirmWaiters(confirm))
    const identity = sandboxIdentity(sandboxId)
    if (refuted && sock.confirms.get(identity) === confirm) sock.refuted.set(identity, confirm.key)
    // A fenced wait a batch-wait could not serve is read at once, plainly.
    if (this.fencedUnread(confirm)) return 'retry'
    return refuted ? 'refuted' : 'done'
  }

  /**
   * One confirming read of `sandboxId`: the sandbox and whether a plain read gave it. Reads that fall due within one collection window for the ids of one socket, through one transport, go out together as one unheld batch-wait request (a lone id, or one whose latest batch-wait could not serve a wake-fenced wait on it, keeps its plain read), first reads and back-off re-reads alike.
   */
  private confirmFetch(sock: SocketState, sandboxId: string, reader: AxiosInstance, confirm: Confirm): Promise<readonly [SandboxDto, boolean]> {
    let byReader = this.confirmWindows.get(reader)
    if (byReader === undefined) {
      byReader = new Map()
      this.confirmWindows.set(reader, byReader)
    }
    // The key now: a socket rekeyed during the window (rekeySocket) must not
    // leave this window behind in confirmWindows.
    const key = sock.key
    let window = byReader.get(key)
    if (window === undefined) {
      const created: ConfirmWindow = { reader, entries: new Map(), factor: batchSpread() }
      window = created
      byReader.set(key, created)
      created.timer = setTimeout(() => {
        if (byReader.get(key) === created) byReader.delete(key)
        if (byReader.size === 0 && this.confirmWindows.get(reader) === byReader) this.confirmWindows.delete(reader)
        void this.flushConfirmWindow(created)
      }, CONFIRM_WINDOW_MS)
      unrefTimer(created.timer)
    }
    const entries = window.entries
    confirm.factor = window.factor
    return new Promise((resolve, reject) => {
      const entry: ConfirmEntry = {
        resolve,
        // Cut short by its bound: no read for a wait whose budget did not set
        // it (one that joined after the request went out).
        reject: (error) => reject(error instanceof ClientTimeoutError && this.confirmWaiters(confirm).some((w) => (w.deadlineAtMs ?? Infinity) > entry.boundAtMs) ? CUT_SHORT : error),
        boundAtMs: Infinity,
        confirm,
        left: false,
      }
      entries.set(sandboxId, entry)
      confirm.onCancel = (): void => {
        entry.left = true
        entry.onLeave?.()
      }
    })
  }

  /** An abort signal for one request of confirming reads: aborted once every entry riding it has left (its waits no longer wait for it). */
  private confirmRequestSignal(entries: readonly ConfirmEntry[]): AbortSignal {
    const controller = new AbortController()
    const check = (): void => {
      if (entries.every((entry) => entry.left)) controller.abort()
    }
    for (const entry of entries) entry.onLeave = check
    check()
    return controller.signal
  }

  private async flushConfirmWindow(window: ConfirmWindow): Promise<void> {
    const all = [...window.entries.entries()]
    if (this.closed) {
      for (const [, entry] of all) entry.reject(new ClientClosedError())
      return
    }
    // A read whose waits left during the window is not made.
    const entries = all.filter(([, entry]) => !entry.left)
    for (const [, entry] of all) if (entry.left) entry.reject(new ClientClosedError())
    if (entries.length === 0) return
    // Each request is bounded by the latest budget among the waits on its ids
    // when it goes out (those that joined during the window included).
    for (const [, entry] of entries) entry.boundAtMs = this.confirmBound(entry.confirm)
    // One read per sandbox, whatever the number of spellings its waits use:
    // the answer reaches every spelling (by identity).
    const spellings = new Map<string, string[]>()
    for (const [sandboxId] of entries) {
      const identity = sandboxIdentity(sandboxId)
      spellings.set(identity, [...(spellings.get(identity) ?? []), sandboxId])
    }
    const bind = (members: readonly string[]): number => {
      const boundAtMs = Math.max(...members.map((id) => window.entries.get(id)!.boundAtMs))
      for (const id of members) window.entries.get(id)!.boundAtMs = boundAtMs
      return boundAtMs
    }
    const plainRead = async (members: readonly string[]): Promise<void> => {
      const group = members.map((id) => window.entries.get(id)!)
      const signal = this.confirmRequestSignal(group)
      const timeout = boundTimeoutMs(bind(members))
      try {
        const response = await window.reader.get<SandboxDto>(`/sandboxes/${strictUriEncode(members[0]!)}`, timeout === undefined ? { signal } : { timeout, signal })
        // The whole sandbox, as a handle takes it: a field that breaks the
        // contract fails the read before any wait shares it.
        assertSandboxResponse(response.data)
        metadataFromSandbox(response.data)
        answered(group)
        for (const entry of group) entry.resolve([response.data, true])
      } catch (error) {
        answered(group)
        for (const entry of group) entry.reject(error)
      }
    }
    // A sandbox whose latest batch-wait item (or failed batch-wait) could not
    // serve a wake-fenced wait on it is read on its own.
    const fenced = (members: readonly string[]): boolean =>
      members.some((id) => this.fencedUnread(window.entries.get(id)!.confirm))
    const plain = [...spellings.values()].filter(fenced)
    const batched = [...spellings.values()].filter((members) => !fenced(members))
    if (batched.length === 1) plain.push(batched.pop()!)
    for (const [members, isBatched] of [...plain.map((m) => [m, false] as const), ...batched.map((m) => [m, true] as const)]) {
      for (const id of members) window.entries.get(id)!.confirm.readBatched = isBatched
    }
    const chunks: string[][][] = [[]]
    let idBytes = 0
    for (const group of batched) {
      const cost = idCost(group[0]!)
      const chunk = chunks[chunks.length - 1]!
      if (chunk.length >= BATCH_MAX_IDS || (chunk.length > 0 && idBytes + cost > BATCH_MAX_ID_BYTES)) {
        chunks.push([])
        idBytes = 0
      }
      chunks[chunks.length - 1]!.push(group)
      idBytes += cost
    }
    await Promise.all([
      ...plain.map(plainRead),
      ...chunks.filter((chunk) => chunk.length > 0).map((chunk) => {
        const members = chunk.flat()
        return this.confirmBatch(window, chunk.map((group) => group[0]!), members, boundTimeoutMs(bind(members)))
      }),
    ])
  }

  /** The latest budget among the waits on a confirmation (every spelling's) now, an epoch-ms deadline (`Infinity`: one of them has none). */
  private confirmBound(confirm: Confirm): number {
    const waits = this.confirmWaiters(confirm)
    if (waits.some((w) => w.deadlineAtMs === undefined)) return Infinity
    return waits.length === 0 ? Date.now() : Math.max(...waits.map((w) => w.deadlineAtMs!))
  }

  /** One unheld batch-wait of confirming reads. Each id is decided as its plain read would be: its item, or, when the answer omits it, not found (unknown when the answer is partial: a read that could not be had). A failed request is a failed read of each id, never a missing sandbox. */
  private async confirmBatch(window: ConfirmWindow, ids: readonly string[], members: readonly string[], timeoutMs: number | undefined): Promise<void> {
    let answer: { found: Map<string, SandboxDto>; partial: boolean; refused: Map<string, Error> }
    try {
      // Bounded by the latest of the waits' budgets, and aborted once all
      // of them left; the answer decides only the waits still waiting. `ids`
      // carries one spelling per sandbox; `members` are every spelling whose
      // read it answers (by identity).
      const signal = this.confirmRequestSignal(members.map((id) => window.entries.get(id)!))
      answer = await this.batchRequest(window.reader, ids, undefined, { timeoutMs, signal })
    } catch (error) {
      if (error !== null && typeof error === 'object') batchRequestFailures.add(error)
      answered(members.map((id) => window.entries.get(id)))
      for (const id of members) window.entries.get(id)?.reject(error)
      return
    }
    answered(members.map((id) => window.entries.get(id)))
    for (const id of members) {
      const entry = window.entries.get(id)
      if (entry === undefined) continue
      const identity = sandboxIdentity(id)
      const refusal = answer.refused.get(identity)
      const detail = answer.found.get(identity)
      if (refusal !== undefined) entry.reject(refusal)
      else if (detail !== undefined) entry.resolve([detail, false])
      else if (answer.partial) entry.reject(unreadError(id))
      else entry.reject(new NotFoundError(`sandbox ${id} was not found`, { statusCode: 404, code: 'NOT_FOUND', source: 'SDK' }))
    }
  }

  private unjudged(confirm: Confirm): Waiter[] {
    return this.confirmWaiters(confirm).filter((w) => !confirm.judged.has(w))
  }

  /** Whether a fenced wait on `confirm` waits for a plain read: its latest read, answered or failed, was a batch-wait that cannot serve it (`awaitsPlainRead`). */
  private fencedUnread(confirm: Confirm): boolean {
    return this.confirmWaiters(confirm).some((w) => awaitsPlainRead(w, confirm))
  }

  /** Read at once for a fenced wait on a report whose latest read was a batch-wait that cannot serve it (a read under way handles it when it answers). */
  private readForFenced(sock: SocketState, sandboxId: string, confirm: Confirm): void {
    if (confirm.cancelled || !this.fencedUnread(confirm)) return
    if (confirm.readNow !== undefined) confirm.readNow()
    else if (confirm.done) this.runConfirmReads(sock, sandboxId, confirm, true)
  }

  /** Each wait takes the report's failed latest read. */
  private applyFailure(confirm: Confirm, waiters: readonly Waiter[]): void {
    const error = confirm.failed
    const report = confirm.report
    for (const w of waiters) {
      const verdict = evaluate(w.predicate, report, confirm.version)
      if (awaitsPlainRead(w, confirm)) {
        // A batch-wait's failure is no read of its own: it reads plainly
        // (readForFenced); until then the report stays pending for it.
        if (verdict === 'reject') w.pendingReport = report
        continue
      }
      confirm.judged.add(w)
      if (error instanceof BadRequestError && error.source === 'SDK') {
        // A response that breaks the contract is that error for every wait
        // sharing the read, as for any other response.
        this.failWaiter(w, error)
      } else if (error instanceof NotFoundError && !isBatchRequestFailure(error)) {
        // A sandbox the read no longer finds confirms a `destroyed` report
        // (each wait takes it by its own targets); after any other, it is a
        // not-found (a delete reads it as done).
        if (report.state === 'destroyed' && verdict !== 'keep') this.settle(w, report, verdict)
        else this.failWaiter(w, error)
      } else if (error instanceof DaytonaError) {
        // A read that decides nothing (a failed batch request included): the
        // report itself is the outcome, for the waits it is a terminal state
        // of (the others wait on).
        if (verdict === 'reject') this.settle(w, report, 'reject')
      } else {
        this.failWaiter(w, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
      }
    }
  }

  /** Each wait judges the report's latest read against its own targets; whether the read refuted the report for some wait (its re-reads go on). */
  private applyRead(confirm: Confirm, waiters: readonly Waiter[]): boolean {
    const outcome = confirm.read
    if (outcome === undefined) return false
    const report = confirm.report
    // Every wait's handle takes the same read: with the report's wake fields
    // where it confirms the report and leaves them out.
    const observed = observedRead(outcome, report, confirm.version)
    let refuted = false
    for (const w of waiters) {
      if (awaitsPlainRead(w, confirm)) {
        // It is judged by its own plain read (readForFenced); until then the
        // report stays pending for it.
        if (evaluate(w.predicate, report, confirm.version) === 'reject') w.pendingReport = report
        continue
      }
      confirm.judged.add(w)
      try {
        if (!staleForWake(w.predicate, observed)) w.observe?.(observed)
        const reported = evaluate(w.predicate, report, confirm.version)
        if (reported !== 'reject') {
          // The report was no terminal state for this wait; the read still
          // decides it by the wait's own predicate, as any confirming read
          // does: a target, or one of its terminal states that no lag can show
          // (`judge`'s guard). When the report is its target (a repeat of a
          // refuted report), any other read refutes it for this wait too: the
          // re-reads go on, so a commit with no new frame is still seen.
          const verdict = evaluate(w.predicate, outcome)
          if (verdict === 'resolve' || (verdict === 'reject' && lagFree(w.predicate, outcome, report, confirm.version))) this.settle(w, outcome, verdict)
          else if (reported === 'resolve') refuted = true
          continue
        }
        refuted = this.judge(w, outcome, report, confirm.version) || refuted
      } catch (error) {
        // A read this wait's handle cannot take fails this wait only.
        this.failWaiter(w, error instanceof Error ? error : new ConnectionError(String(error), { cause: error }))
      }
    }
    return refuted
  }

  /** Decide a wait by a confirming read; whether the read refuted the report for it (it waits on). */
  private judge(w: Waiter, read: WaitOutcome, report: WaitOutcome, reportVersion: number): boolean {
    const outcome = confirmedWake(w.predicate, read, report, reportVersion)
    const verdict = evaluate(w.predicate, outcome)
    if (verdict === 'resolve') {
      this.settle(w, outcome, verdict)
      return false
    }
    if (verdict === 'reject' && lagFree(w.predicate, outcome, report, reportVersion)) {
      // A terminal state no lag can show, the reported one again (an
      // operation's own failure state), or a fenced wake that a read no
      // older than the report shows ended: the read's state and reason decide.
      this.settle(w, outcome, verdict)
      return false
    }
    w.pendingReport = undefined
    return true
  }

  private dispatchNotFound(sock: SocketState, sandboxId: string, wasKnown: boolean): void {
    if (isLearnedKey(sock.key)) {
      // A learned destination's socket: its NOT_FOUND is no answer, whatever
      // `was_known` says. Decided by the socket's key, not the region map, so
      // every such id is handled alike, also after the first NOT_FOUND
      // changed the map; once placed again by its region tag, on its region's
      // socket, its next NOT_FOUND is decided normally.
      this.retryRegion(sock, this.routingRegion(sandboxId))
      return
    }

    // A region's own stream: apply was_known semantics.
    if (wasKnown || this.known.has(sandboxId)) {
      this.failWaiters(
        sandboxId,
        new NotFoundError(
          `sandbox ${sandboxId} is no longer present; its final state was not retained`,
          { statusCode: 404, code: 'NOT_FOUND', source: 'SDK' },
        ),
      )
      this.maybeUnsubscribe(sock, sandboxId)
      return
    }
    // Not yet visible to the socket: the batched reads decide.
    for (const w of [...(this.waiters.get(sandboxId) ?? [])]) this.readWaiter(w)
    this.releaseSubscription(sock, sandboxId)
  }

  /** Re-subscribe an id a budget refused, after a pause. */
  private retryRefused(sock: SocketState, sandboxId: string): void {
    if ((this.waiters.get(sandboxId)?.length ?? 0) === 0) return
    sock.refusedRetryIds.add(sandboxId)
    this.scheduleRefusedRetry(sock)
  }

  private retrySocketLevelLimit(sock: SocketState): void {
    for (const sandboxId of sock.subscriptions) {
      if ((this.waiters.get(sandboxId)?.length ?? 0) === 0) continue
      sock.refusedRetryIds.add(sandboxId)
    }
    if (sock.refusedRetryIds.size > 0) this.scheduleRefusedRetry(sock)
  }

  /**
   * Queue subscribes for `ids`, batched into the next flush, one flush delay
   * away. One that must go out within `withinMs`, less than the flush delay,
   * brings the next flush forward, to now, but never sooner than one flush
   * delay after the last flush: flushes stay at most one per flush delay, as
   * before, so a burst of short windows starts no more than 20 flushes a
   * second. The pace bounds flush starts, not frames: a flush sends its
   * unsubscribe frames, then its subscribe frames (each split at the id and
   * byte limits), and one that waited for the subscribe budget sends right after
   * the one before it.
   */
  private enqueueSubscribeIds(sock: SocketState, ids: readonly string[], withinMs?: number): void {
    if (ids.length === 0) return
    for (const id of ids) {
      if (sock.pendingUnsubscribeIds.delete(id)) sock.unsubscribeReplacedIds.add(id)
      sock.pendingSubscribeIds.add(id)
    }
    const now = Date.now()
    let dueAt = now + this.subscribeFlushMs
    if (withinMs !== undefined && withinMs > 0 && withinMs < this.subscribeFlushMs) {
      dueAt = Math.max(now, sock.lastFlushAt + this.subscribeFlushMs)
    }
    if (sock.subscribeFlushTimer !== undefined) {
      if (sock.subscribeFlushDueAt <= dueAt) return
      clearTimeout(sock.subscribeFlushTimer)
      sock.subscribeFlushTimer = undefined
    }
    this.scheduleSubscribeFlush(sock, dueAt - now)
  }

  /**
   * Queue unsubscribes for `ids`. `held` names the ids an earlier subscribe
   * already sent on this socket: a pending re-subscribe of one (a
   * confirmation, the final check, the stale sweep) is dropped, and the
   * unsubscribe still goes out.
   */
  private enqueueUnsubscribeIds(sock: SocketState, ids: readonly string[], held: ReadonlySet<string> = new Set()): void {
    if (ids.length === 0) return
    for (const id of ids) {
      const replaced = sock.unsubscribeReplacedIds.delete(id)
      sock.pendingSubscribeIds.delete(id)
      // Never sent (pending, or waiting for budget), so nothing to undo —
      // unless the server holds the id from an earlier subscribe, or it had
      // replaced a pending unsubscribe for an id the server still holds.
      if (!replaced && !held.has(id)) continue
      sock.pendingUnsubscribeIds.add(id)
    }
    this.scheduleSubscribeFlush(sock)
  }

  private scheduleSubscribeFlush(sock: SocketState, delayMs: number = this.subscribeFlushMs): void {
    if (sock.subscribeFlushTimer !== undefined) return
    sock.subscribeFlushDueAt = Date.now() + delayMs
    const t = setTimeout(() => {
      sock.subscribeFlushTimer = undefined
      sock.lastFlushAt = Date.now()
      void this.flushPendingSubscriptions(sock)
    }, Math.ceil(delayMs))
    unrefTimer(t)
    sock.subscribeFlushTimer = t
  }

  private async flushPendingSubscriptions(sock: SocketState): Promise<void> {
    if (this.closed) {
      sock.pendingSubscribeIds.clear()
      sock.pendingUnsubscribeIds.clear()
      sock.unsubscribeReplacedIds.clear()
      return
    }

    const subscribeIds = [...sock.pendingSubscribeIds].filter(
      (id) => sock.subscriptions.has(id) && (this.waiters.get(id)?.length ?? 0) > 0,
    )
    // Unsubscribe every pending id this socket no longer wants: no waiter, or
    // its waiter now listens on another socket. A dropped re-subscribe that had
    // replaced an unsubscribe counts too — the server still holds the id.
    const resent = new Set(subscribeIds)
    const unsubscribeIds = [...new Set([...sock.pendingUnsubscribeIds, ...sock.unsubscribeReplacedIds])].filter(
      (id) => !resent.has(id) && !((this.waiters.get(id)?.length ?? 0) > 0 && sock.subscriptions.has(id)),
    )
    sock.pendingSubscribeIds.clear()
    sock.pendingUnsubscribeIds.clear()
    sock.unsubscribeReplacedIds.clear()

    const ws = sock.ws
    if (ws === undefined || ws.readyState !== WS_OPEN) {
      return
    }

    // The unsubscribes go first: they free the server's per-socket
    // subscription capacity the new subscribes need. The two sets are
    // disjoint, and both go through the socket's one serialized sender
    // (sendChain), so no unsubscribe overtakes an earlier subscribe of its id.
    if (unsubscribeIds.length > 0) await this.sendUnsubscribeIds(sock, ws, unsubscribeIds)
    if (subscribeIds.length > 0) await this.sendSubscribeIds(sock, subscribeIds)
  }

  private clearPendingSubscribeFlush(sock: SocketState): void {
    if (sock.subscribeFlushTimer !== undefined) {
      clearTimeout(sock.subscribeFlushTimer)
      sock.subscribeFlushTimer = undefined
    }
    sock.pendingSubscribeIds.clear()
    sock.pendingUnsubscribeIds.clear()
    sock.unsubscribeReplacedIds.clear()
  }

  private scheduleRefusedRetry(sock: SocketState): void {
    if (sock.refusedRetryTimer !== undefined) return
    const t = setTimeout(() => {
      sock.refusedRetryTimer = undefined
      void this.flushRefusedRetry(sock)
    }, REFUSED_RETRY_MS)
    unrefTimer(t)
    sock.refusedRetryTimer = t
  }

  private async flushRefusedRetry(sock: SocketState): Promise<void> {
    if (this.closed) {
      sock.refusedRetryIds.clear()
      return
    }
    const retryIds: string[] = []
    for (const id of [...sock.refusedRetryIds]) {
      if ((this.waiters.get(id)?.length ?? 0) === 0 || !sock.subscriptions.has(id)) {
        sock.refusedRetryIds.delete(id)
        continue
      }
      if (retryIds.length >= MAX_IDS_PER_FRAME) continue
      sock.refusedRetryIds.delete(id)
      retryIds.push(id)
    }
    if (retryIds.length > 0) {
      await this.sendSubscribeIds(sock, retryIds)
    }
    for (const id of [...sock.refusedRetryIds]) {
      if ((this.waiters.get(id)?.length ?? 0) === 0 || !sock.subscriptions.has(id)) {
        sock.refusedRetryIds.delete(id)
      }
    }
    if (sock.refusedRetryIds.size > 0) {
      this.scheduleRefusedRetry(sock)
    }
  }

  private failWaiters(sandboxId: string, error: Error): void {
    const waiters = this.takeWaiters(sandboxId)
    for (const w of waiters) {
      if (w.settled) continue
      w.settled = true
      this.clearWaiterTimers(w)
      w.reject(error)
    }
  }

  /**
   * A NOT_FOUND for an id of `region` on `sock`, a learned destination's
   * socket: forget the region's destination if it still is that socket's,
   * and place every id of that region waited on there again by its region
   * tag, on the region's own socket (a region-kind key, so it only ever
   * serves that region), which subscribes them in its next flush (one batch).
   * A region's socket decides its NOT_FOUND by `was_known`, so this happens
   * once. Ids of other regions sharing `sock` stay. Nothing the old socket
   * held about a moved id goes with it, and a frame it sends for one later
   * decides nothing: the id is no longer its subscription.
   */
  private retryRegion(sock: SocketState, region: string): void {
    const destination = this.learned.get(region)
    if (destination !== undefined && this.sockets.get(learnedKey(destination)) === sock) this.learned.delete(region)
    const moving = [...sock.subscriptions].filter((sid) => (this.waiters.get(sid)?.length ?? 0) > 0 && this.routingRegion(sid) === region)
    this.moveIds(sock, this.ensureSocket(regionKey(region), region), moving)
    this.regroupMoved()
  }

  /**
   * Move the subscriptions `moving` from `source` to `destination`: released
   * on `source` (unsubscribed there, with nothing it held about them kept) and
   * subscribed on `destination` in its next flush, one batch; their waiters
   * follow the destination's mode (batched reads or the stream).
   */
  private moveIds(source: SocketState, destination: SocketState, moving: readonly string[]): void {
    for (const sid of moving) {
      this.releaseSubscription(source, sid)
      this.subscribeId(destination, sid)
    }
    this.clearIdleClose(destination)
    setLoopHold(destination.ws, true)
    for (const sid of moving) {
      for (const waiter of this.waiters.get(sid) ?? []) {
        if (destination.reading) this.readWaiter(waiter)
        else if (!waiter.readOnce) this.stopReading(waiter)
      }
    }
    if (!destination.permanentFallback) this.ensureSocketLoop(destination)
    destination.wake?.()
    // A final check waiting for its re-subscribe looks at its new socket.
    this.notifySubscribes()
    if (destination.ws !== undefined && destination.ws.readyState === WS_OPEN && this.hasAnyWaiterFor(destination)) {
      this.armStaleSweep(destination)
    }
    this.enqueueSubscribeIds(destination, moving)
  }

  // ------------------------------------------------------------------
  // Subscribe / unsubscribe helpers
  // ------------------------------------------------------------------

  /**
   * Run `send` after every send queued on the socket before it: subscribe and
   * unsubscribe frames go out one batch at a time, in the order they were
   * asked for, so a subscribe waiting for budget is not overtaken by a later
   * unsubscribe of the same id (which would leave the server subscribed), and
   * budget reservations cannot burst when their sleeps end together.
   */
  private serialized(sock: SocketState, send: () => Promise<void>): Promise<void> {
    const run = sock.sendChain.then(send, send)
    sock.sendChain = run.catch(() => undefined)
    return run
  }

  private sendSubscribeIds(sock: SocketState, ids: readonly string[]): Promise<void> {
    const ws = sock.ws
    if (ws === undefined || ws.readyState !== WS_OPEN) return Promise.resolve()
    const now = Date.now()
    for (const id of ids) {
      sock.snapshotPending.set(id, sock.versions.get(id) ?? -1)
      sock.heardAt.set(id, now)
    }
    return this.serialized(sock, async () => {
      for (const chunk of frameChunks(ids.map((id) => ({ id, known: this.known.has(id) })), 'subscribe')) {
        if (sock.ws !== ws || ws.readyState !== WS_OPEN) return
        await this.takeSubscribeBudget(sock, chunk.length)
        if (sock.ws !== ws || ws.readyState !== WS_OPEN) return
        // An id whose waits all left while this send waited for budget is no
        // longer subscribed: it is not sent (that would leave the server
        // subscribed) nor stamped.
        const live = chunk.filter(({ id }) => sock.subscriptions.has(id))
        if (live.length === 0) continue
        const frame = { type: 'subscribe', ids: live }
        try {
          ws.send(JSON.stringify(frame))
        } catch {
          // The connection failed; its replacement resubscribes.
          continue
        }
        // Recorded once the frame is handed to the socket, never before.
        const sent = this.stamp()
        for (const { id } of live) {
          // Paired with its answer in answeredSubscribe.
          sock.lastSent.set(id, sent)
          const list = sock.sentAt.get(id)
          if (list === undefined) sock.sentAt.set(id, [sent])
          else list.push(sent)
        }
        this.notifySubscribes()
      }
    })
  }

  /** Wait until the socket's subscribe budget (the server's ids per second, with its burst) covers `count` ids, then spend it. */
  private async takeSubscribeBudget(sock: SocketState, count: number): Promise<void> {
    const now = Date.now()
    sock.subscribeTokens = Math.min(SUBSCRIBE_BURST, sock.subscribeTokens + ((now - sock.subscribeTokensAt) * SUBSCRIBE_IDS_PER_SECOND) / 1000)
    sock.subscribeTokensAt = now
    sock.subscribeTokens -= count
    if (sock.subscribeTokens < 0) await sleepUnref(Math.ceil((-sock.subscribeTokens * 1000) / SUBSCRIBE_IDS_PER_SECOND))
  }

  private sendUnsubscribeIds(sock: SocketState, ws: WebSocket, ids: readonly string[]): Promise<void> {
    return this.serialized(sock, async () => {
      if (sock.ws !== ws || ws.readyState !== WS_OPEN) return
      for (const chunk of frameChunks(ids, 'unsubscribe')) {
        try {
          ws.send(JSON.stringify({ type: 'unsubscribe', ids: chunk }))
        } catch {
          // ignore
        }
      }
    })
  }

  private async resubscribeAll(sock: SocketState): Promise<void> {
    const ids = [...sock.subscriptions].filter(
      (sid) => (this.waiters.get(sid)?.length ?? 0) > 0,
    )
    if (ids.length > 0) {
      await this.sendSubscribeIds(sock, ids)
    }
  }

  private maybeUnsubscribe(sock: SocketState, sandboxId: string): void {
    if ((this.waiters.get(sandboxId)?.length ?? 0) > 0) return
    this.releaseSubscription(sock, sandboxId)
  }

  private releaseSubscription(sock: SocketState, sandboxId: string): void {
    // A subscribe of the id went out on this connection: the server holds it
    // (a send still waiting for budget is dropped instead, and sends nothing
    // to undo).
    const held = sock.lastSent.has(sandboxId) ? new Set([sandboxId]) : new Set<string>()
    this.unsubscribeId(sock, sandboxId)
    sock.heardAt.delete(sandboxId)
    sock.waitedSince.delete(sandboxId)
    sock.states.delete(sandboxId)
    sock.rawStates.delete(sandboxId)
    sock.reasons.delete(sandboxId)
    sock.wakes.delete(sandboxId)
    sock.versions.delete(sandboxId)
    sock.snapshotPending.delete(sandboxId)
    sock.sentAt.delete(sandboxId)
    sock.lastSent.delete(sandboxId)
    sock.answeredAt.delete(sandboxId)
    sock.limitedAt.delete(sandboxId)
    const identity = sandboxIdentity(sandboxId)
    const confirm = sock.confirms.get(identity)
    if (confirm !== undefined && confirm.ids.includes(sandboxId)) {
      // The spelling's waits leave this socket's confirmation (a move takes
      // them elsewhere): its report is pending for them no more, as when
      // dropConfirm drops it; the socket they move to decides.
      for (const w of this.waiters.get(sandboxId) ?? []) w.pendingReport = undefined
      confirm.ids.splice(confirm.ids.indexOf(sandboxId), 1)
    }
    if (confirm === undefined || confirm.ids.length === 0) {
      // The sandbox's last spelling on this socket left: its report goes.
      sock.refuted.delete(identity)
      sock.repeatedAt.delete(identity)
      if (confirm !== undefined) cancelConfirm(confirm)
      sock.confirms.delete(identity)
    }
    sock.refusedRetryIds.delete(sandboxId)
    this.enqueueUnsubscribeIds(sock, [sandboxId], held)
    this.armIdleClose(sock)
    this.scheduleClientPing(sock)
  }

  // ------------------------------------------------------------------
  // Idle: a socket with no waiters stays open, because a cold socket
  // makes the next wait mint a ticket and pay an exposed handshake. It stops
  // holding the event loop instead (`loopHolds`); the idle close applies only
  // when configured, or where the runtime cannot release the socket.
  // ------------------------------------------------------------------

  private armIdleClose(sock: SocketState): void {
    if (this.hasAnyWaiterFor(sock)) return
    this.clearClientPing(sock)
    setLoopHold(sock.ws, false)
    const idleMs = this.idleCloseFor(sock.ws)
    if (idleMs === undefined || idleMs <= 0) return
    if (sock.idleTimer !== undefined) return
    const t = setTimeout(() => {
      sock.idleTimer = undefined
      if (this.hasAnyWaiterFor(sock) || sock.ws === undefined) return
      this.closeSocket(sock, 1000, 'idle')
    }, idleMs)
    unrefTimer(t)
    sock.idleTimer = t
  }

  /** The configured idle close, else the runtime's default for this socket. */
  private idleCloseFor(ws: WebSocket | undefined): number | undefined {
    if (this.config.idleCloseMs !== undefined) return this.config.idleCloseMs
    if (inBrowser()) return undefined
    return ws !== undefined && loopHolds.get(ws)?.handle !== undefined ? undefined : DEFAULT_IDLE_CLOSE_WITHOUT_UNREF_MS
  }

  private clearIdleClose(sock: SocketState): void {
    if (sock.idleTimer !== undefined) {
      clearTimeout(sock.idleTimer)
      sock.idleTimer = undefined
    }
  }

  private clearClientPing(sock: SocketState): void {
    if (sock.clientPingTimer !== undefined) {
      clearTimeout(sock.clientPingTimer)
      sock.clientPingTimer = undefined
    }
  }

  private noteSocketFrame(sock: SocketState): void {
    sock.lastFrameAt = Date.now()
    // The socket's first frame: it decides for its waiters again.
    if (sock.reading) this.stopSocketReads(sock)
    sock.consecutiveFailures = 0
    sock.credentialRefusals = 0
    sock.reconnectAttempt = 0
    sock.pingSentAt = undefined
    this.scheduleClientPing(sock)
  }

  /**
   * The liveness timer of a socket with waiters: one ping after
   * `clientPingAfterMs` of silence, re-armed only by a frame; no frame within
   * `pongDeadlineMs` of it declares the socket dead.
   */
  private scheduleClientPing(sock: SocketState): void {
    this.clearClientPing(sock)
    if (this.clientPingAfterMs <= 0) return
    const ws = sock.ws
    if (ws === undefined || ws.readyState !== WS_OPEN || !this.hasAnyWaiterFor(sock)) return
    const dueAt = sock.pingSentAt === undefined ? sock.lastFrameAt + this.clientPingAfterMs : sock.pingSentAt + this.pongDeadlineMs
    const t = setTimeout(() => {
      sock.clientPingTimer = undefined
      const currentWs = sock.ws
      if (currentWs === undefined || currentWs.readyState !== WS_OPEN || !this.hasAnyWaiterFor(sock)) return
      if (sock.pingSentAt !== undefined) {
        if (Date.now() < sock.pingSentAt + this.pongDeadlineMs) {
          this.scheduleClientPing(sock)
          return
        }
        sock.declareDead?.()
        return
      }
      if (Date.now() - sock.lastFrameAt < this.clientPingAfterMs) {
        this.scheduleClientPing(sock)
        return
      }
      try {
        currentWs.send(JSON.stringify({ type: 'ping' }))
      } catch {}
      sock.pingSentAt = Date.now()
      this.scheduleClientPing(sock)
    }, Math.max(0, dueAt - Date.now()))
    unrefTimer(t)
    sock.clientPingTimer = t
  }

  // ------------------------------------------------------------------
  // Reconcile timer (per socket)
  // ------------------------------------------------------------------

  private startReconcileTimer(sock: SocketState): void {
    const intervalMs = this.config.reconcileIntervalMs
    if (intervalMs <= 0) return
    if (sock.reconcileTimer !== undefined) return
    const delay = Math.round(jittered(intervalMs))
    const t = setInterval(() => {
      if (sock.ws !== undefined && sock.ws.readyState === WS_OPEN) {
        void this.resubscribeAll(sock)
      }
    }, delay)
    unrefTimer(t)
    sock.reconcileTimer = t
  }

  /**
   * Whether `sandboxId` should be asked again: it has heard nothing for its
   * stale threshold (half its wait's age, `staleAfterMinMs` up to the ceiling;
   * the ceiling when the wait's start is unknown), and no answer to a recent
   * subscribe of it is still outstanding. The ceiling is `staleAfterMs`, or
   * `staleAfterSlowMs` once the wait is older than `staleSlowAfterMs`. It is
   * per id: one id's events say nothing about whether another id's event went
   * missing.
   */
  private isStale(sock: SocketState, sandboxId: string, now: number): boolean {
    const heard = sock.heardAt.get(sandboxId) ?? 0
    // Its subscribe went out recently and the answer is still due: asking
    // again would only add load where the server is slowest.
    if (sock.snapshotPending.has(sandboxId) && heard > now - this.staleAfterMs) return false
    const since = sock.waitedSince.get(sandboxId)
    const high = since !== undefined && now - since > this.staleSlowAfterMs ? this.staleAfterSlowMs : this.staleAfterMs
    const threshold = since === undefined ? high : Math.min(high, Math.max(this.staleAfterMinMs, (now - since) / 2))
    return heard <= now - threshold
  }

  /**
   * Re-subscribe every waited-on id that has heard nothing for its stale
   * threshold (`isStale`).
   * The timer stops once the socket has no waiter; a new waiter arms it again.
   * A wait whose transition event never arrives would otherwise end only at
   * the reconcile timer. The frame path pays one map store; a tick scans the
   * subscriptions and sends nothing while every id is fresh. `ws.send` queues
   * synchronously, so no flush can interleave with the sweep's frames.
   */
  private armStaleSweep(sock: SocketState): void {
    if (this.staleSweepTickMs <= 0 || sock.staleTimer !== undefined) return
    const t = setTimeout(() => {
      sock.staleTimer = undefined
      const ws = sock.ws
      if (this.closed || ws === undefined || !this.hasAnyWaiterFor(sock)) return
      const heardAt = sock.heardAt
      const now = Date.now()
      const pending = sock.pendingSubscribeIds
      const refused = sock.refusedRetryIds
      let stale: string[] = []
      for (const sid of sock.subscriptions) {
        // Ids already queued for a subscribe, or for the refused (LIMIT)
        // retry, are asked again by those paths.
        if (!pending.has(sid) && !refused.has(sid) && this.isStale(sock, sid, now) && (this.waiters.get(sid)?.length ?? 0) > 0) {
          stale.push(sid)
        }
      }
      if (stale.length > this.staleSweepMaxIds) {
        stale = stale.sort((a, b) => (heardAt.get(a) ?? 0) - (heardAt.get(b) ?? 0)).slice(0, this.staleSweepMaxIds)
      }
      if (stale.length > 0 && ws.readyState === WS_OPEN) void this.sendSubscribeIds(sock, stale)
      this.armStaleSweep(sock)
    }, Math.round(jittered(this.staleSweepTickMs)))
    unrefTimer(t)
    sock.staleTimer = t
  }

  private failSocketWaiters(sock: SocketState, error: Error): void {
    for (const sid of [...sock.subscriptions]) {
      const waiters = this.takeWaiters(sid)
      for (const w of waiters) {
        if (w.settled) continue
        w.settled = true
        this.clearWaiterTimers(w)
        w.reject(error)
      }
    }
    this.clearSubscriptions(sock)
    sock.heardAt.clear()
    sock.waitedSince.clear()
    sock.states.clear()
    sock.rawStates.clear()
    sock.reasons.clear()
    sock.wakes.clear()
    sock.versions.clear()
    sock.snapshotPending.clear()
    sock.sentAt.clear()
    sock.lastSent.clear()
    sock.answeredAt.clear()
    sock.limitedAt.clear()
    this.dropConfirms(sock)
    sock.refusedRetryIds.clear()
    this.clearPendingSubscribeFlush(sock)
    sock.pingSentAt = undefined
    this.clearClientPing(sock)
  }

  private closeSocket(sock: SocketState, code?: number, reason?: string): void {
    const ws = sock.ws
    if (ws === undefined) return
    this.clearClientPing(sock)
    this.clearPendingSubscribeFlush(sock)
    sock.clientClosing = true
    try {
      if (code === undefined) ws.close()
      else ws.close(code, reason)
      if (typeof (ws as WebSocket & { terminate?: () => void }).terminate === 'function') {
        clearCloseGraceTimer(sock)
        sock.closeGraceTimer = setTimeout(() => {
          sock.closeGraceTimer = undefined
          if (sock.ws !== ws || ws.readyState === WS_CLOSED) return
          try {
            ;(ws as WebSocket & { terminate: () => void }).terminate()
          } catch {}
        }, this.closeGraceMs)
        unrefTimer(sock.closeGraceTimer)
      }
    } catch {
      sock.clientClosing = false
    }
  }

  // ------------------------------------------------------------------
  // Utility
  // ------------------------------------------------------------------

  private hasAnyWaiterFor(sock: SocketState): boolean {
    return sock.waiting > 0
  }
}

// ---------------------------------------------------------------------------
// Reconcile timer helpers (module-level to avoid closure over `this`)
// ---------------------------------------------------------------------------

function clearReconcileTimer(sock: SocketState): void {
  if (sock.reconcileTimer !== undefined) {
    clearInterval(sock.reconcileTimer)
    sock.reconcileTimer = undefined
  }
}

function clearStaleTimer(sock: SocketState): void {
  if (sock.staleTimer !== undefined) {
    clearTimeout(sock.staleTimer)
    sock.staleTimer = undefined
  }
}

function clearCloseGraceTimer(sock: SocketState): void {
  if (sock.closeGraceTimer !== undefined) {
    clearTimeout(sock.closeGraceTimer)
    sock.closeGraceTimer = undefined
  }
}

// ---------------------------------------------------------------------------
// Process-wide hub registry
// ---------------------------------------------------------------------------

const HUB_REGISTRY = new Map<string, WeakRef<WaitHub>>()
const _hubRegistry_finalization = new FinalizationRegistry<string>((key) => {
  const ref = HUB_REGISTRY.get(key)
  if (ref !== undefined && ref.deref() === undefined) HUB_REGISTRY.delete(key)
})

function hubIdentity(
  apiUrl: string,
  apiKey: string,
  target: string | undefined,
  config: EventsHubConfig,
  limits: { readonly requestTimeoutMs: unknown; readonly maxContentLength: unknown } = { requestTimeoutMs: null, maxContentLength: null },
): string {
  // Clients that differ in the request timeout or the body cap of the API
  // instance the hub uses get their own hub, so each client's limits apply to
  // its hub's requests.
  return JSON.stringify([
    normalizeHubUrlIdentity(apiUrl),
    apiKey,
    (target ?? '').toLowerCase(),
    config.enabled ?? true,
    config.reconcileIntervalMs ?? 60_000,
    config.idleCloseMs ?? null,
    limits.requestTimeoutMs ?? null,
    limits.maxContentLength ?? null,
  ])
}

/** @internal */
export interface AttachHubOptions {
  readonly apiUrl: string
  readonly apiKey: string
  readonly target: string | undefined
  readonly shared: boolean
  readonly config: EventsHubConfig
  readonly wsFactory?: WebSocketFactory
  /**
   * The attaching client's API instance; its buffered-body cap
   * (`maxResponseBytes`) then bounds the ticket mint and the long-poll
   * fallback too. Without one the hub builds its own, under `maxResponseBytes`.
   */
  readonly _api?: AxiosInstance
  /** The cap on buffered bodies for a hub that builds its own API instance. */
  readonly maxResponseBytes?: number
}

/** @internal */
export function attachHub(options: AttachHubOptions): WaitHub {
  const { apiUrl, apiKey, target, shared, config, wsFactory } = options
  const _api = options._api ?? (options.maxResponseBytes === undefined
    ? undefined
    : createHttpClient(apiUrl.replace(/\/$/, ''), apiKey, 30_000, { maxResponseBytes: options.maxResponseBytes }))

  if (!shared) {
    const hub = new WaitHub(apiUrl, apiKey, config, wsFactory ?? defaultWsFactory, _api)
    hub.attach()
    return hub
  }

  const key = hubIdentity(apiUrl, apiKey, target, config, {
    requestTimeoutMs: _api?.defaults.timeout,
    maxContentLength: _api?.defaults.maxContentLength ?? options.maxResponseBytes,
  })
  const existing = HUB_REGISTRY.get(key)?.deref()
  if (existing !== undefined && !existing.closed) {
    existing.attach()
    return existing
  }

  const hub = new WaitHub(apiUrl, apiKey, config, wsFactory ?? defaultWsFactory, _api)
  hub.attach()
  const ref = new WeakRef(hub)
  HUB_REGISTRY.set(key, ref)
  _hubRegistry_finalization.register(hub, key)
  return hub
}

/** @internal */
export async function detachHub(
  hub: WaitHub,
  options: {
    readonly apiUrl: string
    readonly apiKey: string
    readonly target: string | undefined
    readonly shared: boolean
  },
): Promise<void> {
  await hub.detach()
  if (hub.closed && options.shared) {
    for (const [key, ref] of HUB_REGISTRY) {
      if (ref.deref() === hub) { HUB_REGISTRY.delete(key); break }
    }
  }
}

/** @internal Exported for testing only. */
export const _hubRegistryForTest = HUB_REGISTRY

function reportKey(rawState: string, version: number): string {
  return `${version}:${rawState}`
}

function cancelConfirm(confirm: Confirm): void {
  confirm.cancelled = true
  if (confirm.timer !== undefined) clearTimeout(confirm.timer)
  confirm.onCancel?.()
}

function batchRouteMissing(cause: NotFoundError): DaytonaError {
  return createDaytonaError('the API does not serve batched sandbox reads (GET /sandboxes/batch-wait answered 404)', 501, 'NOT_IMPLEMENTED', 'SDK', { cause })
}

function idTooLong(sandboxId: string): BadRequestError {
  return new BadRequestError(`sandbox id is too long to read: ${idCost(sandboxId) - 3} encoded bytes, at most ${BATCH_MAX_ID_BYTES - 3}`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
}
