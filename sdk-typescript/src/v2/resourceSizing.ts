/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { linuxMib, macosMib } from './clientCreateOptions.js'
import { badRequest, MAX_INT32 } from './options.js'
import type { Resources } from './types.js'

const RESOURCES_GIB_WARNED = Symbol.for('@daytona/sdk/resources-gib-deprecation-warned')
const runtime: typeof globalThis & { [RESOURCES_GIB_WARNED]?: boolean } = globalThis

/** Test seam: re-arm the once-per-process warning across ESM and CJS copies. @internal */
export function resetResourcesDeprecationWarningForTests(): void {
  runtime[RESOURCES_GIB_WARNED] = false
}

/** @internal */
export function warnResourcesDeprecated(resources: Resources | undefined, macos = false): void {
  if (!(['memory', 'memoryMax', 'disk', 'diskMax'] as const).some((axis) => resources?.[axis] !== undefined)) return
  if (runtime[RESOURCES_GIB_WARNED] === true) return
  runtime[RESOURCES_GIB_WARNED] = true
  const message = macos
    ? 'MacosResources memory and disk are GiB and deprecated; use memoryMib and diskMib (MiB). The GiB fields are removed in 3.0.'
    : 'Resources memory, memoryMax, disk and diskMax are GiB and deprecated; use memoryMib, memoryMaxMib, diskMib and diskMaxMib (MiB). The GiB fields are removed in 3.0.'
  // oxlint-disable-next-line anti-slop/no-runtime-typeof -- Node's warning API is optional in supported browser runtimes.
  if (typeof runtime.process?.emitWarning === 'function') {
    runtime.process.emitWarning(message, { type: 'DeprecationWarning', code: 'DAYTONA_RESOURCES_GIB' })
  }
}

/** Resolve one axis without changing the legacy GiB validation or its messages. @internal */
export function resourceMib(resources: Resources | undefined, axis: 'memory' | 'memoryMax' | 'disk' | 'diskMax', floorMib?: number): number | undefined {
  const gib = resources?.[axis]
  // Validate GiB first, even when a MiB value is also set.
  const legacy = floorMib === undefined
    ? gib === undefined ? undefined : linuxMib(gib, `resources.${axis}`)
    : macosMib(gib, axis === 'memory' ? 'memory' : 'disk', floorMib)
  const mibKey = `${axis}Mib` as const
  const mib = resources?.[mibKey]
  if (mib === undefined) return legacy
  if (!Number.isSafeInteger(mib) || mib < (floorMib ?? 1) || mib > MAX_INT32) {
    throw badRequest(`resources.${mibKey} must be an integer number of MiB between ${floorMib ?? 1} and 2147483647`)
  }
  if (legacy !== undefined && legacy !== mib) {
    throw badRequest(`resources.${axis} and resources.${mibKey} disagree; set only resources.${mibKey}`)
  }
  return mib
}

/**
 * The `X-Daytona-Deprecated` value of a create that sizes an axis in GiB
 * without its MiB twin: code that breaks once the GiB fields are removed. A
 * size given in both units is not reported. @internal
 */
export function deprecatedResourcesInput(resources: Resources | undefined): { readonly deprecated?: 'resources-gib' } {
  const gibOnly = (['memory', 'memoryMax', 'disk', 'diskMax'] as const)
    .some((axis) => resources?.[axis] !== undefined && resources[`${axis}Mib`] === undefined)
  return gibOnly ? { deprecated: 'resources-gib' } : {}
}
