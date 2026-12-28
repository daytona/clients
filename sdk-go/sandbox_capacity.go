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
// The returned retry time excludes the final attempt's duration.
// beforeAttempt runs just before each attempt is sent.
func (c *Client) retrySandboxCapacity(
	ctx context.Context, request apiRequest, budget time.Duration, beforeAttempt func(),
) (time.Duration, error) {
	started := time.Now()
	attemptStarted := started
	backoff := time.Second
	for {
		beforeAttempt()
		err := c.api().do(ctx, request)
		if err != nil && ctx.Err() != nil {
			return attemptStarted.Sub(started), transportError(ctx, ctx.Err())
		}
		var failure *Error
		if !errors.As(err, &failure) {
			return attemptStarted.Sub(started), err
		}
		switch failure.StatusCode {
		case http.StatusServiceUnavailable:
		case http.StatusTooManyRequests:
			if failure.Code == CodeLimitExceeded {
				return attemptStarted.Sub(started), err
			}
		default:
			return attemptStarted.Sub(started), err
		}
		delay := failure.RetryAfter
		if !failure.retryAfterSet {
			delay = backoff
		}
		backoff = min(backoff*2, 10*time.Second)
		// Do not wait for a retry the remaining window cannot admit.
		// NoWait is negative, so it never admits even a zero-delay retry.
		if budget != WaitForever && budget-time.Since(started) <= delay {
			return attemptStarted.Sub(started), err
		}
		if pauseErr := artifactPause(ctx, c, delay); pauseErr != nil {
			return attemptStarted.Sub(started), pauseErr
		}
		if ctx.Err() != nil {
			return attemptStarted.Sub(started), transportError(ctx, ctx.Err())
		}
		nextAttempt := time.Now()
		if budget != WaitForever && nextAttempt.Sub(started) >= budget {
			return attemptStarted.Sub(started), err
		}
		attemptStarted = nextAttempt
	}
}
