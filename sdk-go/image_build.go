// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"iter"
	"math"
	"net/http"
	"time"
)

// ImageBuild is one build of an image: one run of its Dockerfile on a
// dedicated builder. Cause and Error are set only for a failed build; EndedAt
// is zero and Billable nil while the build runs. A build that failed because
// of the platform is not charged.
type ImageBuild struct {
	// ID is the build identifier.
	ID string
	// ImageID is the image the build belongs to.
	ImageID string
	// Status is the normalized build status.
	Status ImageBuildStatus
	// RawStatus preserves the server status.
	RawStatus string
	// CPU is the builder's reserved CPU, in cores.
	CPU float64
	// MemoryMiB is the builder's reserved memory in MiB.
	MemoryMiB int64
	// Region is the region the build ran in.
	Region string
	// StartedAt is when the builder started.
	StartedAt time.Time
	// Duration is how long the build ran; while it runs, the time elapsed so far.
	Duration time.Duration
	// ChargeStatus is where the build's charge stands.
	ChargeStatus ImageBuildChargeStatus
	// RawChargeStatus preserves the server charge status.
	RawChargeStatus string
	// CreatedAt is when the build was recorded.
	CreatedAt time.Time
	// UpdatedAt is when the build was last updated.
	UpdatedAt time.Time
	// Cause is who caused a failed build; empty unless the build failed.
	Cause ImageBuildCause
	// RawCause preserves the server cause; empty unless the build failed.
	RawCause string
	// Error is why the build failed; empty unless the build failed.
	Error string
	// EndedAt is when the build's outcome was decided; zero while it runs.
	EndedAt time.Time
	// Billable reports whether the build is charged; nil while it runs.
	Billable *bool
}

// ImageBuildStatus is an image build's status; future values map to
// ImageBuildStatusUnknown.
type ImageBuildStatus string

const (
	// ImageBuildStatusUnknown identifies a future server status.
	ImageBuildStatusUnknown ImageBuildStatus = "unknown"
	// ImageBuildStatusRunning means the build is running.
	ImageBuildStatusRunning ImageBuildStatus = "running"
	// ImageBuildStatusSucceeded means the build produced the image.
	ImageBuildStatusSucceeded ImageBuildStatus = "succeeded"
	// ImageBuildStatusFailed means the build failed; Cause says who caused it.
	ImageBuildStatusFailed ImageBuildStatus = "failed"
)

// ImageBuildCause is who caused a failed image build; empty means absent and
// future values map to ImageBuildCauseUnknown.
type ImageBuildCause string

const (
	// ImageBuildCauseUnknown identifies a future server cause.
	ImageBuildCauseUnknown ImageBuildCause = "unknown"
	// ImageBuildCauseBuildCommand means a Dockerfile build command failed.
	ImageBuildCauseBuildCommand ImageBuildCause = "build_command"
	// ImageBuildCauseBuildDeadline means the build ran past its time limit.
	ImageBuildCauseBuildDeadline ImageBuildCause = "build_deadline"
	// ImageBuildCauseImageTooLarge means the image exceeded the size limit.
	ImageBuildCauseImageTooLarge ImageBuildCause = "image_too_large"
	// ImageBuildCausePlatform means the platform failed the build.
	ImageBuildCausePlatform ImageBuildCause = "platform"
)

// ImageBuildChargeStatus is where an image build's charge stands; future
// values map to ImageBuildChargeStatusUnknown.
type ImageBuildChargeStatus string

const (
	// ImageBuildChargeStatusUnknown identifies a future server charge status.
	ImageBuildChargeStatusUnknown ImageBuildChargeStatus = "unknown"
	// ImageBuildChargeStatusPending means the charge is not sent yet.
	ImageBuildChargeStatusPending ImageBuildChargeStatus = "pending"
	// ImageBuildChargeStatusSent means the charge was sent.
	ImageBuildChargeStatusSent ImageBuildChargeStatus = "sent"
	// ImageBuildChargeStatusDryRun means the charge was recorded without billing.
	ImageBuildChargeStatusDryRun ImageBuildChargeStatus = "dry_run"
	// ImageBuildChargeStatusOff means billing is off for the build.
	ImageBuildChargeStatusOff ImageBuildChargeStatus = "off"
	// ImageBuildChargeStatusNotBillable means the build is not charged.
	ImageBuildChargeStatusNotBillable ImageBuildChargeStatus = "not_billable"
	// ImageBuildChargeStatusFailed means sending the charge failed.
	ImageBuildChargeStatusFailed ImageBuildChargeStatus = "failed"
	// ImageBuildChargeStatusReversed means the charge was reversed.
	ImageBuildChargeStatusReversed ImageBuildChargeStatus = "reversed"
)

// ListImageBuildsOptions selects one page of an image's builds. Zero values
// use server defaults.
type ListImageBuildsOptions struct {
	// Cursor is the opaque continuation cursor.
	Cursor string
	// Limit is 1–200; zero uses the server default.
	Limit int
}

// ListBuilds returns one page of an image's builds, by the image's ID or name,
// newest first. Each build is one run of the image's Dockerfile on a dedicated
// builder; an image that was not built from a Dockerfile has no builds. A
// missing image returns ErrNotFound.
func (s *Images) ListBuilds(
	ctx context.Context, image string, opts *ListImageBuildsOptions,
) (*Page[ImageBuild], error) {
	segment, err := pathSegment(image)
	if err != nil {
		return nil, err
	}
	options := ListImageBuildsOptions{}
	if opts != nil {
		options = *opts
	}
	query, err := pageQuery(options.Cursor, options.Limit)
	if err != nil {
		return nil, err
	}
	var raw JSONValue
	if err = s.client.api().do(ctx, apiRequest{
		Method: http.MethodGet, Path: "/images/" + segment + "/builds", Query: query, Result: &raw,
	}); err != nil {
		return nil, err
	}
	return artifactPage(raw, "image_builds", func(raw JSONValue) (ImageBuild, error) {
		build, parseErr := parseImageBuild(raw)
		if parseErr != nil {
			return ImageBuild{}, parseErr
		}
		return *build, nil
	})
}

// ListBuildsAll lazily visits every build of an image, newest first, stopping
// on cancellation, a repeated cursor, or when the consumer breaks. Options are
// copied at the call.
func (s *Images) ListBuildsAll(
	ctx context.Context, image string, opts *ListImageBuildsOptions,
) iter.Seq2[ImageBuild, error] {
	options := ListImageBuildsOptions{}
	if opts != nil {
		options = *opts
	}
	return paginate(ctx, options.Cursor, func(ctx context.Context, cursor string) (*Page[ImageBuild], error) {
		pageOptions := options
		pageOptions.Cursor = cursor
		return s.ListBuilds(ctx, image, &pageOptions)
	})
}

func parseImageBuild(raw JSONValue) (*ImageBuild, error) {
	object, err := parseObject(raw, "image build")
	if err != nil {
		return nil, err
	}
	build := &ImageBuild{}
	for _, entry := range []struct {
		name     string
		target   *string
		required bool
	}{
		{"id", &build.ID, true},
		{"image_id", &build.ImageID, true},
		{"status", &build.RawStatus, true},
		{"region_id", &build.Region, true},
		{"charge_status", &build.RawChargeStatus, true},
		{"cause", &build.RawCause, false},
		{"error", &build.Error, false},
	} {
		if *entry.target, err = field[string](object, entry.name, entry.required); err != nil {
			return nil, err
		}
	}
	if build.CPU, err = field[float64](object, "cpu", true); err != nil {
		return nil, err
	}
	if build.MemoryMiB, err = integerField(object, "memory_mib", true); err != nil {
		return nil, err
	}
	if build.MemoryMiB < math.MinInt32 || build.MemoryMiB > math.MaxInt32 {
		return nil, badRequest("response field memory_mib must be a 32-bit integer")
	}
	seconds, err := integerField(object, "duration_seconds", true)
	if err != nil {
		return nil, err
	}
	if seconds > math.MaxInt64/int64(time.Second) || seconds < math.MinInt64/int64(time.Second) {
		return nil, badRequest("response field duration_seconds is out of range")
	}
	build.Duration = time.Duration(seconds) * time.Second
	if present(object["billable"]) {
		billable, billableErr := field[bool](object, "billable", true)
		if billableErr != nil {
			return nil, billableErr
		}
		build.Billable = &billable
	}
	if err = imageBuildTimes(object, build); err != nil {
		return nil, err
	}
	build.Status = imageBuildStatus(build.RawStatus)
	build.ChargeStatus = imageBuildChargeStatus(build.RawChargeStatus)
	if present(object["cause"]) {
		build.Cause = imageBuildCause(build.RawCause)
	}
	return build, nil
}

func imageBuildTimes(object jsonObject, build *ImageBuild) error {
	for _, entry := range []struct {
		name     string
		target   *time.Time
		required bool
	}{
		{"started_at", &build.StartedAt, true},
		{"created_at", &build.CreatedAt, true},
		{"updated_at", &build.UpdatedAt, true},
		{"ended_at", &build.EndedAt, false},
	} {
		if entry.required && !present(object[entry.name]) {
			return badRequest("response field " + entry.name + " is required")
		}
		value, err := timestampField(object, entry.name)
		if err != nil {
			return err
		}
		*entry.target = value
	}
	return nil
}

func imageBuildStatus(raw string) ImageBuildStatus {
	switch ImageBuildStatus(raw) {
	case ImageBuildStatusUnknown, ImageBuildStatusRunning, ImageBuildStatusSucceeded, ImageBuildStatusFailed:
		return ImageBuildStatus(raw)
	default:
		return ImageBuildStatusUnknown
	}
}

func imageBuildCause(raw string) ImageBuildCause {
	switch ImageBuildCause(raw) {
	case ImageBuildCauseUnknown, ImageBuildCauseBuildCommand, ImageBuildCauseBuildDeadline,
		ImageBuildCauseImageTooLarge, ImageBuildCausePlatform:
		return ImageBuildCause(raw)
	default:
		return ImageBuildCauseUnknown
	}
}

func imageBuildChargeStatus(raw string) ImageBuildChargeStatus {
	switch ImageBuildChargeStatus(raw) {
	case ImageBuildChargeStatusUnknown, ImageBuildChargeStatusPending, ImageBuildChargeStatusSent,
		ImageBuildChargeStatusDryRun,
		ImageBuildChargeStatusOff, ImageBuildChargeStatusNotBillable, ImageBuildChargeStatusFailed,
		ImageBuildChargeStatusReversed:
		return ImageBuildChargeStatus(raw)
	default:
		return ImageBuildChargeStatusUnknown
	}
}
