// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"

	"golang.org/x/sync/singleflight"
)

// authFlights coalesces network work without caching failures or allowing a
// cancelled initiator to poison another request's live context. The work
// runs on the initiator's context, whose redaction set records every
// credential it uses; its error is scrubbed with that set before any waiting
// request receives it.
type authFlights[T any] struct {
	group singleflight.Group
	// waiting, when set, runs once a request waits on a flight (tests).
	waiting func()
}

type authFlightResult[T any] struct {
	value     T
	callerErr error
}

func (f *authFlights[T]) do(ctx context.Context, key string, run func(context.Context) (T, error)) (T, error) {
	var zero T
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		ch := f.group.DoChan(key, func() (any, error) {
			flight := WithTokenRedaction(ctx, "")
			value, err := run(flight)
			return authFlightResult[T]{value: value, callerErr: ctx.Err()}, ShareableError(flight, err)
		})
		if f.waiting != nil {
			f.waiting()
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case result := <-ch:
			if err := ctx.Err(); err != nil {
				return zero, err
			}
			value, ok := result.Val.(authFlightResult[T])
			if !ok {
				return zero, authUnavailable()
			}
			if result.Err != nil && value.callerErr != nil && ctx.Err() == nil {
				continue
			}
			return value.value, result.Err
		}
	}
}
