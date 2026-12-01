// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"
)

type waitReadOptions struct {
	deadline time.Time
	longPoll bool
}

type waitReadResult struct {
	detail sandboxObservation
	err    error
	// elapsed is how long the request took, for the wait's poll spacing.
	elapsed time.Duration
}

func (w *sandboxWait) readRequest(ctx context.Context, options waitReadOptions) (apiRequest, error) {
	remaining := waitRemaining(options.deadline)
	if remaining == 0 {
		return apiRequest{}, w.expiredAt(ctx, options.deadline)
	}
	budget := w.sandbox.client.config.timeout
	spec := apiRequest{Path: w.path}
	targets := slices.Compact(slices.Sorted(slices.Values(w.states)))
	if options.longPoll && (budget <= 0 || budget > waitSlice) {
		budget = waitSlice
	}
	if options.longPoll && len(targets) == 1 {
		target, err := waitWireState(targets[0])
		if err != nil {
			return apiRequest{}, err
		}
		hold := waitSlice
		if remaining > 0 {
			hold = min(hold, remaining)
		}
		spec.Query = url.Values{
			w.waitQueryKey(targets[0]): {target}, "timeout_ms": {strconv.FormatInt(wireMilliseconds(hold), 10)},
		}
		budget = hold + waitReadSlack
	}
	if remaining > 0 && (budget <= 0 || remaining < budget) {
		budget = remaining
	}
	spec.Timeout = budget
	if budget <= 0 {
		spec.Timeout = NoTimeout
	}
	return spec, nil
}

// waitQueryKey is the query parameter that holds a long poll for target.
// destroyed uses wait_exact: the loose wait=deleted is met by deleting already.
// stopped uses it once the sandbox was seen stopping: the loose wait=stopped is
// met by stopping too, so it would answer every poll of a stop at once. Before
// that read the loose form stays, so a deletion that started earlier is seen at
// once; one that starts during the stop is seen when the hold ends (deleting
// satisfies only the loose form).
func (w *sandboxWait) waitQueryKey(target SandboxState) string {
	switch {
	case target == SandboxStateDestroyed:
		return "wait_exact"
	case target == SandboxStateStopped && w.sandbox.rawState() == "stopping":
		return "wait_exact"
	default:
		return "wait"
	}
}

func (w *sandboxWait) fetch(ctx context.Context, options waitReadOptions) waitReadResult {
	spec, err := w.readRequest(ctx, options)
	if err != nil {
		return waitReadResult{err: err}
	}
	var raw JSONValue
	spec.Result = &raw
	started := time.Now()
	if err = w.sandbox.client.api().do(ctx, spec); err != nil {
		if ctx.Err() == nil && errors.Is(err, ErrClientTimeout) && waitRemaining(options.deadline) == 0 {
			return waitReadResult{err: w.expiredAt(ctx, options.deadline)}
		}
		return waitReadResult{err: err}
	}
	detail, err := parseSandbox(raw)
	return waitReadResult{detail: detail, err: err, elapsed: time.Since(started)}
}

func (w *sandboxWait) accept(result waitReadResult) (stateObservation, error) {
	if result.err != nil {
		if w.missingIsDestroyed && errors.Is(result.err, ErrNotFound) {
			return w.sandbox.observeGone(), nil
		}
		return stateObservation{}, result.err
	}
	endpoint, err := scopedToolboxURL(result.detail.toolboxURL, w.sandbox.id, "")
	if err != nil {
		return stateObservation{}, err
	}
	s := w.sandbox
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replaceInfo(result.detail.info)
	s.reasonFromRead = true
	s.info.ID = s.id
	if !s.explicitToolboxURL && endpoint != "" {
		s.toolboxURL = endpoint
	}
	return stateObservation{State: s.info.State, RawState: s.info.RawState, Reason: s.info.Error}, nil
}

func (w *sandboxWait) read(ctx context.Context, options waitReadOptions) (stateObservation, error) {
	return w.accept(w.fetch(ctx, options))
}

func (w *sandboxWait) readOutcome(outcome stateObservation) (bool, error) {
	if w.target(outcome.State) {
		return true, nil
	}
	if slices.Contains(w.terminal, outcome.State) {
		return true, w.terminalError(outcome)
	}
	return false, nil
}

// observedState names a read's state for the poll spacing: its wire status
// when the server sent one.
func observedState(outcome stateObservation) string {
	if outcome.RawState != "" {
		return outcome.RawState
	}
	return string(outcome.State)
}

// rawState is the wire status the handle last observed.
func (s *Sandbox) rawState() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.info.RawState
}

// observeWait records a wait observation. Its error message is taken
// verbatim: an event without one means the sandbox has none, so it clears the
// handle's.
func (s *Sandbox) observeWait(outcome stateObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.State, s.info.RawState = outcome.State, outcome.RawState
	s.info.Error = outcome.Reason
	s.reasonFromRead = false
}

// observeGone records a 404 during a delete as destroyed. A 404 carries no
// error information, so the handle keeps a message only when it already holds
// it with destroyed / deleted, from a read or an event (as Python and
// TypeScript do); a message never labels another state.
func (s *Sandbox) observeGone() stateObservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	gone := stateObservation{State: SandboxStateDestroyed, RawState: "deleted"}
	if s.info.State == gone.State && s.info.RawState == gone.RawState {
		gone.Reason = s.info.Error
		return gone
	}
	s.info.State, s.info.RawState = gone.State, gone.RawState
	s.info.Error = ""
	s.reasonFromRead = false
	return gone
}

// Read the reason and its provenance under one lock; never carry the lock into
// the confirming network read. Public Info still includes event-backed reasons.
func (s *Sandbox) readReasonFor(outcome stateObservation) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.reasonFromRead && s.info.State == outcome.State && s.info.RawState == outcome.RawState {
		return s.info.Error
	}
	return ""
}
