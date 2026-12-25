// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// imageCreateBudget accounts only for CreateFromBuild's explicit positive
// provisioning budget. Other image readiness waits never install one.
type imageCreateBudget struct {
	started               time.Time
	timeout               time.Duration
	buildTimeout          time.Duration
	pendingDeadlineLifted bool
}

func (b *imageCreateBudget) ready(ctx context.Context, images *Images, initial *Image) (*Image, int64, error) {
	imageID := initial.ID
	var image *Image
	var err error
	switch initial.Status {
	case ImageStatusReady, ImageStatusFailed, ImageStatusError:
		image, err = images.ready(ctx, initial, "image "+imageID+" build failed")
	case ImageStatusUnknown, ImageStatusQueued, ImageStatusPending, ImageStatusBuilding:
		waitCtx, cancel := artifactWaitContext(ctx, b.buildTimeout, buildTimeoutMessage)
		defer cancel()
		image, err = images.readyWithCreateBudget(waitCtx, initial, "image "+imageID+" build failed", b)
		err = buildTimeoutError(waitCtx, err, imageID)
	}
	if err != nil {
		return nil, 0, err
	}
	elapsed := time.Since(b.started).Seconds()
	if image.LastBuild != nil {
		elapsed -= image.LastBuild.Duration.Seconds()
	}
	remaining := int64(math.Floor(b.timeout.Seconds() - max(0, elapsed)))
	if remaining < 1 {
		return nil, 0, b.failure(imageID, true)
	}
	return image, remaining, nil
}

func (b *imageCreateBudget) pendingContext(ctx context.Context, image *Image) (context.Context, context.CancelFunc) {
	if b == nil {
		return ctx, func() {}
	}
	if b.pendingDeadlineLifted || (image.Status != ImageStatusQueued && image.Status != ImageStatusPending) {
		// A later queued or pending report can lag the running state already
		// observed.
		b.pendingDeadlineLifted = true
		return ctx, func() {}
	}
	return context.WithDeadlineCause(ctx, b.started.Add(b.timeout), b.failure(image.ID, false))
}

func (b *imageCreateBudget) failure(imageID string, ready bool) *ImageBuildTimeoutError {
	message := fmt.Sprintf(
		"image build did not start within CreateTimeout (%d s); no sandbox was created", b.timeout/time.Second,
	)
	if ready {
		message = fmt.Sprintf(
			"CreateTimeout (%d s) ran out while the image build waited to start; no sandbox was created",
			b.timeout/time.Second,
		)
	}
	failure := newSDKError(CodeRequestTimeout, 408, message)
	failure.Err = context.DeadlineExceeded
	return &ImageBuildTimeoutError{
		SDKError: failure,
		ImageID:  imageID,
	}
}

// imageQueueTimeoutError reports a build the server failed because no
// builder took it within its CreateTimeout; suffix ends the message.
func imageQueueTimeoutError(imageID, suffix string) *ImageBuildTimeoutError {
	message := "image build of " + imageID + " timed out waiting for a builder (" + createQueueTimedOut + ")" + suffix
	return &ImageBuildTimeoutError{
		SDKError: newSDKError(CodeRequestTimeout, 408, message),
		ImageID:  imageID,
		Reason:   createQueueTimedOut,
	}
}

// createFromBuildError says that no sandbox was created when the build's
// queue gave up.
func createFromBuildError(err error) error {
	var timeout *ImageBuildTimeoutError
	if errors.As(err, &timeout) && timeout.Reason == createQueueTimedOut {
		return imageQueueTimeoutError(timeout.ImageID, "; no sandbox was created")
	}
	return err
}

func imageCreateTimeoutError(ctx context.Context, err error) error {
	var queueTimeout *ImageBuildTimeoutError
	var failure *Error
	if err != nil && errors.As(context.Cause(ctx), &queueTimeout) && errors.As(err, &failure) &&
		failure.Source == SourceSDK && failure.Code == CodeRequestTimeout {
		return &ImageBuildTimeoutError{SDKError: failure, ImageID: queueTimeout.ImageID}
	}
	return err
}
