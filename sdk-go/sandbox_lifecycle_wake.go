// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"time"
)

// wakeRequest is the optional body of a start, resume or restart.
type wakeRequest struct {
	QueueTimeout int64 `json:"queue_timeout_seconds"`
}

// wakeOptions validates the options of a start, resume or restart: the wait
// budget, and the queue timeout in wire seconds (nil when not set).
func wakeOptions(opts *LifecycleWaitOptions) (time.Duration, *int64, error) {
	budget, err := lifecycleOptions(opts)
	if err != nil || opts == nil {
		return budget, nil, err
	}
	seconds, err := queueBudget("QueueTimeout", opts.QueueTimeout)
	if err != nil {
		return 0, nil, err
	}
	return budget, seconds, nil
}

// noQueueTimeout refuses QueueTimeout on a call that queues nothing.
func noQueueTimeout(action string, opts *LifecycleWaitOptions) error {
	if opts != nil && opts.QueueTimeout != nil {
		return badRequest("QueueTimeout applies only to Start, Resume and Restart, not " + action)
	}
	return nil
}

// submitWake posts a start or resume, with a body only when queueTimeout is
// set, retrying capacity refusals within budget as retrySandboxCapacity does
// (every attempt sends the same body). Each attempt is numbered
// (noteSubmission) as it is sent, so w.submitted is the accepted attempt's:
// a stop accepted between a refused attempt and its retry precedes the
// retry. It returns the accepted attempt's raw 202 body and the time the
// retries took.
func (s *Sandbox) submitWake(
	ctx context.Context, w *sandboxWait, request apiRequest, queueTimeout *int64, budget time.Duration,
) ([]byte, time.Duration, error) {
	var body []byte
	request.ResponseBody = &body
	if queueTimeout != nil {
		request.Body = wakeRequest{QueueTimeout: *queueTimeout}
	}
	retryTime, err := s.client.retrySandboxCapacity(ctx, request, budget, func() {
		w.submitted = s.noteSubmission()
	})
	if err != nil {
		return nil, retryTime, err
	}
	return body, retryTime, nil
}

// noteSubmission numbers a wake or stop POST about to be sent.
func (s *Sandbox) noteSubmission() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.submissions++
	return s.submissions
}

// submitTransition sends a transition's request, numbering a resume's or a
// stop's (noteSubmission); a resume retries capacity refusals (submitWake).
// A stop's number counts once the stop is accepted (stopAccepted).
func (s *Sandbox) submitTransition(
	ctx context.Context, w *sandboxWait, action string, request apiRequest, queueTimeout *int64, budget time.Duration,
) ([]byte, time.Duration, error) {
	if action == "resume" {
		return s.submitWake(ctx, w, request, queueTimeout, budget)
	}
	if action == "stop" {
		w.submitted = s.noteSubmission()
	}
	var accepted []byte
	request.ResponseBody = &accepted
	err := s.client.api().do(ctx, request)
	return accepted, 0, err
}

// stopMark is the handle at an accepted stop, for clearPendingStart: its
// wake counts, the version the stop's 202 reported (when it did), and
// whether that version predates a wake or stop the handle had already
// adopted (stale), so the stop cancelled nothing the handle records.
type stopMark struct {
	wakes, unversionedWakes uint64
	version                 int64
	versionKnown            bool
	stale                   bool
}

// stopAccepted records an accepted stop, which cancels any pending start,
// and reports whether its answer says the sandbox is paused: a stop that
// cancelled a resume no runner took leaves it there, so the stop waits for
// paused instead of stopped. A stop whose 202 arrives after the handle
// adopted a newer wake (concurrent responses arrive in any order) leaves
// that wake's fields. submitted is the stop's number (noteSubmission): from
// now on an unversioned 202 of a wake sent before it was cancelled by it.
func (s *Sandbox) stopAccepted(body []byte, submitted uint64) (paused bool, mark stopMark) {
	accepted := parseWakeAccepted(body)
	paused = accepted.status == "paused"
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopSubmitted = max(s.stopSubmitted, submitted)
	mark = stopMark{wakes: s.wakes, unversionedWakes: s.unversionedWakes}
	if accepted.hasFence {
		mark.version, mark.versionKnown = accepted.fence.version, true
		mark.stale = s.olderThanWake(wakeObservation{version: accepted.fence.version, versionKnown: true})
		s.stopVersion, s.stopVersionKnown = max(s.stopVersion, accepted.fence.version), true
	}
	if !mark.stale {
		s.info.StartPending, s.info.StartTimeoutAt = false, time.Time{}
		s.observations++
	}
	return paused, mark
}

// clearPendingStart records again, after the stop's wait, that the stop
// cancelled the pending start: the cancelled start's own stopped observation
// (held, live or a lagging read) still says start_pending true. A wake
// accepted after the stop stands: with the versions of the stop and of every
// wake adopted since, one newer than the stop; without them, any wake the
// handle adopted since (the 202 of a start sent before the stop may arrive
// during its wait, so the count alone cannot tell). A stale stop clears
// nothing, and neither does one older than a pending start the handle has
// seen since (a refresh during the stop's wait showing a newer start).
func (s *Sandbox) clearPendingStart(mark stopMark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mark.stale {
		return
	}
	if mark.versionKnown && s.pendingVersionKnown && s.pendingVersion > mark.version {
		return
	}
	if s.wakes != mark.wakes {
		if !mark.versionKnown || s.unversionedWakes != mark.unversionedWakes {
			return
		}
		if s.wakeVersionKnown && s.wakeVersion > mark.version {
			return
		}
	}
	s.info.StartPending, s.info.StartTimeoutAt = false, time.Time{}
	s.observations++
}

// fenceWake arms the wake rule when the 202 reported its version, and
// records the wake the 202 reports on the handle.
func (w *sandboxWait) fenceWake(body []byte) {
	accepted := parseWakeAccepted(body)
	if accepted.hasFence {
		fence := accepted.fence
		w.wake = &fence
	}
	s := w.sandbox
	s.mu.Lock()
	defer s.mu.Unlock()
	if !accepted.hasFence && s.stopSubmitted > w.submitted {
		// The late 202 of a wake sent before an accepted stop: without a version it
		// cannot be placed after the stop, which cancelled it. Info keeps
		// the stop's fields, and the stop's clear does not count it as a
		// newer wake.
		return
	}
	if accepted.hasFence && s.observedVersionKnown && accepted.fence.version < s.observedVersion {
		// A late 202 of a wake the handle has already seen past: an
		// observation at a newer version describes what became of it, and
		// keeps its fields. The fence above still holds the wait.
		return
	}
	s.wakes++
	if !accepted.hasFence {
		s.unversionedWakes++
	}
	if accepted.hasFence && s.olderThanWake(wakeObservation{version: accepted.fence.version, versionKnown: true}) {
		// A late 202 of a wake the server accepted before a newer wake or a
		// stop the handle has already taken (concurrent responses arrive in
		// any order): Info keeps the newer one's fields, and the accepted
		// version stays the newest.
		return
	}
	s.observations++
	s.takeAcceptedWake(accepted)
	if accepted.hasFence {
		s.wakeVersion, s.wakeVersionKnown = max(s.wakeVersion, accepted.fence.version), true
	}
}

// takeAcceptedWake records the wake fields an accepted wake's 202 reports
// (requires s.mu).
func (s *Sandbox) takeAcceptedWake(accepted wakeAccepted) {
	if accepted.startPending != nil {
		s.info.StartPending = *accepted.startPending
	}
	switch {
	case accepted.startPending != nil && !*accepted.startPending:
		// Nothing pending: no wake deadline stands.
		s.info.StartTimeoutAt = time.Time{}
	case accepted.hasFence || accepted.startPending != nil || !accepted.fence.timeoutAt.IsZero():
		// A wake whose 202 reports it (a version, start_pending or a
		// deadline) replaces the last one's deadline, with none when its 202
		// names none.
		s.info.StartTimeoutAt = accepted.fence.timeoutAt
	}
	if accepted.hasFence || accepted.startPending != nil {
		// The accepting update clears the previous wake's last error; an
		// unversioned 202 says it is one only by carrying start_pending (an
		// older server's bare {id, status} leaves the handle's).
		s.info.LastError, s.info.RawLastError = "", ""
	}
}

// noteObservedWake records the version of an observation whose wake fields
// the handle took, and that version again when it shows a start pending
// (requires s.mu).
func (s *Sandbox) noteObservedWake(wake wakeObservation) {
	if !wake.versionKnown {
		return
	}
	s.observedVersion, s.observedVersionKnown = max(s.observedVersion, wake.version), true
	if wake.startPending != nil && *wake.startPending {
		s.pendingVersion, s.pendingVersionKnown = max(s.pendingVersion, wake.version), true
	}
}

// olderThanWake reports whether an observation at wake predates the latest
// wake or stop the handle accepted, so its wake fields describe an earlier
// wake (or none) and are not taken (requires s.mu): the handle's are that
// wake's, or, after a newer stop, the stop's, which cancelled it. Once a wake
// or stop version is known, an observation without a version cannot be
// placed after it and counts as older; with none known nothing is older.
func (s *Sandbox) olderThanWake(wake wakeObservation) bool {
	latest, known := s.wakeVersion, s.wakeVersionKnown
	if s.stopVersionKnown && (!known || s.stopVersion > latest) {
		latest, known = s.stopVersion, true
	}
	return known && (!wake.versionKnown || wake.version < latest)
}

// staleWakeFields reports whether an observation's wake fields are not taken
// (requires s.mu): it predates the latest wake or stop (olderThanWake), or
// its version is below one the handle already took the fields of, so a
// delayed read cannot bring back a start a newer observation saw end.
func (s *Sandbox) staleWakeFields(wake wakeObservation) bool {
	if s.olderThanWake(wake) {
		return true
	}
	return wake.versionKnown && s.observedVersionKnown && wake.version < s.observedVersion
}

// keepWakeFields puts the wake fields of before back into info.
func keepWakeFields(info *SandboxInfo, before SandboxInfo) {
	info.StartPending, info.StartTimeoutAt = before.StartPending, before.StartTimeoutAt
	info.LastError, info.RawLastError = before.LastError, before.RawLastError
}
