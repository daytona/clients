/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/*
 * A sandbox's process exit action (`/sandboxes/{id}/process-exit-action`).
 *
 * Internal: not part of the public surface until the platform enables process
 * exit actions. The calls take the sandbox's API transport and id instead of
 * being `Sandbox` methods.
 */

import type { AxiosInstance } from 'axios'
import type * as api from './gen/api-types.js'
import { createDaytonaError } from './errors/DaytonaError.js'
import { ProcessExitActionKind as KINDS, ProcessExitActionStatus as STATUSES } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { MAX_INT32, badRequest, headerText, optionKeys, snapshotOptions } from './options.js'
import { pathSegment } from './pathSegment.js'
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

/** Options of `createProcessExitAction()`. */
export interface CreateProcessExitActionOptions {
  /** The id of a process running in the sandbox (`ProcessInfo.pid` of a started process). */
  readonly pid: number
  readonly action: ProcessExitActionKind
  /** Whole seconds to wait after the process exits before the action runs, 0 to 86400; default 0. */
  readonly delaySeconds?: number
}

/** Options of `cancelProcessExitAction()`. */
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

function requireApi(api: AxiosInstance | undefined): AxiosInstance {
  if (!api) throw createDaytonaError('API is not available for this sandbox', 400, 'UNSUPPORTED_OPERATION', 'SDK')
  return api
}

/**
 * Delete, stop or pause the sandbox when one of its processes exits
 * (`POST /sandboxes/{id}/process-exit-action`).
 *
 * `pid` is the id of a process running in the sandbox (`ProcessInfo.pid` of
 * a started process); `delaySeconds` waits that many whole seconds (0 to
 * 86400) after it exits before the action runs. The action is armed with
 * the client's credential, from outside the sandbox: nothing is placed
 * inside it. A `delete` action also needs the permission to delete the
 * sandbox. `stop` and `pause` need a persistent sandbox (`pause`: Linux,
 * without volumes); on a sandbox with zero data retention they throw
 * `FeatureNotEnabledError`.
 *
 * A sandbox holds one process exit action at a time: arming another throws
 * `ConflictError` (cancel the current one first). The sandbox must be
 * running; one that is not, or that does not support process exit actions
 * yet, throws `ConflictError` too. A sandbox class without them (macOS), or
 * `pause` outside Linux, throws `NotSupportedForClassError`, and a `pid`
 * that is not a running process throws `BadRequestError`. The process is
 * tracked by its identity, not its number: a later process that reuses the
 * pid does not keep the action from firing. After `ServiceUnavailableError`
 * the action may have been armed anyway: read it with
 * `getProcessExitAction()` before arming again. @internal
 */
export async function createProcessExitAction(
  api: AxiosInstance | undefined,
  sandboxId: string,
  options: CreateProcessExitActionOptions,
): Promise<ProcessExitAction> {
  const body = processExitActionBody(options)
  const transport = requireApi(api)
  const response = await transport.post<unknown>(`/sandboxes/${pathSegment(sandboxId, 'sandbox id')}/process-exit-action`, body)
  return parseProcessExitAction(response.data)
}

/**
 * Read the sandbox's process exit action (`GET /sandboxes/{id}/process-exit-action`).
 * `status` is `unset` when none is armed, `armed` while the process runs or
 * its delay has not elapsed, and `fired` once the action is being run. @internal
 */
export async function getProcessExitAction(api: AxiosInstance | undefined, sandboxId: string): Promise<ProcessExitAction> {
  const transport = requireApi(api)
  const response = await transport.get<unknown>(`/sandboxes/${pathSegment(sandboxId, 'sandbox id')}/process-exit-action`)
  return parseProcessExitAction(response.data)
}

/**
 * Cancel the sandbox's process exit action before it fires
 * (`DELETE /sandboxes/{id}/process-exit-action`).
 *
 * Without `ifMatch` (omitted or `null`), the armed action is read first and
 * cancelled; none armed throws `NotFoundError`. The read needs
 * `read:sandboxes` too. With `ifMatch`, the action's `id` (from
 * `createProcessExitAction()` or `getProcessExitAction()`), only that action
 * is cancelled: another one armed since throws `PreconditionFailedError`
 * (`STALE_PROCESS_EXIT_ACTION`) and stays armed, which can also happen
 * without `ifMatch` when another action is armed between the read and the
 * cancel. `ifMatch` must be a non-empty string of printable ASCII without
 * leading or trailing spaces, or it throws `BadRequestError` before any
 * request; the API answers any other id that is not an action id with
 * `BadRequestError`.
 *
 * None armed throws `NotFoundError`; one that has already fired throws
 * `ConflictError`. Cancelling a `delete` action, or one without `createdAt`,
 * also needs the permission to delete the sandbox. @internal
 */
export async function cancelProcessExitAction(
  api: AxiosInstance | undefined,
  sandboxId: string,
  options: CancelProcessExitActionOptions = {},
): Promise<void> {
  let ifMatch = cancelIfMatch(options)
  const transport = requireApi(api)
  if (ifMatch === undefined) {
    const current = await getProcessExitAction(transport, sandboxId)
    if (current.status === 'unset') throw createDaytonaError('the sandbox has no process exit action', 404, 'NOT_FOUND', 'SDK')
    ifMatch = readIfMatch(current.id)
  }
  await transport.delete(`/sandboxes/${pathSegment(sandboxId, 'sandbox id')}/process-exit-action`, {
    headers: { 'If-Match': ifMatch },
  })
}
