/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * The caller `signal` of commands, code runs and git remote calls (internal).
 * An aborted call rejects with the SDK's cancellation error: `DaytonaError`
 * with `statusCode` 499, `code` `REQUEST_CANCELLED`, `source` `SDK` (the code
 * and status of `TransferCancelledError`), with the signal's reason as its
 * `cause`.
 */

import { createDaytonaError, type DaytonaError } from './errors/DaytonaError.js'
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

/** The error an aborted `what` (e.g. `'process run'`) rejects with. */
export function cancelledError(signal: AbortSignal, what: string): DaytonaError {
  return createDaytonaError(`${what} cancelled`, 499, 'REQUEST_CANCELLED', 'SDK', { cause: signal.reason })
}

export function throwIfAborted(signal: AbortSignal | undefined, what: string): void {
  if (signal?.aborted) throw cancelledError(signal, what)
}

/**
 * `error`, or `what`'s cancellation error once `signal` has aborted: an
 * aborted request fails with a transport error, and a step of the call (a
 * wait inside a run) with its own cancellation error.
 */
export function abortAware(error: unknown, signal: AbortSignal | undefined, what: string): unknown {
  return signal?.aborted ? cancelledError(signal, what) : error
}
