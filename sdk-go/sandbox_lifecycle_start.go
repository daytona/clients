// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
)

// Start requests a cold boot from disk, then waits for started (default 60
// seconds, counted from acceptance). Saved memory and processes are discarded;
// use Resume on a paused sandbox to preserve them.
// It always submits start without reading or handling the current state locally.
// The API decides whether it can start; refusals return the API's typed error
// unchanged, including ErrConflict for running or transitioning sandboxes.
// NoWait returns once accepted, without any reads.
// HTTP 503 (any code) and 429 (except LIMIT_EXCEEDED) refusals retry within
// that same budget. Only refused attempts and retry pauses reduce readiness,
// not the accepted request's duration. Server hints, including zero, set the pause; without one,
// it is 1 second doubling to 10 seconds. NoWait disables retries; WaitForever
// removes the SDK deadline. An unadmittable retry returns the last refusal.
// Admitted requests keep their ordinary request timeout and caller context;
// transport failures and other statuses are never retried. Every attempt
// sends the same QueueTimeout.
//
// Starting may wait for capacity: the server accepts the start (202) and the
// sandbox stays stopped with StartPending set until a slot frees up, for up to
// QueueTimeout (default one day). Info().StartTimeoutAt is when the queue
// gives up. Stop cancels a pending start. When the queue gives up, the
// sandbox stays stopped and the wait returns *QueueTimeoutError (errors.Is
// ErrTimeout and ErrConflict). When the wait budget runs out first, the
// ErrRequestTimeout says the sandbox is still waiting to start: it will start
// when capacity frees up unless Stop cancels it.
//
// The wait after acceptance is the wait every call makes (the README's "How
// waits work"). When the API's answer reports the version its acceptance wrote,
// observations older than that version are ignored, a stopped sandbox with
// StartPending set keeps the wait going, and one the server sent back to rest
// ends it (*QueueTimeoutError for the queue's timeout, else
// *SandboxTerminalStateError); an events frame saying so is first confirmed by
// one read of the sandbox, which decides instead, while the budget leaves time
// for it (once the budget is spent, or when the read fails, the frame
// decides). Without that version (an older server), a
// started state the events stream already
// held before the request may predate it, so it ends the wait only once the
// snapshot of a fresh subscribe (or a live event) shows it; a fresh target
// event completes the wait without a read, except on macOS as below, and a
// sandbox that stays stopped or paused runs out a finite wait budget
// (ErrRequestTimeout).
// A macOS sandbox is read once more after the events stream reports started,
// while budget remains, for its boot mode and reservation; a failed read keeps
// the observed success. Client.Start by ID knows the class only when a read
// during the wait reported it. Other fields,
// StartedAt, SpotEvictedAt and the lifecycle-policy deadlines included, are as
// of the last read.
// Terminal failures return *SandboxTerminalStateError; the wait's other
// errors are as for Wait.
func (s *Sandbox) Start(ctx context.Context, opts *LifecycleWaitOptions) error {
	if err := s.client.ensureOpen(); err != nil {
		return err
	}
	budget, queueTimeout, err := wakeOptions(opts)
	if err != nil {
		return err
	}
	w, err := s.newWait("start", []SandboxState{SandboxStateStarted})
	if err != nil {
		return err
	}
	request := apiRequest{Method: http.MethodPost, Path: w.path + "/start"}
	w.submitted = s.noteSubmission(false)
	accepted, retryTime, err := s.submitWake(ctx, request, queueTimeout, budget)
	if err != nil {
		return err
	}
	w.fenceWake(accepted)
	if budget == NoWait {
		return nil
	}
	if budget != WaitForever {
		budget -= retryTime
	}
	w.deadline, w.contextDeadline = waitDeadline(ctx, budget)
	w.confirmHeld = true
	// A macOS start can change the boot mode and the reservation: one read
	// after the target event fills them in.
	w.readAfterMacOSTarget = true
	return w.run(ctx)
}
