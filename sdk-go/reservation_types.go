// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// MacReservation is a caller-owned observation of a dedicated-Mac reservation.
// Optional timestamps are zero when absent. Reservations are billed per period.
type MacReservation struct {
	// ID identifies the reservation.
	ID string
	// OrgID identifies the owning organization.
	OrgID string
	// ProjectID identifies the owning project.
	ProjectID string
	// Region is the reservation's region.
	Region string
	// AutoRenew reports whether the reservation renews automatically.
	AutoRenew bool
	// AutoRenewWhenEmpty reports whether auto-renew also applies when no sandbox
	// uses the Mac. Nil means the API did not report the setting.
	AutoRenewWhenEmpty *bool
	// SlotsUsed counts occupied sandbox slots.
	SlotsUsed int64
	// Model is the model slug, or empty when unreported.
	Model string
	// Capacity is nil when physical capacity is unreported.
	Capacity *MacResources
	// ResourcesUsed is the current resource usage.
	ResourcesUsed MacResources
	// PeriodN counts confirmed charges, starting at one for the purchase.
	PeriodN int64
	// Period is the billing-period duration.
	Period time.Duration
	// CreatedAt is the creation timestamp.
	CreatedAt time.Time
	// ActivatedAt is the activation timestamp.
	ActivatedAt time.Time
	// PendingMacStartedAt is when Mac assignment began.
	PendingMacStartedAt time.Time
	// PeriodStartedAt is when the first paid period began.
	PeriodStartedAt time.Time
	// PeriodEnd is when all purchased time ends unless renewed.
	PeriodEnd time.Time
	// ReissuedAt is the latest reissue timestamp.
	ReissuedAt time.Time
	// EndedAt is when the reservation ended.
	EndedAt time.Time
	// RenewalPending reports a pending renewal.
	RenewalPending bool
	// RenewalError is the server's renewal error, if any.
	RenewalError string
	// Status is the normalized reservation state.
	Status MacReservationStatus
	// RawStatus preserves the server state verbatim.
	RawStatus string
	// EndReason is empty when absent, otherwise normalized.
	EndReason MacReservationEndReason
	// RawEndReason preserves the server end reason verbatim.
	RawEndReason string
	// Origin is the normalized purchase origin.
	Origin MacReservationOrigin
	// RawOrigin preserves the server origin verbatim.
	RawOrigin string
	// TermDays is the term length in days (1 or 30) the reservation was
	// bought with; automatic renewal adds one term of this length. Zero for a
	// reservation bought with periods.
	TermDays int64
	// Software is the software on the reservation's Mac and the create options it
	// supports, which can differ between the Macs of one organization. Nil when
	// the reservation is not active, when its Mac is offline, and when the API
	// does not report it. A Mac that has just stopped reporting can still show its
	// last report.
	Software *MacReservationSoftware
}

// MacReservationSoftware is the software on a reservation's Mac, as the Mac last
// reported it.
type MacReservationSoftware struct {
	// Version is the Daytona release the software belongs to, or empty when
	// unreported. Builds between two releases report the same version; BuildSHA
	// tells them apart.
	Version string
	// BuildSHA is the build identifier, or empty when unreported.
	BuildSHA string
	// BuiltAt is when the software was built, or zero when unknown.
	BuiltAt time.Time
	// Features lists the create options this Mac supports. A create that names
	// the reservation and uses one that is not listed is refused. A listed option
	// does not mean that the Mac can take another sandbox now.
	Features []MacReservationFeature
	// RawFeatures preserves the server's options verbatim, in the same order.
	RawFeatures []string
}

// MacReservationBatch contains the results of a single bulk purchase.
type MacReservationBatch struct {
	// Requested is the number requested.
	Requested int64
	// Reserved is the number purchased.
	Reserved int64
	// Reservations contains the purchased reservations.
	Reservations []MacReservation
}

// CreateReservationOptions controls an optional model, renewal policy and retry key.
type CreateReservationOptions struct {
	// Model is a registered model slug; empty selects the region's default.
	// An unavailable model is never upgraded.
	Model string
	// AutoRenew overrides the organization's setting; nil uses that setting.
	AutoRenew *bool
	// AutoRenewWhenEmpty renews an empty Mac when AutoRenew is on. Nil uses the server default (false).
	AutoRenewWhenEmpty *bool
	// Periods is the number of periods to buy, up to the region's MaxReservationPeriods. Zero buys one.
	Periods int
	// TermDays buys one term instead of periods: 1 (24 hours) or 30 (30 days),
	// the terms the catalog prices (MacPrice.TermPrices). Automatic renewal then
	// adds one term of the same length. Zero omits it; any other value is
	// ErrBadRequest before the request. Leave Periods zero with TermDays; the
	// API refuses both, and decides which terms a model sells.
	TermDays int
	// IdempotencyKey is reused on retries to avoid buying a second Mac.
	// Empty generates a fresh key for this call.
	IdempotencyKey string
}

// CreateReservationsBulkOptions controls a bulk reservation purchase.
type CreateReservationsBulkOptions struct {
	// Model is a registered model slug; empty selects the region's default.
	Model string
	// AutoRenew overrides the organization's setting; nil uses that setting.
	AutoRenew *bool
	// AutoRenewWhenEmpty renews each empty Mac when AutoRenew is on. Nil uses the server default (false).
	AutoRenewWhenEmpty *bool
	// Periods is the number of periods per Mac, up to the region's MaxReservationPeriods. Zero buys one.
	Periods int
	// TermDays buys one term per Mac instead of periods, as in
	// CreateReservationOptions.TermDays. Zero omits it.
	TermDays int
	// IdempotencyKey avoids another purchase on retry; empty generates a key.
	IdempotencyKey string
	// MinCount is the fewest Macs to accept, from 1 to count; zero requires count.
	MinCount int
}

// RenewReservationOptions controls the number of periods and safe retries of a billed renewal.
type RenewReservationOptions struct {
	// IdempotencyKey and Periods must match on retries to avoid paying twice.
	// Empty generates a fresh key for this call.
	IdempotencyKey string
	// Periods is the number of periods to add, up to the region's MaxReservationPeriods. Zero adds one.
	Periods int
}

// UpdateReservationOptions changes one or both renewal settings.
type UpdateReservationOptions struct {
	// AutoRenew controls automatic renewal. Nil leaves it unchanged.
	AutoRenew *bool
	// AutoRenewWhenEmpty controls whether auto-renew applies when no sandbox
	// uses the Mac. Nil leaves it unchanged.
	AutoRenewWhenEmpty *bool
}

// ListReservationsOptions selects one page of reservations.
type ListReservationsOptions struct {
	// Cursor is the opaque continuation cursor.
	Cursor string
	// Limit is 1–200; zero uses the server default.
	Limit int
}
