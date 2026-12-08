/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type * as api from './gen/api-types.js'
import { ProcessExitActionKind as KINDS, ProcessExitActionStatus as STATUSES } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { MAX_INT32, badRequest, optionKeys, snapshotOptions } from './options.js'
import { checkResponse } from './responseFields.js'
import type { ResponseFields } from './responseFields.js'

/** Options for arming an action when a running process exits. */
export interface CreateProcessExitActionOptions {
  readonly pid: number
  readonly action: 'delete' | 'stop' | 'pause'
  /** Whole seconds after exit; defaults to zero. */
  readonly delaySeconds?: number
}

/** The sandbox's process exit action, or `status: 'unset'` if absent. */
export interface ProcessExitAction {
  /** Pass this id as `ifMatch` to cancel an armed action. */
  readonly id?: string
  readonly pid?: number
  readonly action?: CreateProcessExitActionOptions['action'] | 'unknown'
  readonly delaySeconds?: number
  readonly status: 'unset' | 'armed' | 'fired' | 'unknown'
  /** RFC 3339; may be absent for an action restored from another sandbox's memory. */
  readonly createdAt?: string
  readonly rawAction?: string
  readonly rawStatus: string
}

const CREATE_KEYS = optionKeys<CreateProcessExitActionOptions>()({ pid: true, action: true, delaySeconds: true })
const RESPONSE: ResponseFields = {
  id: 'string?', pid: 'int32?', action: 'string?', delay_seconds: 'integer?', status: 'string', created_at: 'timestamp?',
}

/** @internal */
export function processExitActionBody(options: CreateProcessExitActionOptions): api.CreateSandboxProcessExitActionRequest {
  const { pid, action, delaySeconds = 0 } = snapshotOptions('CreateProcessExitActionOptions', options, CREATE_KEYS) ?? {}
  if (pid === undefined || !Number.isInteger(pid) || pid < -MAX_INT32 - 1 || pid > MAX_INT32) {
    throw badRequest('pid must be a signed 32-bit integer')
  }
  if (action === undefined || !KINDS.includes(action)) {
    throw badRequest('action must be delete, stop or pause')
  }
  if (!Number.isInteger(delaySeconds) || delaySeconds < 0 || delaySeconds > 86_400) {
    throw badRequest('delaySeconds must be an integer between 0 and 86400')
  }
  return delaySeconds === 0 ? { pid, action } : { pid, action, delay_seconds: delaySeconds }
}

/** @internal Parse the untrusted HTTP response into the public model. */
export function parseProcessExitAction(response: { readonly data: unknown }): ProcessExitAction {
  const wire = checkResponse<api.SandboxProcessExitAction>(response.data, RESPONSE, 'process exit action')
  const { action, status, delay_seconds: delaySeconds } = wire
  // An int64 at the top of its range rounds to 2^63 as a JS number.
  if (delaySeconds != null && (delaySeconds < 0 || delaySeconds > 2 ** 63)) {
    throw badRequest('response field delay_seconds must be a non-negative int64')
  }
  return Object.freeze({
    id: wire.id ?? undefined,
    pid: wire.pid ?? undefined,
    action: action == null ? undefined : knownOrUnknown(action, KINDS),
    rawAction: action ?? undefined,
    delaySeconds: delaySeconds ?? undefined,
    status: knownOrUnknown(status, STATUSES),
    rawStatus: status,
    createdAt: wire.created_at ?? undefined,
  })
}
