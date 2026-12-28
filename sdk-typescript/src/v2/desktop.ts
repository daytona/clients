/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { DesktopEnvironment as DESKTOP_ENVIRONMENTS } from './gen/api-enums.js'
import { knownOrUnknown } from './knownValue.js'
import { checkResponse, nested } from './responseFields.js'
import { assertKnownOptions, badRequest, optionKeys } from './options.js'
import { hasLoneSurrogate, isBlank } from './pyText.js'
import type * as api from './gen/api-types.js'

/** A Linux desktop environment; `'unknown'` is one this SDK does not know (see `DesktopSettings.rawEnvironment`). */
export type DesktopEnvironment = (typeof DESKTOP_ENVIRONMENTS)[number] | 'unknown'

/** Desktop dimensions in pixels. Supported sizes depend on the sandbox class. */
export interface DesktopResolution {
  readonly width: number
  readonly height: number
}

/**
 * A desktop for a Linux sandbox created from an image (`create()`,
 * `createFromBuild()`).
 *
 * `environment` is `'xfce'` or `'gnome'` and `resolution` one of 1024x768,
 * 1280x720 or 1920x1080; an omitted member uses the server's default (XFCE,
 * 1280x720), so `{}` asks for XFCE at 1280x720. A `null` member is omitted,
 * as Python's `None` is. Unknown keys, wrong types, a blank environment and a
 * resolution without both `width` and `height` throw `BadRequestError`
 * before any request.
 *
 * Desktop creates are available only where the deployment enables them;
 * elsewhere the create rejects with `FeatureNotEnabledError` (403
 * `FEATURE_NOT_ENABLED`). The server rejects with `BadRequestError` (400) an
 * unsupported environment or resolution, and limits below the desktop's
 * floor: `resources.cpuMax` / `resources.memoryMaxMib` (or their defaults) of at
 * least 1 core and 2048 MiB for XFCE, 2 cores and 8192 MiB for GNOME. Snapshot
 * and fork creates take no desktop. For macOS use `MacosDesktopConfig`.
 *
 * These are create-time settings. Computer use has its own vocabulary for the
 * running desktop: `ComputerUseResolution` and `ComputerUseDesktopEnvironment`,
 * which `computerUse.start()` / `restart()` take and its status reports. The
 * two describe the same sizes and environments, so a `ComputerUseResolution`
 * is accepted here as the `resolution`.
 */
export interface DesktopConfig {
  readonly environment?: Exclude<DesktopEnvironment, 'unknown'> | null
  readonly resolution?: DesktopResolution | null
}

/** macOS desktop size in pixels: 1280x800 (default), 1600x900 or 1920x1080. */
export interface MacosDesktopConfig {
  readonly resolution?: DesktopResolution | null
}

/**
 * The desktop settings a sandbox was created with: for a sandbox created with
 * `desktop`, the request with the server's defaults filled in; for one
 * restored from a snapshot or forked, the settings captured from its source.
 * This is not live state: a desktop restart can change the settings the
 * sandbox runs with, and `sandbox.computerUse.display.info()` reports the live
 * display size. An environment this SDK does not know is
 * `'unknown'`, with the server's value in `rawEnvironment`.
 */
export interface DesktopSettings {
  readonly environment: DesktopEnvironment
  readonly rawEnvironment: string
  readonly resolution: DesktopResolution
}

/**
 * @internal The create request's `desktop` object: a frozen copy of the
 * caller's option. Its environment is any string, sent as given (the server
 * decides support), so it may be one the public type does not list.
 */
export interface DesktopBody {
  readonly environment?: string
  readonly resolution?: DesktopResolution
}

const INT32_MAX = 2_147_483_647
const DESKTOP_KEYS = optionKeys<DesktopConfig>()({ environment: true, resolution: true })
const MACOS_DESKTOP_KEYS = optionKeys<MacosDesktopConfig>()({ resolution: true })
const RESOLUTION_KEYS = optionKeys<DesktopResolution>()({ width: true, height: true })
const DESKTOP_FIELDS = {
  environment: 'string', resolution: nested({ width: 'int32', height: 'int32' }),
} as const

/**
 * @internal The create request's `desktop`, or undefined to omit it, read once.
 * Unknown keys, wrong types and a resolution without both axes are refused;
 * `null` members are omitted. Supported environments and resolutions are the
 * server's to decide.
 */
export function desktopBody(options: DesktopConfig | null | undefined): DesktopBody | undefined {
  if (options === undefined || options === null) return undefined
  assertKnownOptions('DesktopConfig', options, DESKTOP_KEYS)
  const body: { environment?: string; resolution?: DesktopResolution } = {}
  const environment: unknown = Reflect.get(options, 'environment')
  if (environment !== undefined && environment !== null) {
    if (typeof environment !== 'string') throw badRequest('desktop.environment must be a string')
    // As every blank create field is refused (the server's enum has no blank
    // value); Go's zero-value Environment is "omitted" instead.
    if (isBlank(environment)) throw badRequest('desktop.environment must not be blank')
    if (hasLoneSurrogate(environment)) throw badRequest('desktop.environment must not contain a lone surrogate')
    body.environment = environment
  }
  const resolution = options.resolution
  if (resolution !== undefined && resolution !== null) body.resolution = resolutionBody(resolution, 0)
  return Object.freeze(body)
}

/** @internal macOS accepts a resolution but no Linux desktop environment. */
export function macosDesktopBody(options: MacosDesktopConfig | null | undefined): Pick<DesktopBody, 'resolution'> | undefined {
  if (options === undefined || options === null) return undefined
  assertKnownOptions('MacosDesktopConfig', options, MACOS_DESKTOP_KEYS)
  const resolution = options.resolution
  return Object.freeze(resolution === undefined || resolution === null ? {} : { resolution: resolutionBody(resolution, 1) })
}

function resolutionBody(resolution: DesktopResolution, minimum: 0 | 1): DesktopResolution {
  assertKnownOptions('DesktopResolution', resolution, RESOLUTION_KEYS)
  const size = { width: 0, height: 0 }
  for (const axis of ['width', 'height'] as const) {
    const value: unknown = resolution[axis]
    if (typeof value !== 'number' || !Number.isInteger(value)) throw badRequest(`desktop.resolution.${axis} must be an integer`)
    if (value < minimum || value > INT32_MAX) {
      throw badRequest(`desktop.resolution.${axis} must be a ${minimum === 1 ? 'positive' : 'non-negative'} 32-bit integer`)
    }
    size[axis] = value
  }
  return Object.freeze(size)
}

/** @internal */
export function checkDesktopResponse(value: unknown): api.DesktopSettings | undefined {
  if (value === undefined || value === null) return undefined
  const desktop = checkResponse<api.DesktopSettings>(value, DESKTOP_FIELDS, 'sandbox desktop')
  for (const axis of ['width', 'height'] as const) {
    if (desktop.resolution[axis] < 0) throw badRequest(`sandbox desktop response has a resolution.${axis} that is negative`)
  }
  return desktop
}

/** @internal */
export function parseDesktop(value: unknown): DesktopSettings | undefined {
  const desktop = checkDesktopResponse(value)
  if (desktop === undefined) return undefined
  return Object.freeze({
    environment: knownOrUnknown(desktop.environment, DESKTOP_ENVIRONMENTS),
    rawEnvironment: desktop.environment,
    resolution: Object.freeze({ width: desktop.resolution.width, height: desktop.resolution.height }),
  })
}
