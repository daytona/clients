// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"time"
)

// CreateFromBuildOptions configures an anonymous image build followed by a
// Linux sandbox create. Invalid options return ErrBadRequest before any request.
type CreateFromBuildOptions struct {
	// CreateOptions controls the sandbox; Region and CPUArch also apply to the build.
	CreateOptions
	// IdleExpiry sets anonymous image retention, as in BuildImageOptions:
	// zero omits it, WaitForever selects the server maximum, otherwise use
	// positive whole seconds. The sandbox Name does not name the image.
	IdleExpiry time.Duration
	// BuildTimeout bounds image readiness after build submission and its initial
	// lookup, excluding local archiving and upload. Zero or WaitForever has no
	// SDK deadline. The sandbox receives the full CreateOptions.Wait afterward.
	BuildTimeout time.Duration
}

// CreateFromBuild builds an anonymous image, waits until ready, then creates a
// Linux sandbox from its ID. All create options and the name-derived idempotency
// key are prepared before build options are validated or any billed request is
// sent. A nil builder or invalid option returns ErrBadRequest without a request.
// Region and CPUArch select both build and sandbox placement.
//
// BuildTimeout has its own readiness budget; it never consumes the sandbox's
// Wait budget. For a Dockerfile build, a positive CreateTimeout covers builder
// queueing and sandbox capacity waiting, excluding the build's reported run time
// (with no LastBuild reported, the whole image wait counts). Its clock starts after build
// submission and the initial lookup. While the image is pending, it also bounds
// readiness polls (queued counts as pending). Once any other state is observed, including an unknown
// state, only BuildTimeout bounds readiness, even if a later report is pending.
// At readiness, elapsed time less LastBuild.Duration (zero when absent), clamped to zero,
// is deducted from CreateTimeout, rounding the remainder down to whole seconds.
// That remaining budget replaces the positive CreateTimeout for sandbox create;
// the sandbox's Wait budget is unchanged.
// Spending the budget while pending or finding less than one second left at
// readiness returns ImageBuildTimeoutError with ImageID and creates no sandbox.
// An explicit zero CreateTimeout returns ErrBadRequest before build submission,
// for any builder. An omitted
// CreateTimeout leaves the server default for the sandbox step only;
// WaitForever (-1 on the wire) selects its server maximum for that step only.
// For a bare registry import, only BuildTimeout bounds the image wait; the full
// create timeout applies to the sandbox step.
// A failed build returns ImageBuildFailedError, including its image
// ID; an exhausted build budget returns ImageBuildTimeoutError, which names
// the still-building image and matches ErrRequestTimeout. Neither creates a
// sandbox. A suspended organization (ErrOrgSuspended) or a project at its
// monthly budget (ErrProjectBudgetExceeded) refuses a new Dockerfile build; a
// bare registry builder is an import, not refused there, and only the sandbox
// create can refuse it. Caller context cancellation applies to both stages.
//
// A Dockerfile build may wait for a builder (queued); one the server gives up
// on returns ImageBuildTimeoutError with Reason "queue_timed_out", and no
// sandbox is created.
//
// After image readiness, errors and returned handles behave exactly as Create
// (including queueing and *QueueTimeoutError):
// an accepted create returns its last observed handle even when its wait fails.
// Keep or delete every non-nil handle, including on caller cancellation; a lost
// create response carries the idempotency key in its uncertain-request error.
// The image is not deleted automatically; a returned sandbox's Info().Image
// identifies it. Delete sandboxes before deleting their images.
// Only the sandbox submission retries capacity refusals as on Create, sharing
// its Wait with submission and readiness; NoWait disables those retries. The
// build has its separate BuildTimeout budget and is not resubmitted.
func (c *Client) CreateFromBuild(
	ctx context.Context, builder *ImageBuilder, opts *CreateFromBuildOptions,
) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if builder == nil {
		return nil, badRequest("builder must not be nil")
	}
	options := CreateFromBuildOptions{}
	if opts != nil {
		options = *opts
	}
	prepared, err := prepareLinuxCreate("img_pending", options.CreateOptions)
	if err != nil {
		return nil, err
	}
	if prepared.body.CreateTimeout != nil && *prepared.body.CreateTimeout == 0 {
		return nil, badRequest("CreateTimeout must not be 0")
	}
	prepared.body.Key = createIdempotencyKey(prepared.body.Name, prepared.body.Key)
	buildOptions := BuildImageWaitOptions{
		BuildImageOptions: BuildImageOptions{
			BuilderSandbox: BuilderSandbox{Region: prepared.body.Region},
			CPUArch:        options.CPUArch, IdleExpiry: options.IdleExpiry,
		},
		Timeout: options.BuildTimeout,
	}
	images := c.Images()
	var image *Image
	_, registryImport := builder.registrySource()
	if !registryImport && prepared.body.CreateTimeout != nil && *prepared.body.CreateTimeout > 0 {
		if err = imageWaitDuration(buildOptions.Timeout); err != nil {
			return nil, err
		}
		image, err = images.Build(ctx, builder, &buildOptions.BuildImageOptions)
		if err != nil {
			return nil, err
		}
		budget := imageCreateBudget{
			started: time.Now(), timeout: time.Duration(*prepared.body.CreateTimeout) * time.Second,
			buildTimeout: buildOptions.Timeout,
		}
		var remaining int64
		image, remaining, err = budget.ready(ctx, images, image)
		if err != nil {
			return nil, createFromBuildError(err)
		}
		prepared.body.CreateTimeout = &remaining
	} else {
		image, err = images.BuildAndWait(ctx, builder, &buildOptions)
	}
	if err != nil {
		return nil, createFromBuildError(err)
	}
	prepared.body.Image = image.ID
	return c.submitCreate(ctx, prepared)
}
