/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type {
  ComputerUseLifecycleResponse,
  ComputerUseRestartResponse,
  ComputerUseStartOptions,
  ComputerUseStatusResponse,
} from './ComputerUseTypes.js'
import {
  AddonProcessesService,
  A11yService,
  ComputerUseLifecycleService,
  DisplayService,
  KeyboardService,
  MouseService,
  RecordingService,
  ScreenService,
  type ComputerUseTransport,
} from './ComputerUseNamespaces.js'
import { mapComputerUseStatusResponse } from './ComputerUseMappers.js'
import { assertInternal, INTERNAL } from './internal.js'
import type { Internal } from './internal.js'

/**
 * Decodes a computer-use status response body exactly as
 * `sandbox.computerUse.status()` does, for apps that reach the toolbox through
 * their own transport. `body` is the decoded JSON value of the toolbox's
 * `GET /computeruse/status` response (`await response.json()`), not the
 * response text, which is refused as not an object. An unrecognized status/desktop pair comes back as
 * `{ status: 'unknown', desktop: 'unknown' }` with the raw values; a body that
 * breaks the contract throws `BadRequestError` (400, `BAD_REQUEST`, source
 * `SDK`) naming the field. The result is frozen.
 */
export function parseComputerUseStatus(body: unknown): ComputerUseStatusResponse {
  return mapComputerUseStatusResponse(body)
}

/** Sandbox computer-use namespace (`sandbox.computerUse`): the desktop and its input devices. */
export class ComputerUseService {
  public readonly service: AddonProcessesService
  public readonly mouse: MouseService
  public readonly keyboard: KeyboardService
  public readonly screen: ScreenService
  public readonly display: DisplayService
  public readonly a11y: A11yService
  public readonly recording: RecordingService

  private readonly lifecycle: ComputerUseLifecycleService

  /** @internal */
  constructor(token: Internal, transport: ComputerUseTransport)
  /** Built by the SDK: get it from `sandbox.computerUse`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: ComputerUseTransport) {
    assertInternal(token, 'ComputerUseService')
    this.lifecycle = new ComputerUseLifecycleService(INTERNAL, transport)
    this.service = new AddonProcessesService(INTERNAL, transport)
    this.mouse = new MouseService(INTERNAL, transport)
    this.keyboard = new KeyboardService(INTERNAL, transport)
    this.screen = new ScreenService(INTERNAL, transport)
    this.display = new DisplayService(INTERNAL, transport)
    this.a11y = new A11yService(INTERNAL, transport)
    this.recording = new RecordingService(INTERNAL, transport)
  }

  /**
   * Read the desktop state and its settings. `resolution` and, on Linux,
   * `environment` are the running desktop's settings, otherwise the ones the
   * next start uses. `resolution` is absent on macOS, and on Windows until the
   * console is known to support resolution changes; `environment` on Windows
   * and macOS; and both from guests that predate them. An environment this SDK
   * does not know reads as `'unknown'`, with the reported value in
   * `rawEnvironment`.
   */
  public async status(): Promise<ComputerUseStatusResponse> {
    return this.lifecycle.status()
  }

  /**
   * Start the desktop. `resolution` selects its size (1024x768, 1280x720 or
   * 1920x1080) and `environment` its Linux desktop environment (`xfce` or
   * `gnome`); both are kept for later starts and restarts. An omitted setting
   * reuses the last selection, or 1280x720 (1024x768 on Windows) and xfce if
   * none was made. GNOME needs a system layer with GNOME (otherwise
   * `UnsupportedOperationError`), at least 4 vCPUs and 8192 MiB (otherwise
   * `BadRequestError`) and a successful preflight. Starting a running desktop
   * with different settings throws `ConflictError`; call `restart()` instead.
   * macOS refuses both settings and Windows refuses `environment`, with
   * `UnsupportedOperationError`, as does a Windows console that cannot change
   * its resolution.
   *
   * With either setting, the SDK then reads the status once and throws
   * `UnsupportedOperationError` when the desktop does not run the requested
   * settings, since a guest that predates resolution selection accepts the
   * request and ignores it. A status without a resolution is checked against
   * the first display, and one without an environment means xfce, the only
   * environment of guests that predate the selection. A guest with resolution
   * selection but not environment selection refuses `environment` with
   * `UnprocessableEntityError`. If the read fails, its error is thrown
   * although the start took effect; starting again with the same settings
   * changes nothing.
   */
  public async start(options: ComputerUseStartOptions = {}): Promise<ComputerUseLifecycleResponse> {
    return this.lifecycle.start(options)
  }

  public async stop(): Promise<ComputerUseLifecycleResponse> {
    return this.lifecycle.stop()
  }

  /**
   * Restart the desktop and resolve once it is ready. `resolution` and
   * `environment` work as in `start()` and are kept for later starts; an
   * omitted setting keeps the current selection. Use this to change a running
   * desktop's settings. A concurrent restart with different settings throws
   * `ConflictError`. With either setting, the SDK confirms it with one status
   * read, as `start()` does.
   */
  public async restart(options: ComputerUseStartOptions = {}): Promise<ComputerUseRestartResponse> {
    return this.lifecycle.restart(options)
  }
}

export type { ComputerUseTransport }
