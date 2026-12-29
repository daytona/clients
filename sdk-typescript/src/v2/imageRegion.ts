/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { assertKnownKeys, assertOptionsObject, badRequest, enumerableKeys, optionKeys } from './options.js'
import { selectRegion } from './region.js'
import type { BuilderSandboxOptions } from './types.js'

const BUILDER_SANDBOX_KEYS = optionKeys<BuilderSandboxOptions>()({ region: true })

const IMAGE_REGION_WARNED = Symbol.for('@daytona/sdk/image-region-deprecation-warned')
const runtime: typeof globalThis & { [IMAGE_REGION_WARNED]?: boolean } = globalThis

/** Test seam: re-arm the once-per-process warning across ESM and CJS copies. @internal */
export function resetImageRegionDeprecationWarningForTests(): void {
  runtime[IMAGE_REGION_WARNED] = false
}

/** Warn once per process that a caller set the deprecated image `region`. @internal */
export function warnImageRegionDeprecated(region: unknown): void {
  if (region === undefined || region === null || runtime[IMAGE_REGION_WARNED] === true) return
  runtime[IMAGE_REGION_WARNED] = true
  // oxlint-disable-next-line anti-slop/no-runtime-typeof -- Node's warning API is optional in supported browser runtimes.
  if (typeof runtime.process?.emitWarning === 'function') {
    runtime.process.emitWarning(
      'The region option of images.build(), images.buildFromContext() and images.pull() is deprecated; use builderSandbox: { region: \'<region>\' }.',
      { type: 'DeprecationWarning', code: 'DAYTONA_IMAGE_REGION' },
    )
  }
}

/**
 * The region an image is built or imported in, from `builderSandbox` or the
 * deprecated `region`. Both follow create's region rule ({@link selectRegion}),
 * and different regions are refused.
 * @internal
 */
export function builderRegion(options: { readonly region?: unknown; readonly builderSandbox?: unknown }): string | undefined {
  const { region, builderSandbox } = options
  if (builderSandbox === undefined || builderSandbox === null) return selectRegion(region)
  assertOptionsObject('BuilderSandboxOptions', builderSandbox)
  const keys = enumerableKeys('BuilderSandboxOptions', builderSandbox)
  // The names an image's `regionId` and the API's `region_id` suggest.
  const misnamed = keys.find((key) => key === 'regionId' || key === 'region_id')
  if (misnamed !== undefined) {
    throw badRequest(`BuilderSandboxOptions has no option \`${misnamed}\` (did you mean \`region\`?); pass builderSandbox: { region: '<region>' }`)
  }
  assertKnownKeys('BuilderSandboxOptions', keys, BUILDER_SANDBOX_KEYS)
  const given: unknown = (builderSandbox as BuilderSandboxOptions).region
  const selected = selectRegion(given, 'builderSandbox.region')
  if (region === undefined || region === null) return selected
  const deprecated = selectRegion(region)
  if (given !== undefined && given !== null && selected !== deprecated) {
    throw badRequest('region and builderSandbox.region name different regions; pass only builderSandbox')
  }
  return deprecated
}

/**
 * A copy of `options` with the builder's region resolved now, for a build that
 * waits before it sends the region. It names no deprecated `region`.
 * @internal
 */
export function withBuilderRegion<T extends { readonly region?: unknown; readonly builderSandbox?: unknown }>(options: T): T {
  return { ...options, region: undefined, builderSandbox: { region: builderRegion(options) } }
}

/** The builder's region as the field of an image request or its build context declaration. @internal */
export function builderRegionBody(region: string | undefined): { region_id?: string } {
  return region === undefined ? {} : { region_id: region }
}
