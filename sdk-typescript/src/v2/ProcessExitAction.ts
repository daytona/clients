/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type * as api from './gen/api-types.js'
import { ProcessExitActionKind as KINDS, ProcessExitActionStatus as STATUSES } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { MAX_INT32, badRequest, headerText, optionKeys, snapshotOptions } from './options.js'
import { checkResponse } from './responseFields.js'
import type { ResponseFields } from './responseFields.js'

/** What a process exit action does to the sandbox once the process exits. */
export type ProcessExitActionKind = 'delete' | 'stop' | 'pause'

/**
 * `unset`: nothing is armed. `armed`: the process runs, or it has exited and
 * the delay has not elapsed yet. `fired`: the process exited and the delay
 * elapsed; the action is being run. `unknown`: a status this release does not
 * know (the wire value is on `rawStatus`).
 */
export type ProcessExitActionStatus = 'unset' | 'armed' | 'fired' | 'unknown'

/** Options of `sandbox.createProcessExitAction()`. */
export interface CreateProcessExitActionOptions {
  /** The id of a process running in the sandbox (`ProcessInfo.pid` of a started process). */
  readonly pid: number
  readonly action: ProcessExitActionKind
  /** Whole seconds to wait after the process exits before the action runs, 0 to 86400; default 0. */
  readonly delaySeconds?: number
}

/** Options of `sandbox.cancelProcessExitAction()`. */
export interface CancelProcessExitActionOptions {
  /**
   * The `id` of the action to cancel: only that action is cancelled, and
   * another one armed since is refused (`PreconditionFailedError`). Omitted
   * or `null`, the armed action is read first and cancelled.
   */
  readonly ifMatch?: string | null
}

/**
 * A sandbox's process exit action. Every field but `status` / `rawStatus` is
 * absent when `status` is `unset`.
 */
export interface ProcessExitAction {
  readonly status: ProcessExitActionStatus
  readonly rawStatus: string
  /** Pass it as `ifMatch` to `cancelProcessExitAction()`. */
  readonly id?: string
  readonly pid?: number
  readonly action?: ProcessExitActionKind | 'unknown'
  readonly rawAction?: string
  readonly delaySeconds?: number
  /** RFC 3339; absent for an action armed in another sandbox whose memory this one was restored from. */
  readonly createdAt?: string
}

/** The longest delay between the process's exit and the action (24 hours). @internal */
export const MAX_DELAY_SECONDS = 86_400

const CANCEL_KEYS = optionKeys<CancelProcessExitActionOptions>()({ ifMatch: true })
const CREATE_KEYS = optionKeys<CreateProcessExitActionOptions>()({ pid: true, action: true, delaySeconds: true })
const RESPONSE: ResponseFields = {
  id: 'string?',
  pid: 'int32?',
  action: 'string?',
  delay_seconds: 'integer?',
  status: 'string',
  created_at: 'timestamp?',
}

// Every field but `status` is null when nothing is armed.
const UNSET_EMPTY = ['id', 'pid', 'action', 'delay_seconds', 'created_at'] as const

/** The create request body, checked before any request. @internal */
export function processExitActionBody(options: CreateProcessExitActionOptions): api.CreateSandboxProcessExitActionRequest {
  const snapshot = snapshotOptions('CreateProcessExitActionOptions', options, CREATE_KEYS)
  if (snapshot === undefined) throw badRequest('CreateProcessExitActionOptions must be an options object, got undefined')
  const { pid, action, delaySeconds = 0 } = snapshot
  if (typeof pid !== 'number' || !Number.isInteger(pid) || pid < 1 || pid > MAX_INT32) {
    throw badRequest(`pid must be a process id, an integer from 1 to ${MAX_INT32}`)
  }
  const kind = typeof action === 'string' ? knownOrUnknown(action, KINDS) : 'unknown'
  if (kind === 'unknown') throw badRequest("action must be 'delete', 'stop' or 'pause'")
  if (typeof delaySeconds !== 'number' || !Number.isInteger(delaySeconds) || delaySeconds < 0 || delaySeconds > MAX_DELAY_SECONDS) {
    throw badRequest(`delaySeconds must be a whole number of seconds from 0 to ${MAX_DELAY_SECONDS}`)
  }
  return { pid, action: kind, delay_seconds: delaySeconds }
}

/** The `If-Match` a cancel sends, or `undefined` to read the armed action's id; checked before any request. @internal */
export function cancelIfMatch(options: CancelProcessExitActionOptions): string | undefined {
  const ifMatch = snapshotOptions('CancelProcessExitActionOptions', options, CANCEL_KEYS)?.ifMatch
  if (ifMatch === undefined || ifMatch === null) return undefined
  if (typeof ifMatch !== 'string' || ifMatch.length === 0) {
    throw badRequest('ifMatch must be a non-empty string (the id of the process exit action)')
  }
  return headerText(ifMatch, 'ifMatch')
}

/**
 * The `id` of the armed action a cancel read, as its `If-Match`: an id that
 * is not a header value (empty, not printable ASCII, padded) breaks the
 * contract and is refused before the cancel is sent. @internal
 */
export function readIfMatch(id: string | undefined): string {
  try {
    return headerText(id ?? '', 'id')
  } catch {
    throw badRequest('process exit action response has an id that cannot be sent as If-Match')
  }
}

/** The public model of a process exit action response body. @internal */
export function parseProcessExitAction(data: unknown): ProcessExitAction {
  const wire = checkResponse<api.SandboxProcessExitAction>(data, RESPONSE, 'process exit action')
  if (wire.status === 'unset') {
    const populated = UNSET_EMPTY.find((name) => wire[name] != null)
    if (populated !== undefined) throw badRequest(`process exit action response has status unset with a ${populated}`)
  }
  const delaySeconds = wire.delay_seconds ?? undefined
  if (delaySeconds !== undefined && delaySeconds < 0) {
    throw badRequest('process exit action response has a delay_seconds below zero')
  }
  const action = wire.action ?? undefined
  return Object.freeze({
    status: knownOrUnknown(wire.status, STATUSES),
    rawStatus: wire.status,
    ...(wire.id != null && { id: wire.id }),
    ...(wire.pid != null && { pid: wire.pid }),
    ...(action !== undefined && { action: knownOrUnknown(action, KINDS), rawAction: action }),
    ...(delaySeconds !== undefined && { delaySeconds }),
    ...(wire.created_at != null && { createdAt: wire.created_at }),
  })
}
