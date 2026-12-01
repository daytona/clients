/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { LifecycleAction } from './types.js'

export type TimeoutSource = 'project' | 'platform' | 'none' | 'unknown'
export type ProjectLifecycleAction = LifecycleAction | 'unknown'

export interface EphemeralLifecycleDefaults {
  readonly timeoutSeconds?: number
  readonly idleTimeoutSeconds?: number
}

export interface PersistentLifecycleDefaults extends EphemeralLifecycleDefaults {
  readonly onTimeout?: ProjectLifecycleAction
  readonly rawOnTimeout?: string
  readonly onIdleTimeout?: ProjectLifecycleAction
  readonly rawOnIdleTimeout?: string
  /** Whether incoming traffic resumes the sandbox. */
  readonly wakeOnRequest: boolean
}

export interface EffectiveLifecyclePolicy extends PersistentLifecycleDefaults {
  readonly timeoutSource: TimeoutSource
  readonly rawTimeoutSource: string
  readonly timeoutCapped: boolean
}

export interface ProjectLifecycleDefaults {
  readonly ephemeral: EphemeralLifecycleDefaults
  readonly persistent: PersistentLifecycleDefaults
}

export interface EffectiveLinuxLifecyclePolicies {
  readonly ephemeral: EffectiveLifecyclePolicy
  readonly persistent: EffectiveLifecyclePolicy
}

export type EffectiveMacosLifecyclePolicies = EffectiveLinuxLifecyclePolicies

export interface EffectiveLifecyclePolicies {
  readonly linux: EffectiveLinuxLifecyclePolicies
  readonly macos: EffectiveMacosLifecyclePolicies
}

export interface ProjectLifecyclePolicy {
  readonly defaults: ProjectLifecycleDefaults
  readonly effective: EffectiveLifecyclePolicies
}

/** Fields missing inside a replacement block are unset, not merged. */
export interface UpdateEphemeralLifecycleDefaults {
  readonly timeoutSeconds?: number | null
  readonly idleTimeoutSeconds?: number | null
}

export interface UpdatePersistentLifecycleDefaults extends UpdateEphemeralLifecycleDefaults {
  readonly onTimeout?: LifecycleAction | null
  readonly onIdleTimeout?: LifecycleAction | null
}

export interface GetProjectLifecyclePolicyOptions {
  /** Defaults to the client's configured project. */
  readonly projectId?: string
}

export interface UpdateProjectLifecyclePolicyOptions extends GetProjectLifecyclePolicyOptions {
  /** Omit to keep, null to clear, object to replace the entire block. */
  readonly ephemeral?: UpdateEphemeralLifecycleDefaults | null
  /** Omit to keep, null to clear, object to replace the entire block. */
  readonly persistent?: UpdatePersistentLifecycleDefaults | null
}
