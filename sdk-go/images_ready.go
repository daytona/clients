// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"
)

// Pull imports a registry reference and waits for readiness by default.
// Wait=false returns the initial observation. Failed imports raise
// ImageBuildFailedError; an exhausted total budget raises ErrRequestTimeout.
func (s *Images) Pull(ctx context.Context, ref string, opts *PullImageOptions) (*Image, error) {
	options := PullImageOptions{}
	if opts != nil {
		options = *opts
	}
	if err := imageWaitDuration(options.Timeout); err != nil {
		return nil, err
	}
	wait := options.Wait == nil || *options.Wait
	pullCtx, cancel := artifactWaitContext(ctx, options.Timeout, "image pull did not finish before timeout")
	defer cancel()
	var lookup func(context.Context, string) (*Image, error)
	if wait {
		// A waiting pull retries its first lookup like its readiness holds.
		lookup = s.retriedLookup
	}
	image, err := s.build(pullCtx, NewImageBuilder(ref), &options.BuildImageOptions, lookup)
	if err != nil {
		return nil, artifactWaitError(pullCtx, err)
	}
	if err = pullCtx.Err(); err != nil {
		return nil, artifactWaitError(pullCtx, transportError(pullCtx, err))
	}
	if !wait {
		return image, nil
	}
	return s.ready(pullCtx, image, "image pull "+image.ID+" failed")
}

// BuildAndWait builds an image and waits until ready, raising
// ImageBuildFailedError with the image ID and recorded error on failure.
// A build that waits for a builder is queued, then pending; when no builder
// takes it within its CreateTimeout the server fails it, and the wait returns
// ImageBuildTimeoutError with Reason "queue_timed_out".
// An exhausted Timeout returns ImageBuildTimeoutError with the image ID (the
// build keeps running); it matches ErrRequestTimeout. A suspended organization
// (ErrOrgSuspended) or a project at its monthly budget (ErrProjectBudgetExceeded)
// refuses a new Dockerfile build; a bare registry builder is an import and is
// not refused.
// Its readiness timeout starts after Build, so context upload keeps its own
// bounds. A subsequent sandbox create should use image.ID and the same region.
func (s *Images) BuildAndWait(ctx context.Context, builder *ImageBuilder, opts *BuildImageWaitOptions) (*Image, error) {
	options := BuildImageWaitOptions{}
	if opts != nil {
		options = *opts
	}
	if err := imageWaitDuration(options.Timeout); err != nil {
		return nil, err
	}
	image, err := s.Build(ctx, builder, &options.BuildImageOptions)
	if err != nil {
		return nil, err
	}
	switch image.Status {
	case ImageStatusReady:
		return image, nil
	case ImageStatusFailed, ImageStatusError:
		return s.ready(ctx, image, "image "+image.ID+" build failed")
	case ImageStatusUnknown, ImageStatusQueued, ImageStatusPending, ImageStatusBuilding:
	}
	waitCtx, cancel := artifactWaitContext(ctx, options.Timeout, buildTimeoutMessage)
	defer cancel()
	ready, err := s.ready(waitCtx, image, "image "+image.ID+" build failed")
	return ready, buildTimeoutError(waitCtx, err, image.ID)
}

const buildTimeoutMessage = "image build did not finish before timeout"

// buildTimeoutError names the still-building image when the build budget
// ended the wait: waitCtx's cause is the budget's own timeout, which a caller
// cancellation arriving afterwards does not replace (and a caller context that
// ended first leaves as its own cause).
func buildTimeoutError(waitCtx context.Context, err error, imageID string) error {
	var budget, timeout *Error
	if err == nil || !errors.As(context.Cause(waitCtx), &budget) || budget.Source != SourceSDK ||
		budget.Code != CodeRequestTimeout || budget.Message != buildTimeoutMessage ||
		!errors.As(err, &timeout) || timeout.Source != SourceSDK || timeout.Code != CodeRequestTimeout {
		return err
	}
	return &ImageBuildTimeoutError{SDKError: timeout, ImageID: imageID}
}

// ready waits for initial to settle; failed is the message for a failure the
// server recorded no error for.
func (s *Images) ready(ctx context.Context, initial *Image, failed string) (*Image, error) {
	return s.readyWithCreateBudget(ctx, initial, failed, nil)
}

func (s *Images) readyWithCreateBudget(
	ctx context.Context, initial *Image, failed string, budget *imageCreateBudget,
) (*Image, error) {
	image := initial
	poll := imageReadyPoll{images: s, budget: budget}
	for {
		if err := ctx.Err(); err != nil {
			return nil, artifactRetryError(ctx, transportError(ctx, err), poll.retry.lastErr)
		}
		switch image.Status {
		case ImageStatusReady:
			return image, nil
		case ImageStatusFailed, ImageStatusError:
			if image.Error == createQueueTimedOut {
				return nil, imageQueueTimeoutError(image.ID, "")
			}
			message := image.Error
			if message == "" {
				message = failed
			}
			return nil, &ImageBuildFailedError{
				SDKError: newSDKError(CodeImageBuildFailed, 409, message),
				ImageID:  image.ID, BuildError: image.Error,
			}
		case ImageStatusUnknown, ImageStatusQueued, ImageStatusPending, ImageStatusBuilding:
		}
		next, err := poll.next(ctx, image)
		if err != nil {
			return nil, err
		}
		image = next
	}
}

type imageReadyPoll struct {
	images *Images
	budget *imageCreateBudget
	retry  readBackoff
}

func (p *imageReadyPoll) next(ctx context.Context, image *Image) (result *Image, resultErr error) {
	pollCtx, cancel := p.budget.pendingContext(ctx, image)
	defer func() {
		if p.budget != nil {
			resultErr = imageCreateTimeoutError(pollCtx, resultErr)
		}
		cancel()
	}()
	if err := pollCtx.Err(); err != nil {
		return nil, artifactRetryError(pollCtx, transportError(pollCtx, err), p.retry.lastErr)
	}
	started := time.Now()
	next, err := p.images.hold(pollCtx, image.ID)
	if err != nil {
		pause, retryable := p.retry.next(pollCtx, err)
		if !retryable {
			return nil, artifactRetryError(pollCtx, err, p.retry.lastErr)
		}
		// Never sooner than the one-second poll spacing, whatever the backoff.
		pause = max(pause, time.Second-time.Since(started))
		if err = artifactPause(pollCtx, p.images.client, pause); err != nil {
			return nil, artifactRetryError(pollCtx, err, p.retry.lastErr)
		}
		return image, nil
	}
	p.retry.succeeded()
	cancel()
	pollCtx, cancel = p.budget.pendingContext(ctx, next)
	switch next.Status {
	case ImageStatusReady, ImageStatusFailed, ImageStatusError:
	case ImageStatusUnknown, ImageStatusQueued, ImageStatusPending, ImageStatusBuilding:
		if err = artifactPause(pollCtx, p.images.client, time.Second-time.Since(started)); err != nil {
			return nil, artifactRetryError(pollCtx, err, p.retry.lastErr)
		}
	}
	return next, nil
}

// retriedLookup reads an image, retrying a transient failure within ctx.
func (s *Images) retriedLookup(ctx context.Context, id string) (*Image, error) {
	var retry readBackoff
	for {
		image, err := s.Get(ctx, id, nil)
		if err == nil {
			return image, nil
		}
		pause, retryable := retry.next(ctx, err)
		if !retryable {
			return nil, artifactRetryError(ctx, err, retry.lastErr)
		}
		if err = artifactPause(ctx, s.client, pause); err != nil {
			return nil, artifactRetryError(ctx, err, retry.lastErr)
		}
	}
}

func (s *Images) hold(ctx context.Context, id string) (*Image, error) {
	path, err := artifactPath("/images", id)
	if err != nil {
		return nil, err
	}
	hold, timeout := artifactHold(ctx)
	request := apiRequest{
		Query:   url.Values{"wait": {"ready"}, "timeout_ms": {strconv.FormatInt(wireMilliseconds(hold), 10)}},
		Timeout: timeout,
	}
	reader := artifactReader[*Image]{s.client, path, parseImage}
	return reader.read(ctx, request)
}
