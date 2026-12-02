/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { strip } from './pyText.js'
import { AuthenticationError, BadRequestError, ClientClosedError, DaytonaError, ForbiddenError, NotFoundError, RequestTimeoutError, SandboxTerminalStateError } from './errors/DaytonaError.js'
import { isHeldRejection, targetPredicate, waitQueryKey } from './events.js'
import type { WaitHub, WaitOutcome } from './events.js'
import { sleep } from './http.js'
import { MAX_TIMER_DELAY_MS, optionalSeconds, waitDeadline } from './options.js'
import { ReadRetry } from './readRetry.js'
import type { SandboxState, SandboxWaitState } from './types.js'
import { PollSpacing, WAIT_FOR_STATE_MAX_INTERVAL_MS, WAIT_FOR_STATE_MIN_INTERVAL_MS } from './waitConstants.js'

export const DEFAULT_SANDBOX_TERMINAL_STATES = ['destroying', 'destroyed', 'error'] as const satisfies readonly SandboxState[]
export const PAUSE_TERMINAL_STATES = [...DEFAULT_SANDBOX_TERMINAL_STATES, 'started'] as const
export const RESUME_TERMINAL_STATES = [...DEFAULT_SANDBOX_TERMINAL_STATES, 'stopped'] as const
export const JOINED_START_TERMINAL_STATES = [...RESUME_TERMINAL_STATES, 'paused'] as const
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
// The terminal states a read that lags behind an events report cannot show by
// lagging. The operation-specific ones (`started` for a pause, `stopped` /
// `paused` for a start) are also the state before the operation, so only a
// long-poll read decides them.
const IRREVERSIBLE_STATES: ReadonlySet<SandboxState> = new Set(DEFAULT_SANDBOX_TERMINAL_STATES)
export const WAIT_FOR_STATE_SLICE_MS = 30_000
// The end of a sandbox wait's budget kept for a read of the server when the
// events stream has decided nothing: at most 5 s, at most a quarter of it.
export const WAIT_FINAL_READ_RESERVE_MS = 5_000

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
  /** The owning client's closed signal: ends a retry pause (readRetry.ts). */
  readonly closed?: AbortSignal
}

export interface SandboxStateWaitOptions {
  readonly timeoutSeconds?: number
  readonly terminalStates?: readonly SandboxState[]
  readonly missingIsDestroyed?: boolean
  /** Accept `creating` among several targets (restart's phases); public waits refuse it. */
  readonly creatingTarget?: boolean
  /**
   * Take a state the events hub resolves or rejects the wait with from the
   * state it already held when the wait registered, a target or a terminal
   * state, only once a read shows it (restart's phases): that state may be
   * from before the operation. A frame received after the wait registered is
   * taken as for any wait. For such a held state, a transiently failing read
   * leaves the decision to the long-poll reads, any other failed read is
   * thrown as itself, and a spent budget is the wait's timeout, with the last
   * failed read as its cause.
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
}

function timeoutError(cause?: unknown): RequestTimeoutError {
  return new RequestTimeoutError('sandbox failed to reach the requested state before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause })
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

/**
 * The events hub's share of a wait ending at `deadline`: all but the
 * final-read reserve. The hub reads `0` as no deadline, so a spent budget is a
 * timeout here.
 */
function hubWaitBudget(deadline: number | undefined): number {
  if (deadline === undefined) return 0
  const remaining = deadline - Date.now()
  if (remaining <= 0) throw timeoutError()
  return remaining - Math.min(WAIT_FINAL_READ_RESERVE_MS, remaining / 4)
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
  const deadline = waitDeadline(seconds)
  const terminalStates = options.terminalStates ?? DEFAULT_SANDBOX_TERMINAL_STATES
  const effectiveTerminal = states.includes('destroyed') ? terminalStates.filter((s) => s !== 'destroying') : terminalStates
  // What a plain read that confirms an events report may throw on its own.
  const confirmedTerminal = effectiveTerminal.filter((s) => IRREVERSIBLE_STATES.has(s))
  // One target is held with `wait=`; `creating` has no single wire status to hold.
  const single = new Set(states).size === 1 ? states[0] : undefined
  const waitTarget = single === 'creating' ? undefined : single
  // A wait for `destroyed` alone holds its long polls with `wait_exact=deleted`,
  // and a wait for `stopped` alone with `wait_exact=stopped` once the sandbox
  // was seen `stopping` (waitQueryKey).
  const waitValue = waitQueryState(waitTarget)
  const exact = (): boolean => waitValue !== undefined && waitQueryKey(waitValue, effectiveTerminal, context.current().rawState) === 'wait_exact'
  const remaining = (): number | undefined => deadline === undefined ? undefined : Math.max(0, deadline - Date.now())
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
  const terminalError = (outcome: SandboxReadOutcome): SandboxTerminalStateError =>
    new SandboxTerminalStateError(context.id, outcome.state, { rawState: outcome.rawState || undefined, reason: outcome.reason })
  // A hub report no read confirms, whose state came from the full read
  // `seen`: when that read shows the reported state and wire status, name the
  // server's explanation. `failed` and `lost` share the public `error`;
  // matching the wire status too keeps one's reason from labelling the other.
  const withReason = (error: SandboxTerminalStateError, seen: SandboxReadOutcome): SandboxTerminalStateError => {
    if (error.reason !== undefined || !seen.reason || seen.state !== error.state) return error
    if (error.rawState !== undefined && seen.rawState !== error.rawState) return error
    return new SandboxTerminalStateError(context.id, error.state, { rawState: error.rawState ?? (seen.rawState || undefined), reason: seen.reason })
  }

  // One back-off and last failure for every read of this wait: the events
  // fallback, the hub's probes and the final reserve (readRetry.ts).
  const retry = new ReadRetry(context.closed)
  // One spacing for every read of this wait the server answers at once: 200 ms,
  // doubling up to 2 s while the state stays the same.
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
      // After a failed read (this loop's or an earlier probe's), the back-off
      // or the server's retry hint, within the deadline.
      await retry.pause(deadline, notBefore)
      const budget = remaining()
      if (budget !== undefined && budget <= 0) throw timeoutError(retry.lastError)
      const pollStarted = Date.now()
      let outcome: SandboxReadOutcome
      try {
        outcome = await read(Math.min(WAIT_FOR_STATE_SLICE_MS, Math.ceil(budget ?? WAIT_FOR_STATE_SLICE_MS)), waitTarget)
      } catch (error) {
        if (retry.note(error)) {
          notBefore = pollStarted + spacing.intervalMs
          continue
        }
        if (retry.lastError !== undefined && error instanceof RequestTimeoutError && error.source === 'SDK') throw timeoutError(retry.lastError)
        throw error
      }
      retry.succeeded()
      if (states.some((target) => target === outcome.state)) return
      if (effectiveTerminal.includes(outcome.state)) throw terminalError(outcome)
      const pause = Math.min(spacing.observe(outcome.rawState || outcome.state, Date.now() - pollStarted), remaining() ?? Infinity)
      if (pause > 0) await sleep(pause)
    }
  }

  if (context.hub?.enabled) {
    // When the latest successful and the latest failed poll began: the next
    // poll keeps the spacing after either.
    let lastPollStart: number | undefined
    let failedPollStart: number | undefined
    let refreshedByPoll = false
    const hubBudget = hubWaitBudget(deadline)
    // Where the hub's share ends: its probes hold no long poll past it, so
    // none still runs when the reserve starts reading.
    const hubDeadline = deadline === undefined ? undefined : Date.now() + hubBudget
    // Aborted once the hub's wait settles: an early probe still pausing on a
    // retry hint then stops without reading for a wait that is over.
    const hubSettled = new AbortController()
    const sandboxPollFn = async (): Promise<WaitOutcome> => {
      if (lastPollStart !== undefined) {
        const pause = Math.min(spacing.intervalMs - (Date.now() - lastPollStart), remaining() ?? Infinity)
        if (pause > 0) await sleep(pause)
      }
      // A failed read (a probe's or the fallback's) holds the next one back by
      // its back-off or the server's retry hint, and by the spacing.
      await retry.pause(hubDeadline ?? deadline, failedPollStart === undefined ? undefined : failedPollStart + spacing.intervalMs, hubSettled.signal)
      // The hub ignores a probe whose waiter has settled.
      if (hubSettled.signal.aborted) throw timeoutError(retry.lastError)
      const budget = remaining()
      if (budget !== undefined && budget <= 0) throw timeoutError(retry.lastError)
      const held = budget === undefined || hubDeadline === undefined ? budget : Math.max(1, Math.min(budget, hubDeadline - Date.now()))
      // The read itself (its slack included) ends with the hub's share.
      let result: SandboxReadOutcome
      const pollStarted = Date.now()
      try {
        result = await read(Math.min(WAIT_FOR_STATE_SLICE_MS, Math.ceil(held ?? WAIT_FOR_STATE_SLICE_MS)), waitTarget, hubDeadline ?? deadline)
      } catch (error) {
        // A failed read schedules the next one and is the wait's timeout cause
        // if nothing later fails; a probe that outlived its wait records nothing.
        if (!hubSettled.signal.aborted) {
          retry.probeFailed(error)
          failedPollStart = pollStarted
        }
        throw error
      }
      retry.succeeded()
      lastPollStart = pollStarted
      spacing.observe(result.rawState || result.state, Date.now() - pollStarted)
      refreshedByPoll = true
      return result
    }
    let resolved: WaitOutcome | undefined
    try {
      resolved = await context.hub.wait(context.id, targetPredicate(new Set<SandboxState>(states), new Set(effectiveTerminal)), {
        timeout: hubBudget,
        regionHint: context.region !== undefined && strip(context.region).toLowerCase() === 'local' ? undefined : context.region,
        sandboxPollFn,
        onObserved: (outcome) => { refreshedByPoll = false; context.observe(outcome) },
        readRetry: retry,
      }).finally(() => { hubSettled.abort() })
    } catch (error) {
      if (options.missingIsDestroyed && error instanceof NotFoundError) {
        context.observe(destroyedOutcome(context))
        return
      }
      if (deadline !== undefined && error instanceof RequestTimeoutError && error.source === 'SDK') {
        // The events stream decided nothing within its share of the budget (a
        // stream that sends no transitions decides only at its reconcile). The
        // reserve left is read from the server, under the same deadline, so a
        // wait never runs out on the stream alone. A server's 408 is not this
        // wait running out.
        try {
          // The spacing after the latest poll, failed or not.
          await pollForState(failedPollStart === undefined || (lastPollStart !== undefined && lastPollStart > failedPollStart) ? lastPollStart : failedPollStart)
        } catch (readError) {
          // What the read decided (a 404 outside a delete: the sandbox is
          // gone), the wait's own deadline, or a credential the API refuses
          // (final for the hub's own probe too), stands. Any other failed read,
          // a server's 408 included, does not replace the wait running out; it
          // is kept as the cause.
          if (
            readError instanceof SandboxTerminalStateError || readError instanceof NotFoundError
            || (readError instanceof RequestTimeoutError && readError.source === 'SDK')
            || readError instanceof AuthenticationError || readError instanceof ForbiddenError
            || readError instanceof ClientClosedError
          ) throw readError
          if (readError instanceof DaytonaError) throw new RequestTimeoutError(error.message, { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause: readError })
          throw readError
        }
        return
      }
      if (!(error instanceof SandboxTerminalStateError)) throw error
      // What the handle last read, before the report overwrites it.
      const seen = context.current()
      // The report's error message, verbatim (none clears the handle's).
      context.observe({ state: error.state, rawState: error.rawState ?? '', reason: error.reason })
      // A terminal state the hub reports may be one it held before this
      // request's frames arrived (an `error` from an earlier wait, while a
      // DELETE already moves the sandbox on): one read confirms it, and the
      // read decides. No read is possible once the budget is spent, when the
      // state already came from a full read, or for `destroyed`.
      const budget = remaining()
      const confirm = options.confirmHeld === true && isHeldRejection(error)
      // Nothing read can confirm the reported state any more.
      if (confirm && !refreshedByPoll && error.state !== 'destroyed' && budget !== undefined && budget <= 0) throw timeoutError(retry.lastError)
      if (refreshedByPoll || error.state === 'destroyed' || (budget !== undefined && budget <= 0)) throw refreshedByPoll ? withReason(error, seen) : error
      let outcome: SandboxReadOutcome
      const confirmReadStart = Date.now()
      try {
        outcome = await read(budget === undefined ? undefined : Math.min(Math.ceil(budget), MAX_TIMER_DELAY_MS))
      } catch (refreshError) {
        // The terminal outcome takes precedence over a failed metadata read,
        // unless the wait confirms what the hub reports: then a transient
        // failure leaves it to the long-poll reads (after its back-off and the
        // spacing), and any other is thrown as itself.
        if (!(refreshError instanceof DaytonaError)) throw refreshError
        if (!confirm) throw error
        if (!retry.note(refreshError)) throw refreshError
        await pollForState(confirmReadStart)
        return
      }
      if (states.some((target) => target === outcome.state)) return
      if (confirmedTerminal.includes(outcome.state)) throw terminalError(outcome)
      // Anything else, the state before the operation included (the hub may
      // hold it from an earlier wait, and the read may lag as well): the
      // long-poll reads that follow decide, under the same deadline. They are
      // no proof against a lagging row: a loose `wait=running` still answers
      // `stopped` at once. The read sets their spacing, which the first long
      // poll keeps.
      spacing.observe(outcome.rawState || outcome.state, Date.now() - confirmReadStart)
      await pollForState(confirmReadStart)
      return
    }
    if (resolved !== undefined) {
      context.observe(resolved)
      // An events frame carries the state and the error message, and no read
      // follows it: other fields that move on a transition (`spotEvictedAt`,
      // lifecycle-policy deadlines, the activity clock) stay as of the last
      // read. A macOS start or resume changes the boot mode and the
      // reservation, which no response carries: those waits fill them in with one read
      // within the same budget. A destroyed sandbox has nothing to fill in.
      // The target was observed, so neither a spent budget nor a failed read
      // turns that success into an error.
      // A target the hub held when the wait registered may be from before the
      // operation: with `confirmHeld` a read decides it.
      const confirm = options.confirmHeld === true && resolved.held === true
      if (refreshedByPoll || resolved.state === 'destroyed') return
      if (!confirm && options.readAfterTarget?.() !== true) return
      const budget = remaining()
      if (budget !== undefined && budget <= 0) {
        if (confirm) throw timeoutError(retry.lastError)
        return
      }
      let outcome: SandboxReadOutcome
      const readStart = Date.now()
      try {
        outcome = await read(budget === undefined ? undefined : Math.min(Math.ceil(budget), MAX_TIMER_DELAY_MS))
      } catch (error) {
        if (!(error instanceof DaytonaError)) throw error
        if (!confirm) return
        // The reported target is unconfirmed: the long-poll reads decide,
        // after this failure's back-off and the spacing.
        if (!retry.note(error)) throw error
        await pollForState(readStart)
        return
      }
      // The read the handle now carries decides: a lifecycle wait never
      // returns a handle outside its targets. A terminal state no lag can show
      // throws; any other state (a read behind the event, the state before the
      // operation, or a later transition) polls on under the same deadline,
      // and the long-poll reads decide (a loose `wait=running` still answers
      // `stopped` at once, so they are no proof against a lagging row).
      if (states.some((target) => target === outcome.state)) return
      if (confirmedTerminal.includes(outcome.state)) throw terminalError(outcome)
      spacing.observe(outcome.rawState || outcome.state, Date.now() - readStart)
      await pollForState(readStart)
      return
    }
  }

  await pollForState()
}
