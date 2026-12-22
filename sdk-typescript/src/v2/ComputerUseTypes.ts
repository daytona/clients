/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { ComputerUseDesktopEnvironment, ComputerUseDesktopFailureCode } from './types.js'

export type {
  ComputerUseActivityStatus,
  ComputerUseDesktopEnvironment,
  ComputerUseDesktopFailureCode,
  ComputerUseDesktopState,
} from './types.js'

export type ComputerUseMouseButton = 'left' | 'right' | 'middle'
export type ComputerUseScrollDirection = 'up' | 'down' | 'left' | 'right'
export type ComputerUseScreenshotFormat = 'png' | 'jpeg'
export type ComputerUseKeyboardModifier = 'ctrl' | 'alt' | 'shift' | 'cmd'
export type ComputerUseA11yScope = 'focused' | 'pid' | 'all'
export type ComputerUseA11yNameMatch = 'exact' | 'substring' | 'regex'

export interface ComputerUseDesktopFailure {
  readonly code: ComputerUseDesktopFailureCode
  readonly rawCode: string
  readonly message: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export interface ComputerUseNotStartedStatus {
  readonly status: 'inactive'
  readonly desktop: 'not_started'
  readonly cause?: never
  /**
   * The resolution the desktop runs at or, when it is not running, the one the
   * next plain start or restart uses. Absent on macOS, on Windows until the
   * console is known to support resolution changes (the first start or restart
   * finds out), and from guests that predate it.
   */
  readonly resolution?: ComputerUseResolution
  /**
   * The running desktop's environment, otherwise the one the next start uses:
   * the last selected, or xfce. Linux only; absent on Windows, macOS and from
   * guests that predate it (which run xfce). An environment this SDK does not
   * know is `'unknown'`, with the reported value in `rawEnvironment`.
   */
  readonly environment?: ComputerUseDesktopEnvironment
  /** The reported environment, including values this SDK does not recognize. */
  readonly rawEnvironment?: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export interface ComputerUseStartingStatus {
  readonly status: 'inactive'
  readonly desktop: 'starting'
  readonly cause?: never
  /**
   * The resolution the desktop runs at or, when it is not running, the one the
   * next plain start or restart uses. Absent on macOS, on Windows until the
   * console is known to support resolution changes (the first start or restart
   * finds out), and from guests that predate it.
   */
  readonly resolution?: ComputerUseResolution
  /**
   * The running desktop's environment, otherwise the one the next start uses:
   * the last selected, or xfce. Linux only; absent on Windows, macOS and from
   * guests that predate it (which run xfce). An environment this SDK does not
   * know is `'unknown'`, with the reported value in `rawEnvironment`.
   */
  readonly environment?: ComputerUseDesktopEnvironment
  /** The reported environment, including values this SDK does not recognize. */
  readonly rawEnvironment?: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export interface ComputerUseReadyStatus {
  readonly status: 'active'
  readonly desktop: 'ready'
  readonly cause?: never
  /**
   * The resolution the desktop runs at or, when it is not running, the one the
   * next plain start or restart uses. Absent on macOS, on Windows until the
   * console is known to support resolution changes (the first start or restart
   * finds out), and from guests that predate it.
   */
  readonly resolution?: ComputerUseResolution
  /**
   * The running desktop's environment, otherwise the one the next start uses:
   * the last selected, or xfce. Linux only; absent on Windows, macOS and from
   * guests that predate it (which run xfce). An environment this SDK does not
   * know is `'unknown'`, with the reported value in `rawEnvironment`.
   */
  readonly environment?: ComputerUseDesktopEnvironment
  /** The reported environment, including values this SDK does not recognize. */
  readonly rawEnvironment?: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export interface ComputerUseFailedStatus {
  readonly status: 'inactive'
  readonly desktop: 'failed'
  readonly cause: ComputerUseDesktopFailure
  /**
   * The resolution the desktop runs at or, when it is not running, the one the
   * next plain start or restart uses. Absent on macOS, on Windows until the
   * console is known to support resolution changes (the first start or restart
   * finds out), and from guests that predate it.
   */
  readonly resolution?: ComputerUseResolution
  /**
   * The running desktop's environment, otherwise the one the next start uses:
   * the last selected, or xfce. Linux only; absent on Windows, macOS and from
   * guests that predate it (which run xfce). An environment this SDK does not
   * know is `'unknown'`, with the reported value in `rawEnvironment`.
   */
  readonly environment?: ComputerUseDesktopEnvironment
  /** The reported environment, including values this SDK does not recognize. */
  readonly rawEnvironment?: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

/**
 * A `(status, desktop)` pair this SDK release does not recognize.
 * `rawStatus` / `rawDesktop` carry the response values; recognized variants need no raw sibling, since
 * their typed values are the wire values.
 */
export interface ComputerUseUnknownStatus {
  readonly status: 'unknown'
  readonly desktop: 'unknown'
  readonly rawStatus: string
  readonly rawDesktop: string
  /** The failure attached to the unrecognized state, when present. */
  readonly cause?: ComputerUseDesktopFailure
  /**
   * The resolution the desktop runs at or, when it is not running, the one the
   * next plain start or restart uses. Absent on macOS, on Windows until the
   * console is known to support resolution changes (the first start or restart
   * finds out), and from guests that predate it.
   */
  readonly resolution?: ComputerUseResolution
  /**
   * The running desktop's environment, otherwise the one the next start uses:
   * the last selected, or xfce. Linux only; absent on Windows, macOS and from
   * guests that predate it (which run xfce). An environment this SDK does not
   * know is `'unknown'`, with the reported value in `rawEnvironment`.
   */
  readonly environment?: ComputerUseDesktopEnvironment
  /** The reported environment, including values this SDK does not recognize. */
  readonly rawEnvironment?: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export type ComputerUseStatusResponse =
  | ComputerUseNotStartedStatus
  | ComputerUseStartingStatus
  | ComputerUseReadyStatus
  | ComputerUseFailedStatus
  | ComputerUseUnknownStatus

export interface ComputerUseRestartResponse {
  readonly message: string
  readonly status: 'active'
  readonly desktop: 'ready'
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export interface ComputerUseProcessStatus {
  readonly running: boolean
  readonly priority: number
  readonly autoRestart: boolean
  readonly pid?: number
  readonly failed: boolean
  readonly restartAttempts: number
  /** The current restart backoff, in seconds. */
  readonly restartBackoffSeconds: number
  readonly status: string
  readonly extraFields?: Readonly<Record<string, unknown>>
}

export interface ComputerUseLifecycleResponse {
  readonly message: string
  readonly status: Readonly<Record<string, ComputerUseProcessStatus>>
}

export interface ComputerUseProcessRunningStatus {
  readonly processName: string
  readonly running: boolean
}

export interface ComputerUseProcessRestartResponse {
  readonly message: string
  readonly processName: string
}

export interface ComputerUseProcessLogsResponse {
  readonly processName: string
  readonly logs: string
}

export interface ComputerUseProcessErrorsResponse {
  readonly processName: string
  readonly errors: string
}

export interface ComputerUsePoint {
  readonly x: number
  readonly y: number
}

export interface ComputerUseScreenshotResponse {
  /** The image, base64-encoded. */
  readonly screenshot: string
  readonly sizeBytes: number
  readonly cursorPosition?: ComputerUsePoint
}

export interface ComputerUseMouseMoveRequest extends ComputerUsePoint {}

export interface ComputerUseMouseClickRequest extends ComputerUsePoint {
  readonly button?: ComputerUseMouseButton
  readonly double?: boolean
  /** Number of clicks, 1 to 10; wins over `double`. */
  readonly clicks?: number
  /** Held for the clicks and released afterwards, except one already held by `keyboard.down()`. */
  readonly modifiers?: ComputerUseKeyboardModifier[]
}

/** `mouse.down()` / `mouse.up()`: with `x` and `y` (both or neither), the pointer moves there first. */
export interface ComputerUseMouseButtonRequest {
  /** Default `'left'`. */
  readonly button?: ComputerUseMouseButton
  readonly x?: number
  readonly y?: number
}

export interface ComputerUseMouseDragRequest {
  readonly startX: number
  readonly startY: number
  readonly endX: number
  readonly endY: number
  /** Default `'left'`. */
  readonly button?: ComputerUseMouseButton
  /** Held for the drag and released afterwards, except one already held by `keyboard.down()`. */
  readonly modifiers?: ComputerUseKeyboardModifier[]
}

export interface ComputerUseMouseScrollRequest extends ComputerUsePoint {
  /** `'up'` / `'down'`, or `'left'` / `'right'` to scroll horizontally. */
  readonly direction: ComputerUseScrollDirection
  readonly amount?: number
  /** Held for the scroll and released afterwards, except one already held by `keyboard.down()`. */
  readonly modifiers?: ComputerUseKeyboardModifier[]
}

export interface ComputerUseScrollResponse {
  readonly success: boolean
}

export interface ComputerUseKeyboardTypeRequest {
  readonly text: string
  /** Pause between key presses, in seconds. */
  readonly delaySeconds?: number
}

export interface ComputerUseKeyboardKeyRequest {
  readonly key: string
  readonly modifiers?: ComputerUseKeyboardModifier[]
}

export interface ComputerUseKeyboardHotkeyRequest {
  readonly keys: string
}

/** `keyboard.down()` / `keyboard.up()`: a `keyboard.key()` name, modifiers included. */
export interface ComputerUseKeyboardHoldRequest {
  readonly key: string
}

export interface ComputerUseDisplay {
  readonly id: number
  readonly x: number
  readonly y: number
  readonly width: number
  readonly height: number
  readonly isActive: boolean
}

export interface ComputerUseDisplayInfoResponse {
  readonly displays: readonly ComputerUseDisplay[]
}

export interface ComputerUseWindow {
  readonly id: number
  readonly title: string
  readonly x: number
  readonly y: number
  readonly width: number
  readonly height: number
  readonly isActive: boolean
}

export interface ComputerUseDisplayWindowsResponse {
  readonly windows: readonly ComputerUseWindow[]
}

export interface ComputerUseAccessibilityBounds {
  readonly x: number
  readonly y: number
  readonly width: number
  readonly height: number
}

export interface ComputerUseAccessibilityNode {
  readonly id: string
  readonly role: string
  readonly name: string
  readonly description?: string
  /** A control's current value (macOS). Never set for password fields. */
  readonly value?: string
  /** `value` was cut at the platform's cap. `false` when uncut or not reported; the SDK always fills it. */
  readonly valueTruncated: boolean
  readonly bounds: ComputerUseAccessibilityBounds
  readonly states: readonly string[]
  readonly actions?: readonly string[]
  readonly children?: readonly ComputerUseAccessibilityNode[]
}

export interface ComputerUseA11yTreeOptions {
  readonly scope: ComputerUseA11yScope
  readonly pid?: number
  /**
   * How many levels below the root to return: an integer from 0 to 256 (the
   * SDK's cap), default 256. A deeper UI comes back cut at that depth with
   * `truncated` set; `-1` (unbounded) is refused.
   */
  readonly maxDepth?: number
}

export interface ComputerUseA11yTreeResponse {
  readonly root: ComputerUseAccessibilityNode
  readonly truncated: boolean
}

export interface ComputerUseA11yFindRequest {
  readonly scope: ComputerUseA11yScope
  readonly pid?: number
  readonly role?: string
  readonly name?: string
  readonly nameMatch?: ComputerUseA11yNameMatch
  readonly states?: string[]
  readonly limit?: number
}

export interface ComputerUseA11yFindResponse {
  readonly matches: readonly ComputerUseAccessibilityNode[]
  readonly truncated: boolean
}

export interface ComputerUseA11yFocusRequest {
  readonly id: string
}

export interface ComputerUseA11yInvokeRequest {
  readonly id: string
  readonly action?: string
}

export interface ComputerUseA11ySetValueRequest {
  readonly id: string
  readonly value: string
}

export interface ComputerUseRecording {
  readonly id: string
  readonly fileName: string
  readonly filePath: string
  readonly startTime: string
  readonly endTime?: string
  readonly status: string
  readonly durationSeconds?: number
  readonly sizeBytes?: number
}

/**
 * A desktop resolution in pixels: 1024x768, 1280x720 or 1920x1080. The
 * running desktop's size, which `computerUse.start()` / `restart()` take; the
 * settings a sandbox is created with are `DesktopConfig` / `DesktopResolution`.
 */
export interface ComputerUseResolution {
  readonly width: number
  readonly height: number
}

/** Options for `computerUse.start()` and `computerUse.restart()`. */
export interface ComputerUseStartOptions {
  /**
   * The Linux desktop environment, kept for later starts and restarts.
   * Omitted: the last selected, or xfce. GNOME needs a system layer with
   * GNOME, a successful preflight, at least 4 vCPUs and 8192 MiB. Windows and
   * macOS refuse it. The SDK reads back the environment the desktop runs and
   * throws `UnsupportedOperationError` when it differs.
   */
  readonly environment?: Exclude<ComputerUseDesktopEnvironment, 'unknown'>
  /**
   * The desktop size (1024x768, 1280x720 or 1920x1080), kept for later starts
   * and restarts. Omitted: the resolution the desktop last started at, or
   * 1280x720 (1024x768 on Windows). macOS refuses it, as does a Windows console
   * that cannot change it. The SDK reads back the size the desktop runs at and
   * throws `UnsupportedOperationError` when it differs: a guest that predates
   * resolution selection ignores it.
   */
  readonly resolution?: ComputerUseResolution
}

export interface ComputerUseRecordingStartRequest {
  readonly label?: string
}

export interface ComputerUseRecordingStopRequest {
  readonly id: string
}

export interface ComputerUseRecordingsResponse {
  readonly recordings: readonly ComputerUseRecording[]
}

export interface ComputerUseRegion {
  readonly x: number
  readonly y: number
  readonly width: number
  readonly height: number
}

/**
 * Options for `screen.screenshot()`. `region` captures only that rectangle;
 * any of `format` / `quality` / `scale` returns a compressed image.
 */
export interface ComputerUseScreenshotOptions {
  readonly region?: ComputerUseRegion
  readonly format?: ComputerUseScreenshotFormat
  readonly quality?: number
  readonly scale?: number
  readonly showCursor?: boolean
}
