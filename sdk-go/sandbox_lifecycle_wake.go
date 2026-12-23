// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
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
// (every attempt sends the same body). It returns the accepted attempt's raw
// 202 body and the time the retries took.
func (s *Sandbox) submitWake(
	ctx context.Context, request apiRequest, queueTimeout *int64, budget time.Duration,
) ([]byte, time.Duration, error) {
	var body []byte
	request.ResponseBody = &body
	if queueTimeout != nil {
		request.Body = wakeRequest{QueueTimeout: *queueTimeout}
	}
	retryTime, err := s.client.retrySandboxCapacity(ctx, request, budget)
	if err != nil {
		return nil, retryTime, err
	}
	return body, retryTime, nil
}

// stopLeftPaused records an accepted stop, which cancels any pending start,
// and reports whether its answer says the sandbox is paused: a stop that
// cancelled a resume no runner took leaves it there, so there is no stopped
// to wait for. wakes is the handle's wake count at the stop, for
// clearPendingStart.
func (s *Sandbox) stopLeftPaused(body []byte) (paused bool, wakes uint64) {
	var accepted struct {
		Status string `json:"status"`
	}
	paused = json.Unmarshal(body, &accepted) == nil && accepted.Status == "paused"
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.StartPending, s.info.StartTimeoutAt = false, time.Time{}
	if paused {
		s.info.State, s.info.RawState = sandboxState("paused"), "paused"
	}
	return paused, s.wakes
}

// clearPendingStart records again, after the stop's wait, that the stop
// cancelled the pending start: the cancelled start's own stopped observation
// (held, live or a lagging read) still says start_pending true. A wake
// accepted on the handle since the stop (wakes moved on) is newer than the
// stop, and stands.
func (s *Sandbox) clearPendingStart(wakes uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wakes != wakes {
		return
	}
	s.info.StartPending, s.info.StartTimeoutAt = false, time.Time{}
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
	s.wakes++
	if accepted.startPending != nil {
		s.info.StartPending = *accepted.startPending
	}
	switch {
	case !accepted.fence.timeoutAt.IsZero():
		s.info.StartTimeoutAt = accepted.fence.timeoutAt
	case accepted.startPending != nil && !*accepted.startPending:
		// Nothing pending: no wake deadline stands.
		s.info.StartTimeoutAt = time.Time{}
	}
	if accepted.hasFence {
		// The accepting update clears the previous wake's last error.
		s.info.LastError, s.info.RawLastError = "", ""
	}
}
