/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { ArtifactRetention, ImageBuild, ImageOrigin, ImageSource, ImageStatus } from './types.js'

/** SDK-owned image metadata, independent of the wire DTO. */
export interface ImageModel {
  readonly id: string
  readonly name?: string
  readonly anonymous: boolean
  /**
   * The regions it is available in; empty when the API does not return them.
   * @deprecated The Daytona API will stop returning image and snapshot
   * regions. To choose where a sandbox runs, set the region when you create
   * it. If you chose a region when you made the image or snapshot, keep that
   * value and use it.
   */
  readonly availableIn: readonly string[]
  readonly bytes?: number
  readonly sandboxClass: string
  readonly createdAt: string
  readonly updatedAt: string
  readonly error?: string
  readonly expiresAt?: string
  readonly layerCount?: number
  readonly origin: ImageOrigin
  /**
   * The home region; `''` when the API does not return it.
   * @deprecated The Daytona API will stop returning image and snapshot
   * regions. To choose where a sandbox runs, set the region when you create
   * it. If you chose a region when you made the image or snapshot, keep that
   * value and use it.
   */
  readonly region: string
  readonly retention: ArtifactRetention
  readonly rawRetention: string
  readonly source?: ImageSource
  readonly status: ImageStatus
  readonly formatVersion?: number
  readonly formatOutdated: boolean
  readonly platform: boolean
  readonly default: boolean
  readonly deprecated: boolean
  readonly diskMib?: number
  readonly lastBuild?: ImageBuild
  readonly buildStartedAt?: string
  readonly queueWaitSeconds?: number
}
