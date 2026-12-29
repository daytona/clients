// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// Image is a caller-owned observation of a reusable sandbox image.
type Image struct {
	// ID is the stable image identifier.
	ID string
	// Name is empty for an anonymous image.
	Name string
	// Anonymous reports whether the image has no permanent name.
	Anonymous bool
	// AvailableIn lists regions where the image is available; nil when the API
	// does not return them.
	//
	// Deprecated: the Daytona API will stop returning image and snapshot
	// regions. To choose where a sandbox runs, set the region when you create
	// it. If you chose a region when you made the image or snapshot, keep that
	// value and use it.
	AvailableIn []string
	// Bytes is the stored size, or nil when unreported.
	Bytes *int64
	// Class is the normalized operating-system class.
	Class ImageClass
	// RawClass preserves the server class.
	RawClass string
	// CreatedAt is the creation time.
	CreatedAt time.Time
	// UpdatedAt is the last update time.
	UpdatedAt time.Time
	// Error is the recorded build failure; "queue_timed_out" when no
	// builder took the build within its CreateTimeout.
	Error string
	// BuildStartedAt is when a builder took the build; zero while queued or
	// when unreported.
	BuildStartedAt time.Time
	// QueueWait is how long the build waited for a builder, measured once a
	// builder took it; nil while queued or when unreported.
	QueueWait *time.Duration
	// ExpiresAt is zero when expiry is unreported.
	ExpiresAt time.Time
	// LayerCount is nil when unreported.
	LayerCount *int64
	// Origin identifies how the image was created.
	Origin ImageOrigin
	// RawOrigin preserves the server origin.
	RawOrigin string
	// Region is the image's home region; empty when the API does not return it.
	//
	// Deprecated: the Daytona API will stop returning image and snapshot
	// regions. To choose where a sandbox runs, set the region when you create
	// it. If you chose a region when you made the image or snapshot, keep that
	// value and use it.
	Region string
	// Retention identifies its retention policy.
	Retention ImageRetention
	// RawRetention preserves the server retention policy.
	RawRetention string
	// Source describes its input, or nil when unreported.
	Source ImageSource
	// Status is the normalized build status.
	Status ImageStatus
	// RawStatus preserves the server status.
	RawStatus string
	// FormatVersion is the image format version.
	FormatVersion int64
	// FormatOutdated reports whether rebuilding is required.
	FormatOutdated bool
	// Platform reports whether this is a platform-provided image.
	Platform bool
	// Default reports whether this is the platform default.
	Default bool
	// Deprecated reports whether the image is deprecated.
	Deprecated bool
	// DiskGiB is the disk size in GiB, or nil when unreported.
	DiskGiB *float64
	// LastBuild is the image's newest build, or nil for an image that was not
	// built from a Dockerfile (every platform image included). In List results
	// it is read from the search index, so it can briefly lag a build that
	// just started or ended; Get reads it at once.
	LastBuild *ImageBuild
}

// ImageStatus is an image's build status; future values map to ImageStatusUnknown.
type ImageStatus string

const (
	// ImageStatusUnknown identifies a future server status.
	ImageStatusUnknown ImageStatus = "unknown"
	// ImageStatusQueued means the build waits for a builder; CreateTimeout
	// bounds that wait.
	ImageStatusQueued ImageStatus = "queued"
	// ImageStatusPending means the build is accepted and not yet running.
	ImageStatusPending ImageStatus = "pending"
	// ImageStatusBuilding means the build is running.
	ImageStatusBuilding ImageStatus = "building"
	// ImageStatusReady means the image can create sandboxes.
	ImageStatusReady ImageStatus = "ready"
	// ImageStatusFailed means the build failed.
	ImageStatusFailed ImageStatus = "failed"
	// ImageStatusError is the server's alternative failure status.
	ImageStatusError ImageStatus = "error"
)

// ImageClass identifies an image's operating-system class.
type ImageClass string

const (
	// ImageClassUnknown identifies a future class.
	ImageClassUnknown ImageClass = "unknown"
	// ImageClassLinux identifies Linux images.
	ImageClassLinux ImageClass = "linux"
	// ImageClassMacOS identifies macOS images.
	ImageClassMacOS ImageClass = "macos"
	// ImageClassWindows identifies Windows images.
	ImageClassWindows ImageClass = "windows"
)

// ImageOrigin identifies how an image was created.
type ImageOrigin string

const (
	// ImageOriginUnknown identifies a future origin.
	ImageOriginUnknown ImageOrigin = "unknown"
	// ImageOriginRegistry identifies a registry import.
	ImageOriginRegistry ImageOrigin = "registry"
	// ImageOriginDockerfile identifies a Dockerfile build.
	ImageOriginDockerfile ImageOrigin = "dockerfile"
	// ImageOriginCapture identifies a sandbox filesystem capture.
	ImageOriginCapture ImageOrigin = "capture"
	// ImageOriginWindows identifies a Windows image.
	ImageOriginWindows ImageOrigin = "windows"
	// ImageOriginMacOS identifies a macOS image.
	ImageOriginMacOS ImageOrigin = "macos"
)

// ImageRetention identifies an image's retention policy.
type ImageRetention string

const (
	// ImageRetentionUnknown identifies a future retention policy.
	ImageRetentionUnknown ImageRetention = "unknown"
	// ImageRetentionPermanent retains an image until deleted.
	ImageRetentionPermanent ImageRetention = "permanent"
	// ImageRetentionIdle removes an image after its idle window.
	ImageRetentionIdle ImageRetention = "idle"
)
