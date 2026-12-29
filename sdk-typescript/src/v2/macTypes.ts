/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type {
  MacReservationEndReason as END_REASONS,
  MacReservationFeature as FEATURES,
  MacReservationOrigin as ORIGINS,
  MacReservationStatus as STATUSES,
} from './gen/api-enums.js'

/** Physical CPU cores, memory, and sandbox disk capacity or usage. */
export interface MacResources {
  readonly cores: number
  readonly memoryMib: number
  readonly diskMib: number
}

/** A registered Mac model and the default sandbox size it provides. */
export interface MacModel {
  readonly id: string
  readonly name: string
  readonly cores: number
  readonly memoryMib: number
  readonly diskMib: number
  readonly sandboxDiskMib: number
  readonly maxSandboxes: number
  readonly defaultSize?: MacResources
}

/**
 * The price of one reservation term of a Mac model, in its price's currency:
 * `days` is the term length (1 or 30), `termCents` the price of one term for
 * one Mac rounded up to a whole cent, and `centsPerHour` the term's hourly
 * rate (a term bills 24 hours per day).
 */
export interface MacTermPrice {
  readonly days: number
  readonly centsPerHour: number
  readonly termCents: number
}

/** The price of reserving one Mac for a period. */
export interface MacPrice {
  readonly centsPerHour: number
  readonly periodCents: number
  readonly periodSeconds: number
  readonly currency: string
  /** The price of each term on sale for the model (`termDays` on a reservation create); absent when no term is on sale. */
  readonly termPrices?: readonly MacTermPrice[]
}

export interface MacCatalogModel {
  readonly model: MacModel
  /** Available Macs are advisory; another purchase can consume the capacity. */
  readonly available: number
  /** Absent when pricing is unavailable. */
  readonly price?: MacPrice
}

export interface MacCatalogRegion {
  readonly id: string
  readonly defaultModel: string
  /** True for Macs included without a reservation, false if this project does not include Macs. Omitted for rentals. */
  readonly included?: boolean
  readonly models: readonly MacCatalogModel[]
  /** Most periods one request can buy or add. Absent if the API does not report it. */
  readonly maxReservationPeriods?: number
}

/** The current macOS development attempt. Build and boot details are absent until reported. */
export interface MacDevelopment {
  /** How long a paused sandbox can keep its memory before it stops. */
  readonly pauseLimitSeconds: number
  /** When the paused sandbox will stop and release its memory, in RFC 3339 format. Its disk is kept. */
  readonly pauseDeadlineAt?: string
  readonly runnerBuild?: string
  readonly baseDigest?: string
  /** Last verified boot step, as reported by the API. */
  readonly bootStep?: string
  /** Progress or result of that step, as reported by the API. */
  readonly bootOutcome?: string
}

export interface MacCatalog {
  readonly regions: readonly MacCatalogRegion[]
}

export interface MacCatalogOptions {
  readonly region?: string
}

export type MacReservationStatus = (typeof STATUSES)[number] | 'unknown'
export type MacReservationEndReason = (typeof END_REASONS)[number] | 'unknown'
/** How the reservation was bought: explicitly or by auto-reserve. */
export type MacReservationOrigin = (typeof ORIGINS)[number] | 'unknown'
/** A create option that needs support from the reservation's Mac. */
export type MacReservationFeature = (typeof FEATURES)[number] | 'unknown'

/** The software on a reservation's Mac, as the Mac last reported it. */
export interface MacReservationSoftware {
  /**
   * The Daytona release the Mac's software belongs to. Builds between two releases report the same version; `buildSha`
   * tells them apart. Absent when the Mac did not report one.
   */
  readonly version?: string
  /** The build identifier of the Mac's software. Absent when the Mac did not report one. */
  readonly buildSha?: string
  /** When the Mac's software was built, an RFC 3339 string. Absent when unknown. */
  readonly builtAt?: string
  /**
   * The create options this Mac supports. A create that names the reservation and uses one that is not listed is
   * refused. A listed option does not mean that the Mac can take another sandbox now.
   */
  readonly features: readonly MacReservationFeature[]
  /** The options as the API sent them, in the same order; one this release does not know reads `unknown` in `features`. */
  readonly rawFeatures: readonly string[]
}

/** A dedicated-Mac reservation. Timestamps are RFC 3339 strings. */
export interface MacReservation {
  readonly id: string
  readonly orgId: string
  readonly projectId: string
  readonly region: string
  readonly autoRenew: boolean
  /** Whether automatic renewal also applies when no sandbox uses the Mac. */
  readonly autoRenewWhenEmpty?: boolean
  readonly slotsUsed: number
  readonly model?: string
  readonly capacity?: MacResources
  readonly resourcesUsed: MacResources
  readonly periodN: number
  readonly periodSeconds: number
  readonly createdAt: string
  readonly activatedAt?: string
  readonly pendingMacStartedAt?: string
  readonly periodStartedAt?: string
  readonly periodEnd?: string
  readonly reissuedAt?: string
  readonly endedAt?: string
  readonly renewalPending: boolean
  readonly renewalError?: string
  readonly status: MacReservationStatus
  readonly rawStatus: string
  readonly endReason?: MacReservationEndReason
  readonly rawEndReason?: string
  readonly origin: MacReservationOrigin
  readonly rawOrigin: string
  /**
   * The term length in days (1 or 30) the reservation was bought with;
   * automatic renewal adds one term of this length. Absent for a reservation
   * bought with periods.
   */
  readonly termDays?: number
  /**
   * The software on the reservation's Mac and the create options it supports, which can differ between the Macs of one
   * organization. Absent when the reservation is not active, when its Mac is offline, and when the API does not report
   * it. A Mac that has just stopped reporting can still show its last report.
   */
  readonly software?: MacReservationSoftware
}

/** Reservations created by one bulk purchase. */
export interface MacReservationBatch {
  readonly requested: number
  readonly reserved: number
  readonly reservations: readonly MacReservation[]
}

export interface ListReservationsOptions {
  readonly cursor?: string
  readonly limit?: number
}

export interface CreateReservationOptions {
  /** Region slug to reserve a Mac in. */
  readonly region: string
  /** Omitted uses the region's default model; unavailable models are not upgraded. */
  readonly model?: string
  /** Reuse this key on retries to avoid reserving and charging for a second Mac. */
  readonly idempotencyKey?: string
  /** Omitted uses the organization's auto-reserve setting at purchase time. */
  readonly autoRenew?: boolean
  /** How many 24-hour periods to buy per Mac, 1 to 30 (default 1). */
  readonly periods?: number
  /**
   * Buy one term per Mac instead of periods: 1 (24 hours) or 30 (30 days), the
   * terms the catalog prices (`MacPrice.termPrices`). Automatic renewal then
   * adds one term of the same length. Leave `periods` out; the API refuses both.
   * Any other value, `null` included, is refused before the request.
   */
  readonly termDays?: 1 | 30
  /** With auto-renew on, also renew when no sandbox uses the Mac (default false). */
  readonly autoRenewWhenEmpty?: boolean
}

export interface CreateReservationsBulkOptions extends CreateReservationOptions {
  /** How many Macs to reserve, 1 to 100. */
  readonly count: number
  /** The fewest Macs to accept, 1 to count. Omitted means all or nothing. */
  readonly minCount?: number
}

export interface RenewReservationOptions {
  /** Reuse this key and period count on retries to avoid paying twice. */
  readonly idempotencyKey?: string
  /** How many 24-hour periods to add, 1 to 30 (default 1). */
  readonly periods?: number
}

export interface UpdateReservationOptions {
  /** Omit to leave automatic renewal unchanged. */
  readonly autoRenew?: boolean
  /** Omit to leave renewal when no sandbox uses the Mac unchanged. */
  readonly autoRenewWhenEmpty?: boolean
}
