// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package wait implements wait-by-default: poll a status
// getter until a predicate holds, bounded by a timeout that cancels nothing.
package wait

import (
	"context"
	"errors"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
)

// Until polls get every interval until done(status) is true or the timeout
// elapses. The getter may itself long-poll (server ?wait=) — the interval
// then only paces retries. Returns the last status.
func Until[T any](ctx context.Context, timeout, interval time.Duration, get func(ctx context.Context, remaining time.Duration) (T, error), done func(T) (bool, error), progress func(T)) (T, error) {
	return UntilBackoff(ctx, timeout, []time.Duration{interval}, get, done, progress)
}

// UntilBackoff is Until with an interval SCHEDULE: the n-th sleep uses
// schedule[n] and the last entry repeats — for routes with no server-side
// long-poll, where a minutes-long operation should not be polled at a
// sub-second cadence for its whole life (e.g. 2s, 5s, 10s, 10s, …).
func UntilBackoff[T any](ctx context.Context, timeout time.Duration, schedule []time.Duration, get func(ctx context.Context, remaining time.Duration) (T, error), done func(T) (bool, error), progress func(T)) (T, error) {
	if len(schedule) == 0 {
		schedule = []time.Duration{time.Second}
	}
	next := func(_ T, attempt int) time.Duration {
		return schedule[min(attempt, len(schedule)-1)]
	}
	return UntilPaced(ctx, timeout, Pacing[T]{Next: next}, get, done, progress)
}

// Pacing spaces the reads of UntilPaced.
type Pacing[T any] struct {
	// Next is the pause after the attempt-th read (from 0) that did not end
	// the wait, given what it read.
	Next func(status T, attempt int) time.Duration
	// Transient reports whether a failed read is sent again within the
	// timeout, and the pause before it; failures counts the failed reads in
	// a row (from 1). Nil: every failed read ends the wait.
	Transient func(err error, failures int) (time.Duration, bool)
	// Hint is the server's retry hint in a transient failure, when it gave
	// one: a hint longer than the time left returns the failure itself.
	// Nil: none is known.
	Hint func(err error) (time.Duration, bool)
}

// UntilPaced is Until with the pause after each read chosen by pacing, and
// failed reads it deems transient sent again while the timeout allows.
func UntilPaced[T any](ctx context.Context, timeout time.Duration, pacing Pacing[T], get func(ctx context.Context, remaining time.Duration) (T, error), done func(T) (bool, error), progress func(T)) (T, error) {
	var zero, last T
	attempt, failures := 0, 0
	deadline := time.Now().Add(timeout)
	// failed is the last of the transient failures since the last read that
	// answered: whichever exit the deadline takes, the timeout carries it.
	var failed error
	expired := func() error {
		if failed != nil {
			return ReadTimeoutError(timeout, failed)
		}
		return timeoutError(timeout)
	}
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return zero, expired()
		}
		getCtx, cancel := context.WithTimeout(ctx, remaining)
		s, err := get(getCtx, remaining)
		getterTimedOut := errors.Is(getCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		if getterTimedOut {
			// The read the deadline cut answered nothing: the failure
			// before it, if any, is the cause.
			return zero, expired()
		}
		var sleep time.Duration
		if err != nil {
			failures++
			retry, transient := time.Duration(0), false
			if pacing.Transient != nil && ctx.Err() == nil {
				retry, transient = pacing.Transient(err, failures)
			}
			if !transient {
				return zero, err
			}
			failed = err
			remaining = time.Until(deadline)
			if remaining <= 0 {
				return zero, expired()
			}
			if pacing.Hint != nil {
				if hint, ok := pacing.Hint(err); ok && hint >= remaining {
					// The server asks for more time than is left: its
					// refusal is the answer, not a timeout.
					return zero, err
				}
			}
			if retry >= remaining {
				return zero, expired()
			}
			sleep = retry
		} else {
			failures, failed = 0, nil
			last = s
			if time.Until(deadline) <= 0 {
				return s, timeoutError(timeout)
			}
			ok, err := done(s)
			if err != nil {
				return s, err
			}
			if ok {
				return s, nil
			}
			if progress != nil {
				progress(s)
			}
			remaining = time.Until(deadline)
			if remaining <= 0 {
				return s, timeoutError(timeout)
			}
			sleep = pacing.Next(s, attempt)
			attempt++
			if sleep > remaining {
				sleep = remaining
			}
		}
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return last, cerr.New(cerr.ExitInterrupted, "interrupted")
		case <-timer.C:
		}
	}
}

// ReadTimeoutError is the timeout of a wait whose last read failed and
// would have been sent again: it carries that failure, and its hint.
func ReadTimeoutError(timeout time.Duration, failure error) error {
	hint := cerr.DetailsOf(failure).Hint
	if hint == "" {
		hint = "the server keeps working; check on it with the resource's `get` command, or wait longer with a larger --timeout"
	}
	return cerr.Wrap(cerr.ExitTimeout, failure, "timed out after %s waiting for the operation to finish; the last read failed: %v", timeout, failure).
		WithHint("%s", hint)
}

func timeoutError(timeout time.Duration) error {
	return cerr.New(cerr.ExitTimeout, "timed out after %s waiting for the operation to finish", timeout).
		WithHint("the server keeps working; check on it with the resource's `get` command, or wait longer with a larger --timeout")
}
