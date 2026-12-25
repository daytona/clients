// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// Wait observes the server until any requested state is reached (default started).
// A spent budget returns ErrRequestTimeout with source SDK (a terminal
// report still being confirmed then raises instead, see below); an incompatible
// terminal state returns *SandboxTerminalStateError, including its raw status
// and any reason read from the server. Unknown server states keep waiting.
// A terminal event without a reason borrows only a matching full read's
// reason, never an earlier event's explanation.
// An events socket's not-found returns ErrNotFound with source SDK only when
// the socket knew the sandbox (was_known) or this client has already seen a
// snapshot or event of it; a not-found for an id the socket has not seen yet
// leaves the wait to the batched reads, and one from a socket chosen from an
// earlier API response (a learned endpoint) is no answer: the sandbox is
// subscribed again on its region's socket first. A plain read answering 404,
// or a complete batched read that omits the sandbox, returns ErrNotFound too.
// An id no request can carry, or an id of another kind, returns
// ErrBadRequest before any request.
// How the wait observes the sandbox (the events socket, the one read that
// confirms a terminal report, the final check, the batched reads with no
// socket, the macOS read after started) is described in the README's "How
// waits work". A target state the socket reports ends the wait with no read;
// a terminal report that is not the wait's target is confirmed only while
// budget remains: with
// the budget spent, or when the confirming read fails (other than refused
// credentials, returned as ErrAuthentication or ErrForbidden, a closed
// client, returned as ErrClientClosed, a response that breaks the API
// contract, returned as ErrBadRequest, or a missing sandbox, returned as
// ErrNotFound except after a reported destroyed, which it confirms), the wait returns
// *SandboxTerminalStateError for the reported state. The handle takes a
// stream report's state and error message, keeping its other fields as of the
// last read (Refresh reloads them); a batched read also replaces every field
// it carries. Caller cancellation is never hidden. The events socket's own
// credential refusals (three closes in a row refusing the credential, or a
// stream ticket refused with 401 or 403) move its waits to the batched reads,
// where the API's own refusal (ErrAuthentication, ErrForbidden) ends them.
// A transient failure of a polling or batched read (no response, a client
// read timeout, HTTP 429 other than LIMIT_EXCEEDED, or a 5xx other than 501)
// is retried after a backoff of 200 ms doubling to 5 s, or RetryAfter when
// longer, within the budget; the last read failure is retained as the
// timeout's cause. Other failures, including any other 4xx, 501, and
// LIMIT_EXCEEDED, return at once, except that a batched read
// (GET /sandboxes/batch-wait) retries every 429, LIMIT_EXCEEDED included. Two reads are never retried: the final
// check's one read, and the read that confirms a terminal report (whose
// failure returns the reported state, as above).
func (s *Sandbox) Wait(ctx context.Context, opts *WaitOptions) error {
	return s.wait(ctx, opts, false)
}

// wait is Wait; with readAfterMacOSTarget (the create and fork waits) a macOS
// sandbox that comes up started is read once more for its boot mode and
// reservation, as after a start.
func (s *Sandbox) wait(ctx context.Context, opts *WaitOptions, readAfterMacOSTarget bool) error {
	if err := s.client.ensureOpen(); err != nil {
		return err
	}
	options := WaitOptions{}
	if opts != nil {
		options = *opts
	}
	states := options.Until
	if states == nil {
		states = []SandboxState{SandboxStateStarted}
	}
	budget, err := lifecycleWaitBudget(options.Timeout)
	if err != nil {
		return err
	}
	w, err := s.newWait("wait", states)
	if err != nil {
		return err
	}
	w.readAfterMacOSTarget = readAfterMacOSTarget
	if ctx.Err() != nil {
		return transportError(ctx, ctx.Err())
	}
	if budget == NoWait {
		return nil
	}
	w.deadline, w.contextDeadline = waitDeadline(ctx, budget)
	return w.run(ctx)
}

// readableID is the preflight of every lifecycle call and wait: the id as one
// path segment, refused before any request (NoWait included) when no request
// can carry it, or when the API refuses a read of it as an id of another kind
// with 400 (and a batched read that carries it with 400 for every id in the
// batch).
func readableID(id string) (string, error) {
	segment, err := pathSegment(id)
	if err != nil {
		return "", err
	}
	if err = idTooLong(id); err != nil {
		return "", err
	}
	if err = notASandboxID(id); err != nil {
		return "", err
	}
	return segment, nil
}

func (s *Sandbox) newWait(operation string, states []SandboxState) (*sandboxWait, error) {
	if len(states) == 0 {
		return nil, badRequest("wait requires at least one target state")
	}
	for _, state := range states {
		if _, err := waitWireState(state); err != nil {
			return nil, err
		}
	}
	segment, err := readableID(s.id)
	if err != nil {
		return nil, err
	}
	terminal := []SandboxState{SandboxStateDestroyed, SandboxStateError}
	if !slices.Contains(states, SandboxStateDestroyed) {
		terminal = append(terminal, SandboxStateDestroying)
	}
	return &sandboxWait{
		sandbox: s, operation: operation, path: "/sandboxes/" + segment,
		states: slices.Clone(states), terminal: terminal,
	}, nil
}

func (w *sandboxWait) run(ctx context.Context) error {
	if err := w.check(ctx); err != nil {
		return w.wakeTimeout(err)
	}
	region := w.sandbox.Info().Region
	if strings.EqualFold(strings.TrimSpace(region), "local") {
		region = ""
	}
	w.region = region
	events, release, activity := w.sandbox.client.stateSource.watch(ctx, w.sandbox.id, region)
	defer release()
	var retry waitReadRetry
	err := retry.finish(w.observe(ctx, sandboxWatch{events: events, activity: activity}, &retry))
	// A close or a cancellation that began as the wait ended wins over
	// whatever it ended with (its select may have taken either).
	if stopped := w.ended(ctx); stopped != nil {
		return stopped
	}
	return w.wakeTimeout(err)
}

func waitReadDecisive(err error) bool {
	var terminal *SandboxTerminalStateError
	var sdkError *Error
	return errors.As(err, &terminal) || errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrAuthentication) || errors.Is(err, ErrForbidden) ||
		errors.Is(err, ErrClientClosed) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &sdkError) && sdkError.Code == CodeRequestTimeout && sdkError.Source == "SDK")
}

func (w *sandboxWait) poll(ctx context.Context, retry *waitReadRetry) error {
	spacing := time.Duration(0)
	if !w.lastRead.IsZero() {
		spacing = w.spacing.current() - time.Since(w.lastRead)
		// The spacing never spends what is left: with less, the read is at once.
		if remaining := waitRemaining(w.deadline); remaining >= 0 && remaining <= spacing {
			spacing = 0
		}
		w.lastRead = time.Time{}
	}
	for {
		if err := w.pause(ctx, max(retry.remaining(), spacing)); err != nil {
			return retry.finish(err)
		}
		spacing = 0
		started := time.Now()
		outcome, err := w.read(ctx, waitReadOptions{deadline: w.deadline, longPoll: true})
		if err != nil {
			if stopped := w.retryReadError(ctx, err, retry); stopped != nil {
				return retry.finish(stopped)
			}
			// A retried read keeps the wait's spacing, whatever the backoff.
			spacing = w.spacing.current() - time.Since(started)
			continue
		}
		retry.succeeded()
		if decided, outcomeErr := w.readOutcome(outcome); decided {
			return outcomeErr
		}
		pause := w.spacing.observeRead(observedState(outcome), w.wakeQueued(outcome), time.Since(started))
		if err = w.pause(ctx, pause); err != nil {
			return retry.finish(err)
		}
	}
}

func (w *sandboxWait) pause(ctx context.Context, duration time.Duration) error {
	if remaining := waitRemaining(w.deadline); remaining >= 0 {
		duration = min(duration, remaining)
	}
	if duration <= 0 {
		return w.check(ctx)
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return transportError(ctx, ctx.Err())
	case <-w.sandbox.client.ctx.Done():
		return closedError()
	case <-timer.C:
		return nil
	}
}
