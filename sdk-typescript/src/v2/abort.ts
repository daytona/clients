/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * The caller `signal` of commands, code runs and git remote calls (internal).
 * An aborted call rejects with the signal's reason, as `fetch` does: a
 * `DOMException` named `AbortError` for a plain `abort()`.
 */

import { badRequest } from './options.js'

/** Whether `value` is an `AbortSignal`, including one from another realm. */
export function isAbortSignalLike(value: unknown): value is AbortSignal {
  const candidate = value as { aborted?: unknown; addEventListener?: unknown; removeEventListener?: unknown } | null
  return typeof candidate === 'object' && candidate !== null && typeof candidate.aborted === 'boolean'
    && typeof candidate.addEventListener === 'function' && typeof candidate.removeEventListener === 'function'
}

/** A call's `signal`, checked before any request: `BadRequestError` unless omitted or an `AbortSignal`. */
export function callSignal(signal: unknown): AbortSignal | undefined {
  if (signal === undefined) return undefined
  if (!isAbortSignalLike(signal)) throw badRequest('signal must be an AbortSignal')
  return signal
}

/** What an aborted call rejects with: the signal's reason, or an `AbortError`. */
export function abortReason(signal: AbortSignal): Error {
  const reason: unknown = signal.reason
  return reason instanceof Error ? reason : new DOMException('This operation was aborted', 'AbortError')
}

export function throwIfAborted(signal: AbortSignal | undefined): void {
  if (signal?.aborted) throw abortReason(signal)
}

/** `error`, or the abort reason once `signal` has aborted (an aborted request fails with a transport error). */
export function abortAware(error: unknown, signal: AbortSignal | undefined): unknown {
  return signal?.aborted ? abortReason(signal) : error
}
