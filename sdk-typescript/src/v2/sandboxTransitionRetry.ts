/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ClientClosedError, DaytonaError } from './errors/DaytonaError.js'
import { MAX_TIMER_DELAY_MS } from './options.js'

interface TransitionRetryOptions {
  readonly ensureOpen?: () => void
  /** Aborted when the client closes: ends a backoff pause at once. */
  readonly closed?: AbortSignal
  readonly deadline?: number
}

/** A client-closable retry pause, including hints longer than one timer. @internal */
export async function pauseRetry(ms: number, closed: AbortSignal | undefined): Promise<void> {
  const until = Date.now() + ms
  for (let left = ms; left > 0 && !closed?.aborted; left = until - Date.now()) {
    await pause(Math.min(Math.ceil(left), MAX_TIMER_DELAY_MS), closed)
  }
}

function pause(ms: number, closed: AbortSignal | undefined): Promise<void> {
  return new Promise<void>((resolve) => {
    if (closed?.aborted) return resolve()
    const done = (): void => { clearTimeout(timer); closed?.removeEventListener('abort', done); resolve() }
    const timer = setTimeout(done, ms)
    closed?.addEventListener('abort', done, { once: true })
  })
}

/**
 * Retry only a request refused with `SANDBOX_TRANSITION_IN_PROGRESS`: fork
 * while the source sandbox is still starting, stopping or pausing; image
 * capture while it is still starting (Linux, Windows) or stopping (macOS);
 * snapshot creation while it is still starting; and image or snapshot deletion
 * when the API sends that code
 * because the only sandboxes still referencing the artifact are being deleted.
 * Every other refusal, a plain `CONFLICT` included, is thrown at once. An
 * accepted request is never replayed.
 */
export async function retrySandboxTransition<T>(
  attempt: () => Promise<T>,
  options: TransitionRetryOptions = {},
): Promise<T> {
  const deadline = Math.min(Date.now() + 30_000, options.deadline ?? Infinity)
  for (;;) {
    options.ensureOpen?.()
    try {
      return await attempt()
    } catch (error) {
      if (!(error instanceof DaytonaError) || error.code !== 'SANDBOX_TRANSITION_IN_PROGRESS') throw error
      options.ensureOpen?.()
      const delay = Math.min(5, Math.max(1, error.retryAfterSeconds ?? 1)) * 1000
      // A retry the window cannot admit after the full pause is not worth waiting for.
      if (deadline - Date.now() <= delay) throw error
      await pauseRetry(delay, options.closed)
      options.ensureOpen?.()
      if (options.closed?.aborted) throw new ClientClosedError()
      // A late wake-up past the window admits no further attempt.
      if (Date.now() >= deadline) throw error
    }
  }
}
