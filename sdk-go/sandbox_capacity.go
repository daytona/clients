// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// retrySandboxCapacity retries only definitive capacity refusals of sandbox
// create, start and resume submissions. The budget admits attempts; it never
// cuts short an admitted POST, whose actual outcome must remain observable.
func (c *Client) retrySandboxCapacity(ctx context.Context, request apiRequest, budget time.Duration) error {
	started := time.Now()
	backoff := time.Second
	for {
		err := c.api().do(ctx, request)
		if err != nil && ctx.Err() != nil {
			return transportError(ctx, ctx.Err())
		}
		var failure *Error
		if !errors.As(err, &failure) {
			return err
		}
		switch failure.StatusCode {
		case http.StatusServiceUnavailable:
		case http.StatusTooManyRequests:
			if failure.Code == CodeLimitExceeded {
				return err
			}
		default:
			return err
		}
		delay := failure.RetryAfter
		if !failure.retryAfterSet {
			delay = backoff
		}
		backoff = min(backoff*2, 10*time.Second)
		// Do not wait for a retry the remaining window cannot admit.
		// NoWait is negative, so it never admits even a zero-delay retry.
		if budget != WaitForever && budget-time.Since(started) <= delay {
			return err
		}
		if pauseErr := artifactPause(ctx, c, delay); pauseErr != nil {
			return pauseErr
		}
		if ctx.Err() != nil {
			return transportError(ctx, ctx.Err())
		}
		if budget != WaitForever && time.Since(started) >= budget {
			return err
		}
	}
}
