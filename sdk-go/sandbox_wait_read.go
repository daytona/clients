// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"maps"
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

// acceptBatchItem takes a batched read's item the way a socket frame is
// taken: its state, wire status and error message, plus the fields it carries
// that the handle does not know yet. The API builds batch-wait items without
// the detail extras (labels, the lifecycle policy, spot, the run timestamps,
// the macOS boot mode and reservation, ...), so the handle keeps every other
// field.
func (w *sandboxWait) acceptBatchItem(item sandboxObservation) stateObservation {
	s := w.sandbox
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info = mergeSparseInfo(s.info, item.info)
	s.reasonFromRead = true
	endpoint, err := scopedToolboxURL(item.toolboxURL, s.id, "")
	if err == nil && !s.explicitToolboxURL && endpoint != "" {
		s.toolboxURL = endpoint
	}
	return stateObservation{State: s.info.State, RawState: s.info.RawState, Reason: s.info.Error}
}

// mergeSparseInfo is current with fresh's state, wire status and error, and
// every other field fresh reports that current lacks.
func mergeSparseInfo(current, fresh SandboxInfo) SandboxInfo {
	out := current
	out.State, out.RawState, out.Error = fresh.State, fresh.RawState, fresh.Error
	out.jsonKnown.error = fresh.jsonKnown.error
	fillSparseText(&out, fresh)
	fillSparseValues(&out, fresh)
	fillSparseTimes(&out, fresh)
	return out
}

func fillText(into *string, known *bool, value string, valueKnown bool) {
	if *into == "" && value != "" {
		*into = value
		if known != nil {
			*known = valueKnown
		}
	}
}

func fillSparseText(out *SandboxInfo, fresh SandboxInfo) {
	fillText(&out.Name, &out.jsonKnown.name, fresh.Name, fresh.jsonKnown.name)
	fillText(&out.RawClass, nil, fresh.RawClass, false)
	fillText(&out.User, &out.jsonKnown.user, fresh.User, fresh.jsonKnown.user)
	fillText(&out.Region, nil, fresh.Region, false)
	fillText(&out.ForkedFrom, &out.jsonKnown.forkedFrom, fresh.ForkedFrom, fresh.jsonKnown.forkedFrom)
	fillText(&out.ReservationID, &out.jsonKnown.reservationID, fresh.ReservationID, fresh.jsonKnown.reservationID)
	fillText(&out.ImageBuildID, &out.jsonKnown.imageBuildID, fresh.ImageBuildID, fresh.jsonKnown.imageBuildID)
	if out.Class == "" {
		out.Class = fresh.Class
	}
	if out.MacBootMode == "" {
		out.MacBootMode = fresh.MacBootMode
	}
}

func fillPointer[T any](into **T, value *T) {
	if *into == nil {
		*into = clonePointer(value)
	}
}

func fillSparseValues(out *SandboxInfo, fresh SandboxInfo) {
	fillPointer(&out.Image, fresh.Image)
	fillPointer(&out.Snapshot, fresh.Snapshot)
	fillPointer(&out.Persistent, fresh.Persistent)
	fillPointer(&out.Spot, fresh.Spot)
	fillPointer(&out.LifecyclePolicy, fresh.LifecyclePolicy)
	if out.Labels == nil && fresh.Labels != nil {
		out.Labels = maps.Clone(fresh.Labels)
	}
	if !out.jsonKnown.resources && fresh.jsonKnown.resources {
		out.Resources, out.jsonKnown.resources = fresh.Resources, true
	}
	if out.PortMap == nil {
		out.PortMap = slices.Clone(fresh.PortMap)
	}
}

func fillTime(into *time.Time, wire *string, value time.Time, valueWire string) {
	if into.IsZero() {
		*into = value
		if wire != nil {
			*wire = valueWire
		}
	}
}

func fillSparseTimes(out *SandboxInfo, fresh SandboxInfo) {
	fillTime(&out.SpotEvictedAt, &out.spotEvictedAtWire, fresh.SpotEvictedAt, fresh.spotEvictedAtWire)
	fillTime(&out.CreatedAt, &out.createdAtWire, fresh.CreatedAt, fresh.createdAtWire)
	fillTime(&out.UpdatedAt, &out.updatedAtWire, fresh.UpdatedAt, fresh.updatedAtWire)
	fillTime(&out.StartedAt, &out.startedAtWire, fresh.StartedAt, fresh.startedAtWire)
	fillTime(&out.StoppedAt, &out.stoppedAtWire, fresh.StoppedAt, fresh.stoppedAtWire)
	fillTime(&out.LastActivityAt, nil, fresh.LastActivityAt, "")
	fillTime(&out.CreateTimeoutAt, nil, fresh.CreateTimeoutAt, "")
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
