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
	case ImageStatusUnknown, ImageStatusPending, ImageStatusBuilding:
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
	if b.pendingDeadlineLifted || image.Status != ImageStatusPending {
		// A later pending report can lag the non-pending state already observed.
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

func imageCreateTimeoutError(ctx context.Context, err error) error {
	var queueTimeout *ImageBuildTimeoutError
	var failure *Error
	if err != nil && errors.As(context.Cause(ctx), &queueTimeout) && errors.As(err, &failure) &&
		failure.Source == SourceSDK && failure.Code == CodeRequestTimeout {
		return &ImageBuildTimeoutError{SDKError: failure, ImageID: queueTimeout.ImageID}
	}
	return err
}
