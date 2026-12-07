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
// A started state already held by the events stream requires a confirming read;
// a fresh target event completes without one, except on macOS as below.
// A macOS sandbox is read once more after the events stream reports started,
// while budget remains, for its boot mode and reservation; a failed read keeps
// the observed success. Client.Start by ID knows the class only when a read
// during the wait reported it. Other fields,
// StartedAt, SpotEvictedAt and the lifecycle-policy deadlines included, are as
// of the last read.
// An accepted cold start with a finite wait budget that stays stopped or paused
// runs out that budget, returning ErrRequestTimeout; terminal failures return
// *SandboxTerminalStateError.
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
	if err = s.client.api().do(ctx, apiRequest{Method: http.MethodPost, Path: w.path + "/start"}); err != nil {
		return err
	}
	if budget == NoWait {
		return nil
	}
	w.deadline, w.contextDeadline = waitDeadline(ctx, budget)
	w.confirmHeld = true
	// A macOS start can change the boot mode and the reservation: one read
	// after the target event fills them in.
	w.readAfterMacOSTarget = true
	return w.run(ctx)
}
