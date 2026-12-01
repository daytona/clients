// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

// retrySandboxTransition repeats only a request (an artifact POST, or an image
// or snapshot DELETE) the server explicitly refused before acting. The
// 30-second window admits retries; an admitted request keeps the API request
// timeout and caller context, matching the SDKs. Readiness waits begin after
// acceptance.
func retrySandboxTransition(ctx context.Context, attempt func() error) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := cerr.FromContext(ctx); err != nil {
			return err
		}
		err := attempt()
		var refusal *api.APIError
		if !errors.As(err, &refusal) || refusal.Code != "SANDBOX_TRANSITION_IN_PROGRESS" {
			return err
		}
		seconds, _ := refusal.Body["retry_after_seconds"].(float64)
		if seconds != math.Trunc(seconds) {
			seconds = 1
		}
		delay := time.Duration(min(max(seconds, 1), 5) * float64(time.Second))
		// A retry the window cannot admit after the full pause is not worth
		// waiting for: the refusal returns at once.
		if time.Until(deadline) <= delay {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return cerr.FromContext(ctx)
		case <-timer.C:
		}
		// A late wake-up past the window admits no further request; a caller
		// cancellation that raced the timer keeps its own exit.
		if !time.Now().Before(deadline) {
			if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
				return ctxErr
			}
			return err
		}
	}
}
