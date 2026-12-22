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

// submitWake posts a start, resume or restart once, with a body only when
// queueTimeout is set, and returns the raw 202 body. A refusal is returned
// as it is, never retried: a 503 keeps its RetryAfter for the caller.
func (s *Sandbox) submitWake(ctx context.Context, request apiRequest, queueTimeout *int64) ([]byte, error) {
	var body []byte
	request.ResponseBody = &body
	if queueTimeout != nil {
		request.Body = wakeRequest{QueueTimeout: *queueTimeout}
	}
	if err := s.client.api().do(ctx, request); err != nil {
		return nil, err
	}
	return body, nil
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
