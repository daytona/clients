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
   * Read the desktop state, resolution and environment. Linux reports the
   * running environment, otherwise the next start's: last selected, or xfce.
   * Settings are absent on Windows and macOS and may be absent on older guests.
   * Unknown environments retain their rawEnvironment.
   */
  public async status(): Promise<ComputerUseStatusResponse> {
    return this.lifecycle.status()
  }

  /**
   * Start the desktop. `resolution` selects its size (1024x768, 1280x720 or
   * 1920x1080) and is kept for later starts and restarts; omitted, the desktop
   * uses the resolution it last started at, or 1280x720. `environment` selects
   * xfce or gnome, kept for later starts; omitted, the last selected, or xfce.
   * GNOME needs a system layer with GNOME, a successful preflight, at least
   * 4 vCPUs and 8192 MiB. Unsupported settings or insufficient resources throw
   * `BadRequestError`. Starting a running desktop with different settings
   * throws `ConflictError`; use restart instead. Windows and macOS refuse
   * either setting with `UnsupportedOperationError`, as does a system layer
   * without GNOME when it is requested. With either setting, the SDK reads
   * status once and throws `UnsupportedOperationError` if the environment is
   * absent or differs, or the resolution differs (falling back to display info
   * when status has no resolution). A guest with resolution selection but
   * without environment selection refuses `environment` with 422
   * `UnprocessableEntityError`; older guests ignore the body and start XFCE.
   * If a read fails, its error is thrown although the start took effect;
   * starting again with the same settings is a no-op.
   */
  public async start(options: ComputerUseStartOptions = {}): Promise<ComputerUseLifecycleResponse> {
    return this.lifecycle.start(options)
  }

  public async stop(): Promise<ComputerUseLifecycleResponse> {
    return this.lifecycle.stop()
  }

  /**
   * Restart with optional `resolution` and `environment` (xfce or gnome),
   * kept for later starts. Omitted fields reuse the last selection, defaulting
   * to 1280x720 and xfce. Use this instead of start to change a running
   * desktop's settings. GNOME needs a system layer with GNOME, a successful
   * preflight, at least 4 vCPUs and 8192 MiB; insufficient resources or
   * unsupported settings throw `BadRequestError`. Windows and macOS refuse
   * either setting with `UnsupportedOperationError`, as does a system layer
   * without GNOME when it is requested. A concurrent restart with different
   * settings throws `ConflictError`. With either setting, the SDK confirms it
   * as `start()` does, sharing one status read.
   */
  public async restart(options: ComputerUseStartOptions = {}): Promise<ComputerUseRestartResponse> {
    return this.lifecycle.restart(options)
  }
}

export type { ComputerUseTransport }
