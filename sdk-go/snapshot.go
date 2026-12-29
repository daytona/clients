// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// Snapshot is a caller-owned observation of a saved sandbox's memory and disk.
type Snapshot struct {
	// ID is the stable snapshot identifier.
	ID string
	// Name is the snapshot name.
	Name string
	// Class is the normalized sandbox class.
	Class SnapshotClass
	// RawClass preserves the server class.
	RawClass string
	// Kind is the snapshot format.
	Kind SnapshotKind
	// RawKind preserves the server kind.
	RawKind string
	// AvailableIn lists regions where the snapshot is available; nil when the API
	// does not return them.
	//
	// Deprecated: the Daytona API will stop returning image and snapshot
	// regions. To choose where a sandbox runs, set the region when you create
	// it. If you chose a region when you made the image or snapshot, keep that
	// value and use it.
	AvailableIn []string
	// Region is the snapshot's home region; empty when the API does not return it.
	//
	// Deprecated: the Daytona API will stop returning image and snapshot
	// regions. To choose where a sandbox runs, set the region when you create
	// it. If you chose a region when you made the image or snapshot, keep that
	// value and use it.
	Region string
	// Status is its normalized readiness status.
	Status SnapshotStatus
	// RawStatus preserves the server status.
	RawStatus string
	// Error is the recorded failure.
	Error string
	// CreatedAt is the creation time.
	CreatedAt time.Time
	// UpdatedAt is the last update time.
	UpdatedAt time.Time
	// Bytes mirrors the API's bytes field. For measured disk data, use DiskBytes.
	Bytes *int64
	// MemoryBytes is the saved memory size, or nil when unreported.
	MemoryBytes *int64
	// DiskBytes is the measured disk data of the snapshot in bytes, or nil when unreported.
	DiskBytes *int64
	// SandboxID identifies the captured sandbox, when reported.
	SandboxID string
}

// SnapshotClass identifies a snapshot's operating-system class.
type SnapshotClass string

const (
	// SnapshotClassUnknown identifies a future class.
	SnapshotClassUnknown SnapshotClass = "unknown"
	// SnapshotClassLinux identifies Linux snapshots.
	SnapshotClassLinux SnapshotClass = "linux"
)

// SnapshotKind describes the captured state.
type SnapshotKind string

const (
	// SnapshotKindUnknown identifies a future kind.
	SnapshotKindUnknown SnapshotKind = "unknown"
	// SnapshotKindFull captures memory and disk.
	SnapshotKindFull SnapshotKind = "full"
)

// SnapshotStatus identifies snapshot readiness.
type SnapshotStatus string

const (
	// SnapshotStatusUnknown identifies a future status.
	SnapshotStatusUnknown SnapshotStatus = "unknown"
	// SnapshotStatusPending means capture is queued.
	SnapshotStatusPending SnapshotStatus = "pending"
	// SnapshotStatusCreating means capture is in progress.
	SnapshotStatusCreating SnapshotStatus = "creating"
	// SnapshotStatusReady means the snapshot is usable.
	SnapshotStatusReady SnapshotStatus = "ready"
	// SnapshotStatusFailed means capture failed.
	SnapshotStatusFailed SnapshotStatus = "failed"
	// SnapshotStatusError is the alternative failure status.
	SnapshotStatusError SnapshotStatus = "error"
)
