// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"go.daytona.com/sdk/v2/internal/events"
)

// wakeFence is what the 202 of a start, resume or restart said: the version
// the accepting update wrote, and the wake's deadline when reported. A wait
// with a fence ignores every observation older than it and settles a wake
// the server sent back to rest (sandboxWait.wakeVerdict).
type wakeFence struct {
	version   int64
	timeoutAt time.Time
}

// wakeAccepted is the tolerant parse of a wake's 202 body: version,
// start_pending and start_timeout_at may each be absent (an older server
// answers {id, status}) or malformed, which counts as absent. hasFence is
// false without a usable version; version 0 counts as none, as on a
// batch-wait item.
type wakeAccepted struct {
	status       string
	fence        wakeFence
	hasFence     bool
	startPending *bool
}

func parseWakeAccepted(body []byte) wakeAccepted {
	var fields struct {
		Status         json.RawMessage `json:"status"`
		Version        json.RawMessage `json:"version"`
		StartPending   json.RawMessage `json:"start_pending"`
		StartTimeoutAt json.RawMessage `json:"start_timeout_at"`
	}
	var accepted wakeAccepted
	if len(body) == 0 || json.Unmarshal(body, &fields) != nil {
		return accepted
	}
	if json.Unmarshal(fields.Status, &accepted.status) != nil {
		accepted.status = ""
	}
	var version float64
	if json.Unmarshal(fields.Version, &version) == nil && string(fields.Version) != "null" &&
		version == math.Trunc(version) && version > 0 && version <= 1<<53 {
		accepted.fence.version, accepted.hasFence = int64(version), true
	}
	var pending bool
	if json.Unmarshal(fields.StartPending, &pending) == nil && string(fields.StartPending) != "null" {
		accepted.startPending = &pending
	}
	var deadline string
	if json.Unmarshal(fields.StartTimeoutAt, &deadline) == nil {
		if stamp, err := parseTimestamp(deadline); err == nil {
			accepted.fence.timeoutAt = stamp
		}
	}
	return accepted
}

// frameWake is what an events frame says about the wake; a frame always
// carries its version.
func frameWake(update events.Update) wakeObservation {
	return wakeObservation{
		version: int64(update.Version), versionKnown: true,
		startPending: update.Wake.StartPending, lastError: update.Wake.LastError,
		lastErrorSent: update.Wake.LastErrorSent, cause: update.Wake.Cause,
	}
}

// wakeVerdict is how the wake rule judges one observation of a fenced wait.
type wakeVerdict int

const (
	// wakeOpen: the rule does not decide; the wait judges it as before.
	wakeOpen wakeVerdict = iota
	// wakeStale: older than the fence (from before the wake): ignored.
	wakeStale
	// wakePending: at rest with the wake still pending (a macOS cold start,
	// a restart's stop leg): not terminal, the wait goes on.
	wakePending
	// wakeSettled: back at rest with no wake pending: the wake ended without
	// running the sandbox (wakeError).
	wakeSettled
)

// wakeVerdict applies the wake rule to an observation. Without a fence (an
// older server, or any wait other than a start, resume or restart) it never
// decides. Running and the terminal states stay the wait's own targets and
// terminal set; a stopped or paused observation that does not report
// start_pending keeps the operation's earlier behavior.
func (w *sandboxWait) wakeVerdict(outcome stateObservation) wakeVerdict {
	if w.wake == nil || outcome.NotFound {
		return wakeOpen
	}
	if outcome.Wake.versionKnown && outcome.Wake.version < w.wake.version {
		return wakeStale
	}
	if w.versionedStarted && outcome.State == SandboxStateStarted && !outcome.Wake.versionKnown {
		return wakeStale
	}
	if outcome.RawState != "stopped" && outcome.RawState != "paused" {
		return wakeOpen
	}
	switch pending := outcome.Wake.startPending; {
	case pending == nil:
		return wakeOpen
	case *pending:
		return wakePending
	default:
		return wakeSettled
	}
}

// wakeQueued reports whether a read shows this wait's wake still pending in
// the queue, for the read's spacing (pollSpacing).
func (w *sandboxWait) wakeQueued(outcome stateObservation) bool {
	return w.wakeVerdict(outcome) == wakePending
}

// wakeError is the error of a settled wake: *QueueTimeoutError when no
// capacity took it in time, else *SandboxTerminalStateError with the
// sandbox's error text.
func (w *sandboxWait) wakeError(outcome stateObservation) error {
	if outcome.Wake.lastError == lastErrorQueueTimeout || outcome.Wake.cause == wakeCauseTimedOut {
		return wakeQueueTimeoutError(
			w.operation, w.sandbox.id, outcome.State, outcome.RawState, outcome.Reason, w.wake.timeoutAt,
		)
	}
	return w.terminalError(outcome)
}

// wakeRead is the wake rule's ruling on a read: ruled is false when the rule
// leaves the observation to the wait's targets and terminal states.
func (w *sandboxWait) wakeRead(outcome stateObservation) (decided, ruled bool, err error) {
	switch w.wakeVerdict(outcome) {
	case wakeStale, wakePending:
		return false, true, nil
	case wakeSettled:
		return true, true, w.wakeError(outcome)
	case wakeOpen:
	}
	return false, false, nil
}

// firstRuling decides an events frame before its state is judged: a sandbox
// not found, then the wake rule (a stale frame is ignored, a pending one is
// recorded and the wait goes on, a settled one is confirmed by a read that
// decides). ruled is false when
// neither applies.
func (o *waitObserver) firstRuling(ctx context.Context, event stateObservation) (ruled, decided bool, err error) {
	if event.NotFound {
		decided, err = o.w.eventNotFound()
		return true, decided, err
	}
	switch o.w.wakeVerdict(event) {
	case wakeStale:
		return true, false, nil
	case wakePending:
		decided, err = o.decide(ctx, event, false, false)
		return true, decided, err
	case wakeSettled:
		// Held or live, the frame is confirmed by one unheld read before it
		// ends the wake, as any terminal report is: another caller may have
		// started the sandbox since (judge).
		decided, err = o.confirmTerminal(ctx, event)
		return true, decided, err
	case wakeOpen:
	}
	return false, false, nil
}

// withReportWake is a confirming read of a fenced wake, judged with the wake
// fields of the report it confirms when it shows the report's status at its
// exact version but omits them (a batch-wait item carries none): it confirms
// the report rather than refuting it. A last_error the read sent, null
// included, is its own. A read at another version may be
// another start, so it keeps only what it carries.
func withReportWake(read, report stateObservation) stateObservation {
	if read.RawState != report.RawState || !read.Wake.versionKnown || !report.Wake.versionKnown ||
		read.Wake.version != report.Wake.version {
		return read
	}
	if read.Wake.startPending == nil {
		read.Wake.startPending = report.Wake.startPending
	}
	if !read.Wake.lastErrorSent {
		read.Wake.lastError, read.Wake.lastErrorSent = report.Wake.lastError, report.Wake.lastErrorSent
	}
	if read.Wake.cause == "" {
		read.Wake.cause = report.Wake.cause
	}
	return read
}

// wakeTarget reports whether an observation is one of the wait's targets,
// the wake rule first: a stale observation, or one the rule keeps or settles
// (a restart's first step waits for stopped, the state a queue timeout rests
// in), is never a target.
func (w *sandboxWait) wakeTarget(outcome stateObservation) bool {
	return w.wakeVerdict(outcome) == wakeOpen && w.target(outcome.State)
}

// reportError is the error of a wait that ends on its report itself: the
// wake's when the wake rule settles it, else the terminal state's.
func (w *sandboxWait) reportError(report stateObservation) error {
	if w.wakeVerdict(report) == wakeSettled {
		return w.wakeError(report)
	}
	return w.terminalError(report)
}

// observeWait records a wait observation on the handle, except one the fence
// makes stale: it predates the wake, so Info keeps the accepted wake.
func (w *sandboxWait) observeWait(outcome stateObservation) {
	if w.wakeVerdict(outcome) != wakeStale {
		w.sandbox.observeWait(outcome)
	}
}

// staleRead is a read's observation, and whether the fence makes it stale:
// such a read is not applied to the handle.
func (w *sandboxWait) staleRead(detail sandboxObservation) (stateObservation, bool) {
	outcome := stateObservation{
		State: detail.info.State, RawState: detail.info.RawState, Reason: detail.info.Error, Wake: detail.wake,
	}
	return outcome, w.wakeVerdict(outcome) == wakeStale
}

// observeWait records a wait observation. Its error message is taken
// verbatim: an event without one means the sandbox has none, so it clears the
// handle's.
func (s *Sandbox) observeWait(outcome stateObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.State, s.info.RawState = outcome.State, outcome.RawState
	s.info.Error = outcome.Reason
	if !s.staleWakeFields(outcome.Wake) {
		observeWakeFrame(&s.info, outcome)
		s.noteObservedWake(outcome.Wake)
	}
	s.observations++
	s.reasonFromRead = false
}

// observeWake records the wake fields of a read the handle took, merged
// since: only while the handle still holds that read, so a newer frame, read
// or accepted wake is never overwritten with them.
func (s *Sandbox) observeWake(outcome stateObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if outcome.takenAt == 0 || outcome.takenAt != s.observations || s.staleWakeFields(outcome.Wake) {
		return
	}
	observeWakeFrame(&s.info, outcome)
	s.noteObservedWake(outcome.Wake)
	s.observations++
}

// observed is the handle's current state as an observation carrying wake.
func (s *Sandbox) observed(wake wakeObservation) stateObservation {
	return stateObservation{State: s.info.State, RawState: s.info.RawState, Reason: s.info.Error, Wake: wake}
}

// readsHeld reports whether the wait's reads may be held for its target. A
// fenced wake's (start, resume, restart) are not: a read held for running
// need not end when the queue sends the sandbox back to rest, so the
// settlement would be seen only when the hold ends; its reads are unheld and
// spaced instead.
func (w *sandboxWait) readsHeld() bool {
	return w.wake == nil
}

// wakeAtDeadline takes a frame the wake rule rules on at the deadline: a
// stale one, or a settled one that may predate the step (held, or a snapshot
// from before it), decides nothing; another settled one ends the wait; a
// pending one is recorded and ends any standing report.
func (o *waitObserver) wakeAtDeadline(
	event stateObservation, verdict wakeVerdict, applied *appliedAtDeadline, report **stateObservation,
) (bool, error) {
	switch {
	case verdict == wakeSettled && !o.unconfirmedForStep(event):
		return o.settleWake(event)
	case verdict == wakePending:
		o.dropShared(event)
		o.dropReport(event)
		o.w.observeWait(event)
		applied.note(event)
		*report = nil
	}
	return false, nil
}

// settleWake ends the wait on a frame the wake rule settles once the budget
// is spent, with no time left for its confirming read (as reportDecides
// ends on a report). The handle takes the frame.
func (o *waitObserver) settleWake(event stateObservation) (bool, error) {
	o.dropShared(event)
	o.dropReport(event)
	return true, o.w.wakeError(o.w.observeEvent(event, false))
}

// wakeDecides reports whether a batched read of the sandbox ends this wait
// (batchReader.settle): never one the wake rule ignores or goes on through,
// always one it settles.
func (w *sandboxWait) wakeDecides(observation sandboxObservation) (decided, ruled bool) {
	outcome := stateObservation{
		State: observation.info.State, RawState: observation.info.RawState, Wake: observation.wake,
	}
	switch w.wakeVerdict(outcome) {
	case wakeStale, wakePending:
		return false, true
	case wakeSettled:
		return true, true
	case wakeOpen:
	}
	return false, false
}

// readDecides reports whether a batch-wait item showing observation ends the
// wait: the wake rule's ruling, else one of its targets or terminal states.
// An item that cannot decide a fenced wake (servesFencedWait) decides
// nothing: the wait reads the sandbox itself, and stays in its batch.
func (w *sandboxWait) readDecides(observation sandboxObservation) bool {
	if w.wake != nil && !observation.wake.servesFencedWait() {
		return false
	}
	if decided, ruled := w.wakeDecides(observation); ruled {
		return decided
	}
	state := observation.info.State
	return w.target(state) || slices.Contains(w.terminal, state)
}

// wakeTimeout is the budget timeout of a fenced wake: the sandbox may still
// start, and Stop cancels it. It keeps the wait timeout's cause.
func (w *sandboxWait) wakeTimeout(err error) error {
	var detail *Error
	if w.wake == nil || !waitSDKTimeout(err) || !errors.As(err, &detail) {
		return err
	}
	timeout := waitTimeout(detail.Err)
	timeout.Message = "sandbox " + w.sandbox.id +
		" is still waiting to start; it will start when capacity frees up, or call Stop to cancel"
	return timeout
}
