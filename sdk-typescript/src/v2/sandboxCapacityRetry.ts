/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosInstance } from 'axios'
import { ClientClosedError, DaytonaError } from './errors/DaytonaError.js'
import { closedSignalOf, ensureOpenOf } from './http.js'
import { waitDeadline } from './options.js'
import { retryAfterHintMs } from './readRetry.js'
import { pauseRetry } from './sandboxTransitionRetry.js'

/** Refused attempts and pauses consume readiness; an accepted POST does not. @internal */
export class SandboxCapacityBudget {
  private retryTimeMs = 0
  private readinessDeadline: number | undefined

  constructor(private readonly seconds: number, private readonly mode: 'create' | 'lifecycle' = 'lifecycle') {}

  remainingSeconds(): number {
    return waitDeadline(this.seconds) === undefined ? 0 : Math.max(0, this.seconds - this.retryTimeMs / 1000)
  }

  get deadline(): number | undefined {
    return this.readinessDeadline
  }

  async submit<T>(api: AxiosInstance, attempt: () => Promise<T>): Promise<T> {
    let firstAttemptAt: number | undefined
    let retryDeadline: number | undefined
    let backoffMs = 1000
    const ensureOpen = ensureOpenOf(api)
    const closed = closedSignalOf(api)
    for (;;) {
      ensureOpen?.()
      const attemptAt = Date.now()
      if (firstAttemptAt === undefined) {
        firstAttemptAt = attemptAt
        retryDeadline = this.mode === 'create' && this.seconds === 0 ? firstAttemptAt : waitDeadline(this.seconds, firstAttemptAt)
      }
      try {
        // The budget admits attempts; it never cancels an admitted request.
        const result = await attempt()
        this.retryTimeMs = attemptAt - firstAttemptAt
        this.readinessDeadline = waitDeadline(this.seconds, Date.now() - this.retryTimeMs)
        return result
      } catch (error) {
        if (!(error instanceof DaytonaError) ||
          !(error.statusCode === 503 || (error.statusCode === 429 && error.code !== 'LIMIT_EXCEEDED'))) throw error
        ensureOpen?.()
        const delayMs = retryAfterHintMs(error) ?? backoffMs
        if (retryDeadline !== undefined && retryDeadline - Date.now() <= delayMs) throw error
        await pauseRetry(delayMs, closed)
        ensureOpen?.()
        if (closed?.aborted) throw new ClientClosedError()
        if (retryDeadline !== undefined && Date.now() >= retryDeadline) throw error
        backoffMs = Math.min(backoffMs * 2, 10_000)
      }
    }
  }
}
