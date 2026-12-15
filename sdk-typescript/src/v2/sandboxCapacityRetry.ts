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

/** One budget for capacity admission and readiness; zero disables submission retries only. @internal */
export class SandboxCapacityBudget {
  readonly deadline: number | undefined
  private readonly retryDeadline: number | undefined

  constructor(seconds: number) {
    this.deadline = waitDeadline(seconds)
    this.retryDeadline = seconds === 0 ? Date.now() : this.deadline
  }

  remainingSeconds(): number {
    return this.deadline === undefined ? 0 : Math.max(0, (this.deadline - Date.now()) / 1000)
  }

  async submit<T>(api: AxiosInstance, attempt: () => Promise<T>): Promise<T> {
    let backoffMs = 1000
    const ensureOpen = ensureOpenOf(api)
    const closed = closedSignalOf(api)
    for (;;) {
      ensureOpen?.()
      try {
        // The budget admits attempts; it never cancels an admitted request.
        return await attempt()
      } catch (error) {
        if (!(error instanceof DaytonaError) ||
          !(error.statusCode === 503 || (error.statusCode === 429 && error.code !== 'LIMIT_EXCEEDED'))) throw error
        ensureOpen?.()
        const delayMs = retryAfterHintMs(error) ?? backoffMs
        if (this.retryDeadline !== undefined && this.retryDeadline - Date.now() <= delayMs) throw error
        await pauseRetry(delayMs, closed)
        ensureOpen?.()
        if (closed?.aborted) throw new ClientClosedError()
        if (this.retryDeadline !== undefined && Date.now() >= this.retryDeadline) throw error
        backoffMs = Math.min(backoffMs * 2, 10_000)
      }
    }
  }
}
