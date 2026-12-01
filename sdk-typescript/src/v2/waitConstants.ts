/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * The spacing between two reads of a sandbox wait that the server answered
 * at once, and the longest it grows to while their state does not change.
 */
export const WAIT_FOR_STATE_MIN_INTERVAL_MS = 200
export const WAIT_FOR_STATE_MAX_INTERVAL_MS = 2_000

/**
 * The spacing of a wait's reads.
 *
 * A read that answers the same wire status as the read before it doubles the
 * spacing, up to `maximumMs`; one that answers another resets it to
 * `minimumMs`. The next read starts once the spacing has passed since the
 * previous one began, so a read that took longer (one the server held, for
 * instance) is followed at once. A state that does not move then costs one
 * read per `maximumMs` instead of one per `minimumMs`, however long each read
 * takes, and the read after a change still follows within `minimumMs`.
 */
export class PollSpacing {
  public intervalMs: number
  private last: string | undefined

  constructor(private readonly minimumMs: number, private readonly maximumMs: number) {
    this.intervalMs = minimumMs
  }

  /** Record a read that answered `state` after `elapsedMs` and return the pause due before the next read (`0` when none is). */
  public observe(state: string, elapsedMs: number): number {
    this.intervalMs = state === this.last ? Math.min(this.intervalMs * 2, this.maximumMs) : this.minimumMs
    this.last = state
    return Math.max(0, this.intervalMs - elapsedMs)
  }
}
