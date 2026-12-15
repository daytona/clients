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
// transport failures and other statuses are never retried.
// The wait after acceptance is the wait every call makes (the README's "How
// waits work"), with one difference: a started state the events stream already
// held before the request may predate it, so it ends the wait only once the
// snapshot of a fresh subscribe (or a live event) shows it; a fresh target
// event completes the wait without a read, except on macOS as below.
// A macOS sandbox is read once more after the events stream reports started,
// while budget remains, for its boot mode and reservation; a failed read keeps
// the observed success. Client.Start by ID knows the class only when a read
// during the wait reported it. Other fields,
// StartedAt, SpotEvictedAt and the lifecycle-policy deadlines included, are as
// of the last read.
// An accepted cold start with a finite wait budget that stays stopped or paused
// runs out that budget, returning ErrRequestTimeout; terminal failures return
// *SandboxTerminalStateError; the wait's other errors are as for Wait.
func (s *Sandbox) Start(ctx context.Context, opts *LifecycleWaitOptions) error {
	if err := s.client.ensureOpen(); err != nil {
		return err
	}
	budget, err := lifecycleOptions(opts)
	if err != nil {
		return err
	}
	w, err := s.newWait("start", []SandboxState{SandboxStateStarted})
	if err != nil {
		return err
	}
	request := apiRequest{Method: http.MethodPost, Path: w.path + "/start"}
	retryTime, err := s.client.retrySandboxCapacity(ctx, request, budget)
	if err != nil {
		return err
	}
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
