/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { strip } from './pyText.js'
import type { AxiosInstance } from 'axios'
import { BadRequestError, ClientClosedError, DaytonaError, NotFoundError, RequestTimeoutError, SandboxTerminalStateError } from './errors/DaytonaError.js'
import { evaluate, isBatchRequestFailure, observationVersion, targetPredicate, terminalError as outcomeError, waitQueryKey } from './events.js'
import type { ReadQuery, WaitHub, WaitOutcome, WakeFence } from './events.js'
import { sleep } from './http.js'
import { MAX_TIMER_DELAY_MS, optionalSeconds, waitDeadline } from './options.js'
import { ReadRetry } from './readRetry.js'
import type { SandboxDto, SandboxState, SandboxWaitState } from './types.js'
import { PollSpacing, WAIT_FOR_STATE_MAX_INTERVAL_MS, WAIT_FOR_STATE_MIN_INTERVAL_MS } from './waitConstants.js'

export const DEFAULT_SANDBOX_TERMINAL_STATES = ['destroying', 'destroyed', 'error'] as const satisfies readonly SandboxState[]
export const PAUSE_TERMINAL_STATES = [...DEFAULT_SANDBOX_TERMINAL_STATES, 'started'] as const
export const RESUME_TERMINAL_STATES = [...DEFAULT_SANDBOX_TERMINAL_STATES, 'stopped'] as const
export const RESTART_START_TERMINAL_STATES = [...RESUME_TERMINAL_STATES, 'paused'] as const
/**
 * A target of the shared engine. `creating` (the start's `assigned`) is no
 * wait state of the public surface; a wait of several targets reads without
 * `wait=`, so it may name it.
 */
export type EngineWaitState = SandboxWaitState | 'creating'
// A restart ends in `started`, the state it begins in, so a `started` seen
// before the sandbox left it is the state before the restart: the wait first
// sees the sandbox leave `started`, then come back through its start.
export const RESTART_LEFT_STARTED_STATES = ['stopping', 'stopped', 'queued', 'creating', 'starting'] as const satisfies readonly EngineWaitState[]
export const RESTART_START_STATES = ['queued', 'creating', 'starting', 'started'] as const satisfies readonly EngineWaitState[]
// The status a restart is accepted with when the sandbox reboots in place (a
// GPU sandbox that runs in a virtual machine): it stays `started` through the
// reboot, and its toolbox answers again once the rebooted guest is up.
export const RESTART_IN_PLACE_STATUS = 'running'
// The toolbox probes of an in-place restart: each bounded by this (and the
// wait's deadline), and started no sooner than the spacing after the one before.
export const RESTART_PROBE_TIMEOUT_MS = 10_000
export const RESTART_PROBE_INTERVAL_MS = 500
// The terminal states a read that lags behind an events report cannot show by
// lagging. The operation-specific ones (`started` for a pause, `stopped` /
// `paused` for a start) are also the state before the operation, so only a
// long-poll read decides them.
const IRREVERSIBLE_STATES: ReadonlySet<SandboxState> = new Set(DEFAULT_SANDBOX_TERMINAL_STATES)
export const WAIT_FOR_STATE_SLICE_MS = 30_000

/** What a read of the sandbox found: its state, wire status and the server's reason. */
export type SandboxReadOutcome = WaitOutcome

/** @internal */
export interface SandboxWaitContext {
  readonly id: string
  readonly region?: string
  readonly hub?: WaitHub
  /** One read; with `wait`, a long-poll slice held with `wait_exact` when `exact`. */
  readonly read: (timeoutMs?: number, wait?: SandboxWaitState, requestDeadline?: number, exact?: boolean) => Promise<SandboxReadOutcome>
  /** What the handle last observed, its reason included. */
  readonly current: () => SandboxReadOutcome
  /** Records an observed state, wire status and error message (absent: none). */
  readonly observe: (outcome: WaitOutcome) => void
  /** Takes a batched read's item: its state and error, and every other field it carries. */
  readonly adopt: (detail: SandboxDto) => void
  /** Takes a full read of the sandbox (the one that confirms a terminal report); `adopt` when absent. */
  readonly adoptRead?: (detail: SandboxDto) => void
  /** The client's API instance, which the hub's batched reads go through. */
  readonly api?: AxiosInstance
  /** The owning client's closed signal: ends the wait and a retry pause (readRetry.ts). */
  readonly closed?: AbortSignal
}

export interface SandboxStateWaitOptions {
  readonly timeoutSeconds?: number
  /** An admission/readiness operation's existing absolute deadline. @internal */
  readonly deadline?: number
  readonly terminalStates?: readonly SandboxState[]
  readonly missingIsDestroyed?: boolean
  /** Accept `creating` among several targets (restart's phases); public waits refuse it. */
  readonly creatingTarget?: boolean
  /**
   * Take a target state the events hub already held when the wait registered
   * only once a fresh snapshot shows it (start, and restart's phases): that state may be
   * from before the operation. A held terminal state is confirmed by one read,
   * as a live one is.
   * A frame received after the wait registered is taken as for any wait.
   */
  readonly confirmHeld?: boolean
  /**
   * Whether to read the sandbox once after the events hub reports a target
   * state, asked when the report arrives (a read during the wait may have
   * learned the class). An events frame carries the state and the error
   * message; the boot mode and the reservation a macOS start or resume
   * changes are in no response, so only those waits ask for the read. Other
   * fields that move on a transition (`startedAt`, `stoppedAt`, `updatedAt`,
   * `spotEvictedAt`, lifecycle-policy deadlines, the activity clock) stay as
   * of the last read.
   */
  readonly readAfterTarget?: () => boolean
  /** The lifecycle call the wait belongs to, named by the `SandboxTerminalStateError` it throws. */
  readonly operation?: string
  /**
   * The accepted start, resume or restart the wait follows, when the server
   * answered it with a version: older observations decide nothing, a
   * sandbox back at rest with no start pending ends the wait, and one at
   * rest with a start pending keeps it waiting (`evaluate`). Its reads are
   * unheld: a hold for the target is not released by every state that can
   * end a wake (the return to `paused` of a resume no runner took).
   */
  readonly wake?: WakeFence
}

export function waitTimedOut(cause?: unknown): RequestTimeoutError {
  return new RequestTimeoutError('sandbox failed to reach the requested state before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause })
}

/** The wait budget of an accepted start, resume or restart ran out while the platform still holds the start. */
export function wakeTimedOut(sandboxId: string, cause?: unknown): RequestTimeoutError {
  return new RequestTimeoutError(`sandbox ${sandboxId} is still waiting to start; it will start when capacity frees up, or call stop() to cancel`, { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause })
}

export function waitQueryState(state: SandboxWaitState | undefined): string | undefined {
  switch (state) {
    case undefined: return undefined
    case 'queued': return 'queued'
    case 'starting': return 'booting'
    case 'started': return 'running'
    case 'pausing':
    case 'paused':
    case 'stopping':
    case 'stopped': return state
    case 'destroying': return 'deleting'
    case 'destroyed': return 'deleted'
    default: {
      const unhandled: never = state
      throw new BadRequestError(`invalid sandbox wait state: ${String(unhandled)}`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    }
  }
}

/**
 * A 404 during a delete: `destroyed`. A 404 carries no error information, so
 * the handle keeps a message only when it was read with `destroyed` /
 * `deleted` (a message never labels another state).
 */
function destroyedOutcome(context: SandboxWaitContext): WaitOutcome {
  const seen = context.current()
  const kept = seen.state === 'destroyed' && (seen.rawState === '' || seen.rawState === 'deleted') ? seen.reason : undefined
  return { state: 'destroyed', rawState: 'deleted', reason: kept }
}

/** Shared event/poll engine; callers decide whether timeout or terminal states raise. */
export async function waitForSandboxState(context: SandboxWaitContext, states: readonly EngineWaitState[], options: SandboxStateWaitOptions): Promise<void> {
  if (states.length === 0) throw new BadRequestError('wait requires at least one target state', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  states.forEach((state) => {
    if (state === 'creating' && options.creatingTarget === true) return
    // SAFETY: `creating` is refused here unless the caller opted in above.
    waitQueryState(state as SandboxWaitState)
  })
  const seconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds) ?? 60
  // 0, or above the timer maximum (about 24.8 days), is no deadline.
  const deadline = options.deadline ?? waitDeadline(seconds)
  const terminalStates = options.terminalStates ?? DEFAULT_SANDBOX_TERMINAL_STATES
  const effectiveTerminal = states.includes('destroyed') ? terminalStates.filter((s) => s !== 'destroying') : terminalStates
  // What a plain read that confirms an events report may throw on its own.
  const confirmedTerminal = effectiveTerminal.filter((s) => IRREVERSIBLE_STATES.has(s))
  // One target is held with `wait=`; `creating` has no single wire status to hold.
  const single = new Set(states).size === 1 ? states[0] : undefined
  const waitTarget = single === 'creating' || options.wake !== undefined ? undefined : single
  // A wait for `destroyed` alone holds its long polls with `wait_exact=deleted`,
  // and a wait for `stopped` alone with `wait_exact=stopped` once the sandbox
  // was seen `stopping` (waitQueryKey).
  const waitValue = waitQueryState(waitTarget)
  const exact = (): boolean => waitValue !== undefined && waitQueryKey(waitValue, effectiveTerminal, context.current().rawState) === 'wait_exact'
  const remaining = (): number | undefined => deadline === undefined ? undefined : Math.max(0, deadline - Date.now())
  const predicate = targetPredicate(new Set<SandboxState>(states), new Set(effectiveTerminal), options.wake)
  const timedOut = (cause?: unknown): RequestTimeoutError => options.wake === undefined ? waitTimedOut(cause) : wakeTimedOut(context.id, cause)
  const read = async (timeoutMs?: number, wait?: SandboxWaitState, readDeadline = deadline): Promise<SandboxReadOutcome> => {
    try {
      return await context.read(timeoutMs, wait, readDeadline, wait !== undefined && exact())
    } catch (error) {
      if (options.missingIsDestroyed && error instanceof NotFoundError) {
        const destroyed = destroyedOutcome(context)
        context.observe(destroyed)
        return destroyed
      }
      throw error
    }
  }

  // A terminal state a read found: its wire status and the server's reason.
  const terminalError = (outcome: SandboxReadOutcome): SandboxTerminalStateError => outcomeError(context.id, predicate, outcome)
  // A terminal hub report whose state came from the full read
  // `seen`: when that read shows the reported state and wire status, name the
  // server's explanation. `failed` and `lost` share the public `error`;
  // matching the wire status too keeps one's reason from labelling the other.
  const withReason = (error: SandboxTerminalStateError, seen: SandboxReadOutcome): SandboxTerminalStateError => {
    if (error.reason !== undefined || !seen.reason || seen.state !== error.state) return error
    if (error.rawState !== undefined && seen.rawState !== error.rawState) return error
    return new SandboxTerminalStateError(context.id, error.state, { rawState: error.rawState ?? (seen.rawState || undefined), reason: seen.reason })
  }

  // One back-off and last failure for the single reads that follow a macOS
  // target read (readRetry.ts).
  const retry = new ReadRetry(context.closed)
  // The spacing of those reads: 200 ms, doubling up to 2 s while the state
  // stays the same.
  const spacing = new PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_MS, WAIT_FOR_STATE_MAX_INTERVAL_MS)

  // Long-poll reads until a target or terminal state. `lastReadStart` is when
  // the wait's previous read began; the first read keeps the wait's spacing
  // after it.
  // A read that fails transiently is retried with back-off under the same
  // deadline; a spent deadline throws the wait's timeout with the last failed
  // read as its cause.
  const pollForState = async (lastReadStart?: number): Promise<void> => {
    if (lastReadStart !== undefined) {
      const pause = spacing.intervalMs - (Date.now() - lastReadStart)
      // The spacing never spends what is left: with less than it, the one
      // read happens at once.
      if (pause > 0 && (remaining() ?? Infinity) > pause) await sleep(pause)
    }
    // A failed read is retried no sooner than the spacing after it began.
    let notBefore: number | undefined
    for (;;) {
      // After a failed read (this loop's or the one before it), the back-off
      // or the server's retry hint, within the deadline.
      await retry.pause(deadline, notBefore)
      const budget = remaining()
      if (budget !== undefined && budget <= 0) throw timedOut(retry.lastError)
      const pollStarted = Date.now()
      let outcome: SandboxReadOutcome
      try {
        outcome = await read(Math.min(WAIT_FOR_STATE_SLICE_MS, Math.ceil(budget ?? WAIT_FOR_STATE_SLICE_MS)), waitTarget)
      } catch (error) {
        if (retry.note(error)) {
          notBefore = pollStarted + spacing.intervalMs
          continue
        }
        if (retry.lastError !== undefined && error instanceof RequestTimeoutError && error.source === 'SDK') throw timedOut(retry.lastError)
        if (options.wake !== undefined && error instanceof RequestTimeoutError && error.source === 'SDK') throw timedOut(error.cause)
        throw error
      }
      // A close that began while the read was on the wire ends the wait,
      // whatever the read showed.
      if (context.closed?.aborted === true) throw new ClientClosedError()
      retry.succeeded()
      const verdict = evaluate(predicate, outcome)
      if (verdict === 'resolve') return
      if (verdict === 'reject') throw terminalError(outcome)
      const pause = Math.min(spacing.observe(outcome.rawState || outcome.state, Date.now() - pollStarted), remaining() ?? Infinity)
      if (pause > 0) await sleep(pause)
    }
  }

  const hub = context.hub
  if (hub !== undefined && !hub.closed) {
    // The state, wire status and reason of the latest full read the hub
    // delivered, whose reason a terminal report without one may name.
    let lastRead: SandboxReadOutcome | undefined
    const onObserved = (outcome: WaitOutcome): void => {
      if (outcome.detail !== undefined) {
        if (outcome.fullRead === true && context.adoptRead !== undefined) context.adoptRead(outcome.detail)
        else context.adopt(outcome.detail)
        lastRead = context.current()
        return
      }
      context.observe(outcome)
    }
    const readQuery = (): ReadQuery => {
      if (waitValue === undefined) return undefined
      return [waitQueryKey(waitValue, effectiveTerminal, context.current().rawState), waitValue]
    }
    let resolved: WaitOutcome
    const budget = remaining()
    if (budget !== undefined && budget <= 0) throw timedOut()
    try {
      resolved = await hub.wait(context.id, predicate, {
        timeout: budget ?? 0,
        regionHint: context.region !== undefined && strip(context.region).toLowerCase() === 'local' ? undefined : context.region,
        onObserved,
        confirmHeld: options.confirmHeld === true,
        readQuery,
        reader: context.api,
        signal: context.closed,
      })
    } catch (error) {
      // A close that began before this wait resumed wins, even over a wait
      // that ended with it (a rejection as a result).
      if (context.closed?.aborted === true) throw new ClientClosedError()
      if (options.missingIsDestroyed && error instanceof NotFoundError && !isBatchRequestFailure(error)) {
        context.observe(destroyedOutcome(context))
        return
      }
      if (error instanceof RequestTimeoutError && error.source === 'SDK') throw timedOut(error.cause)
      if (!(error instanceof SandboxTerminalStateError)) throw error
      // The report's error message, verbatim (none clears the handle's), at
      // the version it was observed at: an older one leaves the wake fields.
      context.observe({ state: error.state, rawState: error.rawState ?? '', reason: error.reason, version: observationVersion(error) })
      throw lastRead === undefined ? error : withReason(error, lastRead)
    }
    // A close that began before this wait resumed wins, even over a wait that
    // ended with it.
    if (context.closed?.aborted === true) throw new ClientClosedError()
    if (resolved.detail === undefined) context.observe(resolved)
    // An events frame (or a batched read's item) carries the state and the
    // error message, and no read follows it. A macOS sandbox that comes up (a
    // start or resume, a create or fork) changes
    // the boot mode and the reservation, which neither carries: those waits
    // fill them in with one read within the same budget, only when they end
    // `started` (a fork that ends `paused` or `stopped`, or a `destroyed`
    // sandbox, has nothing new to fill in). The target was observed, so
    // neither a spent budget nor a failed read turns that success into an
    // error.
    // A plain read that resolved the wait (`fullRead`) already carries them.
    if (resolved.state !== 'started' || resolved.fullRead === true || options.readAfterTarget?.() !== true) return
    // Read again after each await (a function, so the check is not narrowed
    // away by the one above).
    const closedNow = (): boolean => context.closed?.aborted === true
    const left = remaining()
    if (left !== undefined && left <= 0) return
    let outcome: SandboxReadOutcome
    const readStart = Date.now()
    try {
      outcome = await read(left === undefined ? undefined : Math.min(Math.ceil(left), MAX_TIMER_DELAY_MS))
    } catch (error) {
      // A closed client ends the wait, whatever it observed, and so does a
      // close that began while the read was on the wire; any other failed
      // read keeps the observed success.
      if (error instanceof ClientClosedError || !(error instanceof DaytonaError)) throw error
      if (closedNow()) throw new ClientClosedError()
      return
    }
    if (closedNow()) throw new ClientClosedError()
    // The read the handle now carries decides: a lifecycle wait never returns
    // a handle outside its targets. A terminal state no lag can show throws;
    // any other state (a read behind the event, or a later transition) polls
    // on under the same deadline. After a wake, the fence decides as for any
    // read: an older read, or one at rest with the start still pending, polls
    // on; one at rest with the start over throws.
    if (options.wake !== undefined) {
      const verdict = evaluate(predicate, outcome)
      if (verdict === 'resolve') return
      if (verdict === 'reject') throw terminalError(outcome)
    } else {
      if (states.some((target) => target === outcome.state)) return
      if (confirmedTerminal.includes(outcome.state)) throw terminalError(outcome)
    }
    spacing.observe(outcome.rawState || outcome.state, Date.now() - readStart)
    try {
      await pollForState(readStart)
    } catch (error) {
      // A close that began while a poll was on the wire wins.
      if (closedNow() && !(error instanceof ClientClosedError)) throw new ClientClosedError()
      throw error
    }
    if (closedNow()) throw new ClientClosedError()
    return
  }

  try {
    await pollForState()
  } catch (error) {
    // A close that began while a read was on the wire wins.
    if (context.closed?.aborted === true && !(error instanceof ClientClosedError)) throw new ClientClosedError()
    throw error
  }
  if (context.closed?.aborted === true) throw new ClientClosedError()
}
