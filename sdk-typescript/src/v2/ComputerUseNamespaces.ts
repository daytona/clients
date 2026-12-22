/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import {
  A11Y_MAX_DEPTH,
  mapComputerUseA11yFind,
  mapComputerUseA11yTree,
  mapComputerUseDisplayInfo,
  mapComputerUseDisplayWindows,
  mapComputerUseLifecycleResponse,
  mapComputerUsePoint,
  mapComputerUseProcessErrorsResponse,
  mapComputerUseProcessLogsResponse,
  mapComputerUseProcessRestartResponse,
  mapComputerUseProcessRunningStatus,
  mapComputerUseProcessStatusMap,
  mapComputerUseRecording,
  mapComputerUseRecordings,
  mapComputerUseRestartResponse,
  mapComputerUseScreenshot,
  mapComputerUseScrollResponse,
  mapComputerUseStatusResponse,
} from './ComputerUseMappers.js'
import { UnsupportedOperationError } from './errors/DaytonaError.js'
import { assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import { assertKnownOptions, badRequest, optionKeys, snapshotOptions } from './options.js'
import { exactMs } from './ProcessWire.js'
import type * as toolbox from './gen/toolbox-types.js'
import { dropUndefined } from './http.js'
import type {
  ComputerUseA11yFindRequest,
  ComputerUseA11yFindResponse,
  ComputerUseA11yFocusRequest,
  ComputerUseA11yInvokeRequest,
  ComputerUseA11ySetValueRequest,
  ComputerUseA11yTreeOptions,
  ComputerUseA11yTreeResponse,
  ComputerUseDisplayInfoResponse,
  ComputerUseDisplayWindowsResponse,
  ComputerUseKeyboardHoldRequest,
  ComputerUseKeyboardHotkeyRequest,
  ComputerUseKeyboardKeyRequest,
  ComputerUseKeyboardTypeRequest,
  ComputerUseLifecycleResponse,
  ComputerUseMouseButtonRequest,
  ComputerUseMouseClickRequest,
  ComputerUseMouseDragRequest,
  ComputerUseMouseMoveRequest,
  ComputerUseMouseScrollRequest,
  ComputerUsePoint,
  ComputerUseProcessErrorsResponse,
  ComputerUseProcessLogsResponse,
  ComputerUseProcessRestartResponse,
  ComputerUseProcessRunningStatus,
  ComputerUseProcessStatus,
  ComputerUseRecording,
  ComputerUseRecordingsResponse,
  ComputerUseRecordingStartRequest,
  ComputerUseResolution,
  ComputerUseStartOptions,
  ComputerUseRecordingStopRequest,
  ComputerUseRegion,
  ComputerUseRestartResponse,
  ComputerUseScreenshotOptions,
  ComputerUseScreenshotResponse,
  ComputerUseScrollResponse,
  ComputerUseStatusResponse,
} from './ComputerUseTypes.js'
import { maxResponseBytesOption, PER_CALL_HINT, withPerCallHint } from './bodyLimit.js'
import { pathSegment } from './pathSegment.js'

/** Options of `recording.download()`; see its documentation. */
export interface RecordingDownloadOptions {
  readonly maxResponseBytes?: number | null
}

const RECORDING_DOWNLOAD_OPTION_KEYS = optionKeys<RecordingDownloadOptions>()({ maxResponseBytes: true })

/** Internal: the toolbox calls the computer-use services make. */
export interface ComputerUseTransport {
  get<T>(path: string, config?: { params?: Record<string, unknown> }): Promise<T>
  post<T>(path: string, body?: unknown): Promise<T>
  delete<T>(path: string): Promise<T>
  getBytes(path: string, options?: { readonly maxResponseBytes?: number }): Promise<ArrayBuffer>
}

const MOUSE_MOVE_KEYS = optionKeys<ComputerUseMouseMoveRequest>()({ x: true, y: true })
const MOUSE_CLICK_KEYS = optionKeys<ComputerUseMouseClickRequest>()({ x: true, y: true, button: true, double: true, clicks: true, modifiers: true })
const MOUSE_BUTTON_KEYS = optionKeys<ComputerUseMouseButtonRequest>()({ button: true, x: true, y: true })
const MOUSE_DRAG_KEYS = optionKeys<ComputerUseMouseDragRequest>()({ startX: true, startY: true, endX: true, endY: true, button: true, modifiers: true })
const MOUSE_SCROLL_KEYS = optionKeys<ComputerUseMouseScrollRequest>()({ x: true, y: true, direction: true, amount: true, modifiers: true })
const KEYBOARD_TYPE_KEYS = optionKeys<ComputerUseKeyboardTypeRequest>()({ text: true, delaySeconds: true })
const KEYBOARD_KEY_KEYS = optionKeys<ComputerUseKeyboardKeyRequest>()({ key: true, modifiers: true })
const KEYBOARD_HOTKEY_KEYS = optionKeys<ComputerUseKeyboardHotkeyRequest>()({ keys: true })
const KEYBOARD_HOLD_KEYS = optionKeys<ComputerUseKeyboardHoldRequest>()({ key: true })
const SCREENSHOT_KEYS = optionKeys<ComputerUseScreenshotOptions>()({ region: true, format: true, quality: true, scale: true, showCursor: true })
const REGION_KEYS = optionKeys<ComputerUseRegion>()({ x: true, y: true, width: true, height: true })
const A11Y_TREE_KEYS = optionKeys<ComputerUseA11yTreeOptions>()({ scope: true, pid: true, maxDepth: true })
const A11Y_FIND_KEYS = optionKeys<ComputerUseA11yFindRequest>()({
  scope: true, pid: true, role: true, name: true, nameMatch: true, states: true, limit: true,
})
const A11Y_FOCUS_KEYS = optionKeys<ComputerUseA11yFocusRequest>()({ id: true })
const A11Y_INVOKE_KEYS = optionKeys<ComputerUseA11yInvokeRequest>()({ id: true, action: true })
const A11Y_SET_VALUE_KEYS = optionKeys<ComputerUseA11ySetValueRequest>()({ id: true, value: true })
const RECORDING_START_KEYS = optionKeys<ComputerUseRecordingStartRequest>()({ label: true })
const DESKTOP_START_KEYS = optionKeys<ComputerUseStartOptions>()({ resolution: true, environment: true })
const RESOLUTION_KEYS = optionKeys<ComputerUseResolution>()({ width: true, height: true })

function formatResolution(resolution: ComputerUseResolution): string {
  return `${resolution.width}x${resolution.height}`
}

/**
 * Confirm the requested settings with a status read: a guest that predates
 * resolution selection accepts the request and ignores it. A status without a
 * resolution is checked against the first display (one more read, of the
 * display info); one without an environment
 * comes from a guest that runs only xfce. A failed read throws too.
 */
async function readBackSettings(transport: ComputerUseTransport, settings: toolbox.ComputerUseStartRequest): Promise<void> {
  const status = mapComputerUseStatusResponse(await transport.get<toolbox.ComputerUseStatusResponse>('/computeruse/status'))
  const runsEnvironment = status.rawEnvironment ?? 'xfce'
  if (settings.environment !== undefined && settings.environment !== null && runsEnvironment !== settings.environment) {
    throw new UnsupportedOperationError(
      `desktop runs ${runsEnvironment || 'an unknown environment'}, not the requested ${settings.environment}; ` +
        'a guest that predates desktop settings ignores it, or another start or restart changed it',
      { statusCode: 400, code: 'UNSUPPORTED_OPERATION', source: 'SDK' },
    )
  }
  const requested = settings.resolution
  if (requested === undefined) return
  let actual = status.resolution
  if (actual === undefined) {
    const display = mapComputerUseDisplayInfo(
      await transport.get<toolbox.ComputerUseDisplayInfoResponse>('/computeruse/display/info'),
    ).displays[0]
    actual = display === undefined ? undefined : { width: display.width, height: display.height }
  }
  if (actual?.width === requested.width && actual.height === requested.height) return
  throw new UnsupportedOperationError(
    `desktop runs at ${actual === undefined ? 'an unknown resolution' : formatResolution(actual)}, ` +
      `not the requested ${formatResolution(requested)}; a guest that predates resolution selection ignores it, or another start or restart changed it`,
    { statusCode: 400, code: 'UNSUPPORTED_OPERATION', source: 'SDK' },
  )
}

function desktopStartBody(options: ComputerUseStartOptions): toolbox.ComputerUseStartRequest | undefined {
  assertKnownOptions('ComputerUseStartOptions', options, DESKTOP_START_KEYS)
  const resolution = options.resolution
  const environment = options.environment
  if (resolution === undefined && environment === undefined) return undefined
  const body: toolbox.ComputerUseStartRequest = {}
  if (environment !== undefined) {
    // Typed callers cannot pass anything else; refuse it before a request,
    // as a `null` or non-object resolution is refused.
    if (typeof environment !== 'string') {
      throw badRequest(`ComputerUseStartOptions.environment must be a string, got ${environment === null ? 'null' : typeof environment}`)
    }
    body.environment = environment
  }
  if (resolution !== undefined) {
    assertKnownOptions('ComputerUseResolution', resolution, RESOLUTION_KEYS)
    const { width, height } = resolution
    body.resolution = { width, height }
  }
  return body
}
const RECORDING_STOP_KEYS = optionKeys<ComputerUseRecordingStopRequest>()({ id: true })

export class AddonProcessesService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'AddonProcessesService')
    this.transport = transport
  }

  public async status(): Promise<Readonly<Record<string, ComputerUseProcessStatus>>>
  public async status(name: string): Promise<ComputerUseProcessRunningStatus>
  public async status(name?: string): Promise<Readonly<Record<string, ComputerUseProcessStatus>> | ComputerUseProcessRunningStatus> {
    return name === undefined
      ? mapComputerUseProcessStatusMap(
          await this.transport.get<toolbox.ComputerUseProcessStatusMap>('/computeruse/process-status'),
        )
      : mapComputerUseProcessRunningStatus(
          await this.transport.get<toolbox.ComputerUseProcessRunningStatus>(`/computeruse/process/${pathSegment(name, 'process name')}/status`),
        )
  }

  public async restart(name: string): Promise<ComputerUseProcessRestartResponse> {
    return mapComputerUseProcessRestartResponse(await this.transport.post<toolbox.ComputerUseProcessRestartResponse>(`/computeruse/process/${pathSegment(name, 'process name')}/restart`))
  }

  public async logs(name: string): Promise<ComputerUseProcessLogsResponse> {
    return mapComputerUseProcessLogsResponse(await this.transport.get<toolbox.ComputerUseProcessLogsResponse>(`/computeruse/process/${pathSegment(name, 'process name')}/logs`))
  }

  public async errors(name: string): Promise<ComputerUseProcessErrorsResponse> {
    return mapComputerUseProcessErrorsResponse(await this.transport.get<toolbox.ComputerUseProcessErrorsResponse>(`/computeruse/process/${pathSegment(name, 'process name')}/errors`))
  }
}

export class MouseService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'MouseService')
    this.transport = transport
  }

  public async position(): Promise<ComputerUsePoint> {
    return mapComputerUsePoint(await this.transport.get<toolbox.ComputerUsePoint>('/computeruse/mouse/position'))
  }

  public async move(request: ComputerUseMouseMoveRequest): Promise<ComputerUsePoint> {
    request = snapshotOptions('ComputerUseMouseMoveRequest', request, MOUSE_MOVE_KEYS) ?? request
    return mapComputerUsePoint(await this.transport.post<toolbox.ComputerUsePoint>('/computeruse/mouse/move', request satisfies toolbox.ComputerUseMouseMoveRequest))
  }

  /** Clicks at `x`, `y`: `clicks` (1 to 10) wins over `double`, and `modifiers` are held for the clicks (see {@link ComputerUseMouseClickRequest}). */
  public async click(request: ComputerUseMouseClickRequest): Promise<ComputerUsePoint> {
    request = snapshotOptions('ComputerUseMouseClickRequest', request, MOUSE_CLICK_KEYS) ?? request
    return mapComputerUsePoint(await this.transport.post<toolbox.ComputerUsePoint>('/computeruse/mouse/click', request satisfies toolbox.ComputerUseMouseClickRequest))
  }

  /**
   * Presses `button` and holds it until {@link up}, or until the desktop stops or restarts.
   * With `x` and `y` (both or neither), the pointer moves there first. Pressing a held button does nothing.
   */
  public async down(request: ComputerUseMouseButtonRequest = {}): Promise<ComputerUsePoint> {
    request = snapshotOptions('ComputerUseMouseButtonRequest', request, MOUSE_BUTTON_KEYS) ?? request
    return mapComputerUsePoint(await this.transport.post<toolbox.ComputerUsePoint>('/computeruse/mouse/down', request satisfies toolbox.ComputerUseMouseButtonRequest))
  }

  /**
   * Releases a `button` held by {@link down}; releasing one that is not held does nothing.
   * With `x` and `y` (both or neither), the pointer moves there first.
   */
  public async up(request: ComputerUseMouseButtonRequest = {}): Promise<ComputerUsePoint> {
    request = snapshotOptions('ComputerUseMouseButtonRequest', request, MOUSE_BUTTON_KEYS) ?? request
    return mapComputerUsePoint(await this.transport.post<toolbox.ComputerUsePoint>('/computeruse/mouse/up', request satisfies toolbox.ComputerUseMouseButtonRequest))
  }

  public async drag(request: ComputerUseMouseDragRequest): Promise<ComputerUsePoint> {
    request = snapshotOptions('ComputerUseMouseDragRequest', request, MOUSE_DRAG_KEYS) ?? request
    return mapComputerUsePoint(await this.transport.post<toolbox.ComputerUsePoint>('/computeruse/mouse/drag', request satisfies toolbox.ComputerUseMouseDragRequest))
  }

  public async scroll(request: ComputerUseMouseScrollRequest): Promise<ComputerUseScrollResponse> {
    request = snapshotOptions('ComputerUseMouseScrollRequest', request, MOUSE_SCROLL_KEYS) ?? request
    return mapComputerUseScrollResponse(await this.transport.post<toolbox.ComputerUseScrollResponse>('/computeruse/mouse/scroll', request satisfies toolbox.ComputerUseMouseScrollRequest))
  }
}

export class KeyboardService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'KeyboardService')
    this.transport = transport
  }

  public async type(request: ComputerUseKeyboardTypeRequest): Promise<void> {
    assertKnownOptions('ComputerUseKeyboardTypeRequest', request, KEYBOARD_TYPE_KEYS)
    const delay = exactMs('delaySeconds', request.delaySeconds)
    const body: toolbox.ComputerUseKeyboardTypeRequest = delay === undefined ? { text: request.text } : { text: request.text, delay }
    await this.transport.post<void>('/computeruse/keyboard/type', body)
  }

  public async key(request: ComputerUseKeyboardKeyRequest): Promise<void> {
    request = snapshotOptions('ComputerUseKeyboardKeyRequest', request, KEYBOARD_KEY_KEYS) ?? request
    await this.transport.post<void>('/computeruse/keyboard/key', request satisfies toolbox.ComputerUseKeyboardKeyRequest)
  }

  public async hotkey(request: ComputerUseKeyboardHotkeyRequest): Promise<void> {
    request = snapshotOptions('ComputerUseKeyboardHotkeyRequest', request, KEYBOARD_HOTKEY_KEYS) ?? request
    await this.transport.post<void>('/computeruse/keyboard/hotkey', request satisfies toolbox.ComputerUseKeyboardHotkeyRequest)
  }

  /**
   * Presses `key` (a modifier included) and holds it until {@link up}, or until the desktop
   * stops or restarts. Pressing a held key does nothing.
   */
  public async down(request: ComputerUseKeyboardHoldRequest): Promise<void> {
    request = snapshotOptions('ComputerUseKeyboardHoldRequest', request, KEYBOARD_HOLD_KEYS) ?? request
    await this.transport.post<void>('/computeruse/keyboard/down', request satisfies toolbox.ComputerUseKeyboardHoldRequest)
  }

  /** Releases a `key` held by {@link down}; releasing one that is not held does nothing. */
  public async up(request: ComputerUseKeyboardHoldRequest): Promise<void> {
    request = snapshotOptions('ComputerUseKeyboardHoldRequest', request, KEYBOARD_HOLD_KEYS) ?? request
    await this.transport.post<void>('/computeruse/keyboard/up', request satisfies toolbox.ComputerUseKeyboardHoldRequest)
  }
}

export class ScreenService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'ScreenService')
    this.transport = transport
  }

  /**
   * Capture the screen, or `options.region` of it. Setting any of `format`,
   * `quality` or `scale` returns a compressed image.
   */
  public async screenshot(options: ComputerUseScreenshotOptions = {}): Promise<ComputerUseScreenshotResponse> {
    assertKnownOptions('ComputerUseScreenshotOptions', options, SCREENSHOT_KEYS)
    const { region, format, quality, scale, showCursor } = options
    const area = region == null ? undefined : screenshotRegion(region)
    const compressed = format !== undefined || quality !== undefined || scale !== undefined
    const query = {
      x: area?.x,
      y: area?.y,
      width: area?.width,
      height: area?.height,
      format,
      quality: quality === undefined ? undefined : String(quality),
      scale: scale === undefined ? undefined : String(scale),
      show_cursor: showCursor === undefined ? undefined : String(showCursor),
    } satisfies toolbox.ComputerUseScreenshotQuery
    const route = region != null
      ? (compressed ? '/computeruse/screenshot/region/compressed' : '/computeruse/screenshot/region')
      : (compressed ? '/computeruse/screenshot/compressed' : '/computeruse/screenshot')
    return mapComputerUseScreenshot(await this.transport.get<toolbox.ComputerUseScreenshotResponse>(route, { params: dropUndefined(query) }))
  }
}

/**
 * `screenshot({ region })`'s query: four integers within 2**53 - 1, `width`
 * and `height` above zero, refused before any request otherwise (Python and Go
 * check the same).
 */
function screenshotRegion(region: ComputerUseRegion): { readonly x: string; readonly y: string; readonly width: string; readonly height: string } {
  assertKnownOptions('ComputerUseRegion', region, REGION_KEYS)
  const field = (name: keyof ComputerUseRegion): string => {
    const value: unknown = region[name]
    if (typeof value !== 'number' || !Number.isInteger(value)) throw badRequest(`region.${name} must be an integer`)
    if (!Number.isSafeInteger(value)) throw badRequest(`region.${name} must be between -${Number.MAX_SAFE_INTEGER} and ${Number.MAX_SAFE_INTEGER}`)
    if ((name === 'width' || name === 'height') && value <= 0) throw badRequest(`region.${name} must be greater than 0`)
    return String(value)
  }
  return { x: field('x'), y: field('y'), width: field('width'), height: field('height') }
}

export class DisplayService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'DisplayService')
    this.transport = transport
  }

  public async info(): Promise<ComputerUseDisplayInfoResponse> {
    return mapComputerUseDisplayInfo(await this.transport.get<toolbox.ComputerUseDisplayInfoResponse>('/computeruse/display/info'))
  }

  public async windows(): Promise<ComputerUseDisplayWindowsResponse> {
    return mapComputerUseDisplayWindows(await this.transport.get<toolbox.ComputerUseDisplayWindowsResponse>('/computeruse/display/windows'))
  }
}

export class A11yService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'A11yService')
    this.transport = transport
  }

  public async tree(options: ComputerUseA11yTreeOptions): Promise<ComputerUseA11yTreeResponse> {
    assertKnownOptions('ComputerUseA11yTreeOptions', options, A11Y_TREE_KEYS)
    const maxDepth = options.maxDepth ?? A11Y_MAX_DEPTH
    if (!Number.isInteger(maxDepth) || maxDepth < 0 || maxDepth > A11Y_MAX_DEPTH) {
      throw badRequest(`maxDepth must be an integer between 0 and ${A11Y_MAX_DEPTH}`)
    }
    const query = {
      scope: options.scope,
      pid: options.pid,
      maxDepth,
    } satisfies toolbox.ComputerUseA11yTreeQuery
    const response = await this.transport.get<toolbox.ComputerUseA11yTreeResponse>('/computeruse/a11y/tree', { params: dropUndefined(query) })
    return mapComputerUseA11yTree(response, maxDepth)
  }

  public async find(request: ComputerUseA11yFindRequest): Promise<ComputerUseA11yFindResponse> {
    request = snapshotOptions('ComputerUseA11yFindRequest', request, A11Y_FIND_KEYS) ?? request
    const response = await this.transport.post<toolbox.ComputerUseA11yFindResponse>('/computeruse/a11y/find', request satisfies toolbox.ComputerUseA11yFindRequest)
    return mapComputerUseA11yFind(response)
  }

  public async focus(request: ComputerUseA11yFocusRequest): Promise<void> {
    request = snapshotOptions('ComputerUseA11yFocusRequest', request, A11Y_FOCUS_KEYS) ?? request
    await this.transport.post<void>('/computeruse/a11y/node/focus', request satisfies toolbox.ComputerUseA11yNodeRequest)
  }

  public async invoke(request: ComputerUseA11yInvokeRequest): Promise<void> {
    request = snapshotOptions('ComputerUseA11yInvokeRequest', request, A11Y_INVOKE_KEYS) ?? request
    await this.transport.post<void>('/computeruse/a11y/node/invoke', request satisfies toolbox.ComputerUseA11yNodeRequest)
  }

  public async setValue(request: ComputerUseA11ySetValueRequest): Promise<void> {
    request = snapshotOptions('ComputerUseA11ySetValueRequest', request, A11Y_SET_VALUE_KEYS) ?? request
    await this.transport.post<void>('/computeruse/a11y/node/value', request satisfies toolbox.ComputerUseA11yNodeRequest)
  }
}

export class RecordingService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'RecordingService')
    this.transport = transport
  }

  /**
   * Start recording the desktop and return the new recording (`status`
   * `recording`). Throws `DesktopNotReadyError` (409, `DESKTOP_NOT_READY`)
   * while the desktop is not ready, `AddonUnavailableError` (503,
   * `ADDON_UNAVAILABLE`) when the sandbox cannot record, and
   * `BadRequestError` when the recording limits are reached. A recording whose
   * capture fails after it started is reported with `status` `failed` by
   * `stop()`, `get()` and `list()`.
   */
  public async start(request: ComputerUseRecordingStartRequest = {}): Promise<ComputerUseRecording> {
    request = snapshotOptions('ComputerUseRecordingStartRequest', request, RECORDING_START_KEYS) ?? request
    return mapComputerUseRecording(
      await this.transport.post<toolbox.ComputerUseRecording>('/computeruse/recordings/start', request satisfies toolbox.ComputerUseRecordingStartRequest),
    )
  }

  /**
   * Stop a recording and return its final metadata (`endTime` set). A
   * successful return does not mean the file is usable: check `status`
   * first. A recording is final once `endTime` is set, and only a final
   * `completed`, `duration_limit_reached` or `size_limit_reached` recording
   * has a usable file at `filePath`. `failed` (the capture ended on its own or
   * produced no usable output) has none, and `interrupted` (the encoder had to
   * be killed) may leave a partial or unplayable file. The vocabulary is open:
   * treat any other value as not usable.
   *
   * @example
   * const rec = await sandbox.computerUse.recording.start({ label: 'demo' })
   * // ... drive the desktop ...
   * const done = await sandbox.computerUse.recording.stop({ id: rec.id })
   * if (['completed', 'duration_limit_reached', 'size_limit_reached'].includes(done.status)) {
   *   const data = await sandbox.computerUse.recording.download(done.id)
   * } else {
   *   console.warn(`recording ${done.id} ended ${done.status}`)
   * }
   */
  public async stop(request: ComputerUseRecordingStopRequest): Promise<ComputerUseRecording> {
    request = snapshotOptions('ComputerUseRecordingStopRequest', request, RECORDING_STOP_KEYS) ?? request
    return mapComputerUseRecording(
      await this.transport.post<toolbox.ComputerUseRecording>('/computeruse/recordings/stop', request satisfies toolbox.ComputerUseRecordingStopRequest),
    )
  }

  /**
   * List the live and retained recordings (one response, not paginated).
   * Failed recordings stay in the list with `status` `failed`. A recording
   * without `endTime` is still live, whatever its `status`
   * (`duration_limit_reached` and `size_limit_reached` are also reported while
   * a limit-ended recording is being finalized); check a final recording's
   * `status` as described on `stop()`.
   */
  public async list(): Promise<ComputerUseRecordingsResponse> {
    return mapComputerUseRecordings(await this.transport.get<toolbox.ComputerUseRecordingsResponse>('/computeruse/recordings'))
  }

  /**
   * Read one recording, a live one included. While `endTime` is unset the
   * recording is live, and its `status` is `recording`, `stopping`,
   * `duration_limit_reached` or `size_limit_reached` (a limit was hit and the
   * file is still being finalized), so do not use its file yet. A recording
   * whose capture failed is still returned, with `status` `failed`; check a
   * final recording's `status` as described on `stop()` before using its file.
   */
  public async get(id: string): Promise<ComputerUseRecording> {
    return mapComputerUseRecording(await this.transport.get<toolbox.ComputerUseRecording>(`/computeruse/recordings/${pathSegment(id, 'recording id')}`))
  }

  /**
   * Download a recording, holding the whole file in memory. A file transfer:
   * no total deadline, but it fails with `ClientTimeoutError` once no bytes
   * move for the request timeout (a request timeout of `0` leaves it
   * unbounded). `maxResponseBytes` replaces the client's cap on the body for
   * this call (`undefined` or `null` keep the client's cap, `0` means no
   * limit, and any other value (negative, fractional, boolean, string, above
   * `Number.MAX_SAFE_INTEGER`) is a `BadRequestError`); a larger recording is
   * refused with `PayloadTooLargeError`. For a large recording, or one from a
   * sandbox you do not trust, download its `filePath` with
   * `sandbox.fs.downloadFile()` (Node.js-only), which streams to disk with
   * progress and cancellation.
   */
  public async download(id: string, options?: RecordingDownloadOptions): Promise<Uint8Array> {
    assertKnownOptions('RecordingDownloadOptions', options, RECORDING_DOWNLOAD_OPTION_KEYS)
    const maxResponseBytes = maxResponseBytesOption('maxResponseBytes', options?.maxResponseBytes)
    const path = `/computeruse/recordings/${pathSegment(id, 'recording id')}/download`
    // The one-argument call unless this call overrides the client's cap.
    const bytes = await (maxResponseBytes === undefined ? this.transport.getBytes(path) : this.transport.getBytes(path, { maxResponseBytes }))
      .catch((error: unknown) => { throw withPerCallHint(error, PER_CALL_HINT) })
    return new Uint8Array(bytes)
  }

  public async delete(id: string): Promise<void> {
    await this.transport.delete<void>(`/computeruse/recordings/${pathSegment(id, 'recording id')}`)
  }
}

export class ComputerUseLifecycleService {
  private readonly transport: ComputerUseTransport

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'ComputerUseLifecycleService')
    this.transport = transport
  }

  /** Read the desktop state and its settings (see `ComputerUseService.status()`). */
  public async status(): Promise<ComputerUseStatusResponse> {
    return mapComputerUseStatusResponse(
      await this.transport.get<toolbox.ComputerUseStatusResponse>('/computeruse/status'),
    )
  }

  /** Start the desktop (see `ComputerUseService.start()`). */
  public async start(options: ComputerUseStartOptions = {}): Promise<ComputerUseLifecycleResponse> {
    const body = desktopStartBody(options)
    const started = mapComputerUseLifecycleResponse(
      await this.transport.post<toolbox.ComputerUseLifecycleResponse>('/computeruse/start', body),
    )
    if (body !== undefined) await readBackSettings(this.transport, body)
    return started
  }

  public async stop(): Promise<ComputerUseLifecycleResponse> {
    return mapComputerUseLifecycleResponse(
      await this.transport.post<toolbox.ComputerUseLifecycleResponse>('/computeruse/stop'),
    )
  }

  /** Restart the desktop (see `ComputerUseService.restart()`). */
  public async restart(options: ComputerUseStartOptions = {}): Promise<ComputerUseRestartResponse> {
    const body = desktopStartBody(options)
    const restarted = mapComputerUseRestartResponse(
      await this.transport.post<toolbox.ComputerUseRestartResponse>('/computeruse/restart', body),
    )
    if (body !== undefined) await readBackSettings(this.transport, body)
    return restarted
  }
}

export {
  AddonProcessesService as ComputerUseServiceNamespace,
  A11yService as ComputerUseA11yNamespace,
  ComputerUseLifecycleService as ComputerUseLifecycleNamespace,
  DisplayService as ComputerUseDisplayNamespace,
  KeyboardService as ComputerUseKeyboardNamespace,
  MouseService as ComputerUseMouseNamespace,
  RecordingService as ComputerUseRecordingNamespace,
  ScreenService as ComputerUseScreenNamespace,
}
