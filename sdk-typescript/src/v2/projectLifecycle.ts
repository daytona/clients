/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { LifecycleAction, TimeoutSource } from './gen/api-enums.js'
import type * as wire from './gen/api.js'
import { deepFrozen } from './frozen.js'
import { knownOrUnknown } from './knownValue.js'
import { assertKnownOptions, badRequest, optionKeys } from './options.js'
import { checkResponse, nested } from './responseFields.js'
import type { ResponseFields } from './responseFields.js'
import type {
  EffectiveLifecyclePolicy, GetProjectLifecyclePolicyOptions, PersistentLifecycleDefaults, ProjectLifecyclePolicy,
  UpdateEphemeralLifecycleDefaults, UpdatePersistentLifecycleDefaults, UpdateProjectLifecyclePolicyOptions,
} from './projectLifecycleTypes.js'

type Schemas = wire.components['schemas']
type PersistentWire = Schemas['PersistentLifecycleDefaults']
type EffectiveWire = Schemas['EffectiveLifecyclePolicy']

export const PROJECT_LIFECYCLE_GET_KEYS = optionKeys<GetProjectLifecyclePolicyOptions>()({ projectId: true })
export const PROJECT_LIFECYCLE_UPDATE_KEYS = optionKeys<UpdateProjectLifecyclePolicyOptions>()({ projectId: true, ephemeral: true, persistent: true })
const EPHEMERAL_KEYS = optionKeys<UpdateEphemeralLifecycleDefaults>()({ timeoutSeconds: true, idleTimeoutSeconds: true })
const PERSISTENT_KEYS = optionKeys<UpdatePersistentLifecycleDefaults>()({
  timeoutSeconds: true, idleTimeoutSeconds: true, onTimeout: true, onIdleTimeout: true, wakeOnRequest: true,
})

const EPHEMERAL: ResponseFields = { timeout_seconds: 'integer|null', idle_timeout_seconds: 'integer|null' }
const PERSISTENT: ResponseFields = {
  ...EPHEMERAL, on_timeout: 'string|null', on_idle_timeout: 'string|null', wake_on_request: 'boolean',
}
const EFFECTIVE: ResponseFields = { ...PERSISTENT, timeout_source: 'string', timeout_capped: 'boolean' }
const CLASS_POLICIES: ResponseFields = { ephemeral: nested(EFFECTIVE), persistent: nested(EFFECTIVE) }
const PROJECT_POLICY: ResponseFields = {
  policy: nested({ ephemeral: nested(EPHEMERAL), persistent: nested(PERSISTENT) }),
  effective: nested({ linux: nested(CLASS_POLICIES), macos: nested(CLASS_POLICIES) }),
}

function persistentDefaults(data: PersistentWire): PersistentLifecycleDefaults {
  return {
    timeoutSeconds: data.timeout_seconds ?? undefined,
    idleTimeoutSeconds: data.idle_timeout_seconds ?? undefined,
    onTimeout: data.on_timeout == null ? undefined : knownOrUnknown(data.on_timeout, LifecycleAction),
    rawOnTimeout: data.on_timeout ?? undefined,
    onIdleTimeout: data.on_idle_timeout == null ? undefined : knownOrUnknown(data.on_idle_timeout, LifecycleAction),
    rawOnIdleTimeout: data.on_idle_timeout ?? undefined,
    wakeOnRequest: data.wake_on_request,
  }
}

function effectivePolicy(data: EffectiveWire): EffectiveLifecyclePolicy {
  return {
    ...persistentDefaults(data),
    timeoutSource: knownOrUnknown(data.timeout_source, TimeoutSource),
    rawTimeoutSource: data.timeout_source,
    timeoutCapped: data.timeout_capped,
  }
}

export function projectLifecyclePolicy(value: unknown): ProjectLifecyclePolicy {
  const data = checkResponse<Schemas['ProjectLifecyclePolicy']>(value, PROJECT_POLICY, 'project lifecycle policy')
  return deepFrozen({
    defaults: {
      ephemeral: {
        timeoutSeconds: data.policy.ephemeral.timeout_seconds ?? undefined,
        idleTimeoutSeconds: data.policy.ephemeral.idle_timeout_seconds ?? undefined,
      },
      persistent: persistentDefaults(data.policy.persistent),
    },
    effective: {
      linux: { ephemeral: effectivePolicy(data.effective.linux.ephemeral), persistent: effectivePolicy(data.effective.linux.persistent) },
      macos: { ephemeral: effectivePolicy(data.effective.macos.ephemeral), persistent: effectivePolicy(data.effective.macos.persistent) },
    },
  })
}

function replacementBlock(block: UpdatePersistentLifecycleDefaults, persistent: boolean): Partial<Schemas['UpdatePersistentLifecycleDefaults']> {
  assertKnownOptions(persistent ? 'UpdatePersistentLifecycleDefaults' : 'UpdateEphemeralLifecycleDefaults', block, persistent ? PERSISTENT_KEYS : EPHEMERAL_KEYS)
  for (const field of ['timeoutSeconds', 'idleTimeoutSeconds'] as const) {
    const value = block[field]
    if (value != null && !Number.isSafeInteger(value)) throw badRequest(`${field} must be a safe integer number of seconds`)
  }
  for (const field of ['onTimeout', 'onIdleTimeout'] as const) {
    const value = block[field]
    if (value != null && !LifecycleAction.some((action) => action === value)) throw badRequest(`${field} must be one of: ${LifecycleAction.join(', ')}`)
  }
  if (block.wakeOnRequest != null && typeof block.wakeOnRequest !== 'boolean') throw badRequest('wakeOnRequest must be a boolean')
  return {
    timeout_seconds: block.timeoutSeconds,
    idle_timeout_seconds: block.idleTimeoutSeconds,
    on_timeout: block.onTimeout,
    on_idle_timeout: block.onIdleTimeout,
    wake_on_request: block.wakeOnRequest,
  }
}

// The generator makes default:null properties required; PATCH accepts their omission.
export function projectLifecycleBody(options: UpdateProjectLifecyclePolicyOptions): {
  readonly ephemeral?: Partial<Schemas['UpdateEphemeralLifecycleDefaults']> | null
  readonly persistent?: Partial<Schemas['UpdatePersistentLifecycleDefaults']> | null
} {
  return {
    ephemeral: options.ephemeral == null ? options.ephemeral : replacementBlock(options.ephemeral, false),
    persistent: options.persistent == null ? options.persistent : replacementBlock(options.persistent, true),
  }
}
