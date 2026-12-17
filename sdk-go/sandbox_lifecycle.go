// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

// Stop stops the sandbox and waits for stopped. The default wait is 60 seconds;
// NoWait returns after acceptance. Toolbox calls require Start before reuse.
// Persistence is required, including on macOS; Stop is unavailable on GPU.
// Disk survives Stop/Start, memory and processes do not.
// A failed completion returns ErrRequestTimeout or *SandboxTerminalStateError;
// its other errors are as for Wait.
func (s *Sandbox) Stop(ctx context.Context, opts *LifecycleWaitOptions) error {
	return s.transition(ctx, lifecycleTransition{action: "stop", target: SandboxStateStopped}, opts)
}

// Pause saves sandbox memory and waits for paused (default 60 seconds).
// Returning to started is a *SandboxTerminalStateError once that state is
// confirmed (see the README's "How waits work"; without the events stream, up
// to one 30-second held read later). NoWait skips waiting.
// Pause requires a persistent sandbox; the server checks support.
// Pause/Resume preserves disk, memory and processes.
// Attached volumes currently prevent pausing (ErrConflict).
func (s *Sandbox) Pause(ctx context.Context, opts *LifecycleWaitOptions) error {
	return s.transition(ctx, lifecycleTransition{
		action: "pause", target: SandboxStatePaused, failure: SandboxStateStarted,
	}, opts)
}

// Resume resumes a paused sandbox, preserving disk, memory and processes,
// and waits for started (default 60 seconds). Unlike Start, it does not cold-boot.
// Returning to stopped is a *SandboxTerminalStateError. NoWait skips waiting.
// A macOS sandbox is read once more after the events stream reports started,
// while budget remains, for its boot mode and reservation; a failed read keeps
// the observed success. Client.Resume by ID knows the class only when a read
// during the wait reported it, and otherwise makes no such read. Other fields,
// StartedAt, SpotEvictedAt and the lifecycle-policy deadlines included, are as
// of the last read.
//
// Whether the sandbox can resume is the API's decision; a refusal returns its
// typed error. A sandbox that is not paused, or whose saved state is
// unavailable, returns ErrConflict with CodeConflict, and a sandbox class that
// cannot resume returns ErrNotSupportedForClass. A paused macOS sandbox whose Mac
// reservation is ending returns ErrNoActiveReservation (409): its memory is on
// that Mac, so another reservation cannot take it over. The sandbox is stopped
// with its disk when the reservation ends, and Start can then start it under
// another reservation. A suspended organization returns ErrOrgSuspended, a
// project at its monthly budget ErrProjectBudgetExceeded, and a resume the
// platform cannot take now ErrServiceUnavailable.
// HTTP 503 (any code) and 429 (except LIMIT_EXCEEDED) refusals retry as on
// Start; only refused attempts and retry pauses reduce readiness.
// NoWait disables retries; WaitForever removes the SDK deadline.
func (s *Sandbox) Resume(ctx context.Context, opts *LifecycleWaitOptions) error {
	return s.transition(ctx, lifecycleTransition{
		action: "resume", target: SandboxStateStarted, failure: SandboxStateStopped,
	}, opts)
}

// Restart restarts a running sandbox and waits until it is up again.
//
// A persistent Linux or Windows sandbox stops, keeping its disk, then starts
// again, and the wait ends when it is started again. A GPU sandbox that runs in
// a virtual machine reboots in place instead, keeping its GPUs, address and
// disk: it stays started throughout, and the wait ends once its toolbox answers
// again (the sandbox's own setup, such as its user and environment, may still
// be finishing for a moment). Either way running processes and memory are
// not kept. The wait budget, counted from the restart's acceptance, is 60
// seconds when Timeout is zero; NoWait returns once the restart is accepted, and
// WaitForever waits with no deadline (the context still applies).
//
// The API's answer says which restart it is: running for a reboot in place,
// stopping (or any other status) for a stop and a start. For a reboot in place
// the wait asks the sandbox's toolbox for its version, at most every half
// second; an answer that fails transiently (no response, a client timeout, HTTP
// 429 other than LIMIT_EXCEEDED, a 5xx other than 501: the rebooting guest) is
// asked again with backoff within the budget, and the timeout
// (ErrRequestTimeout) then wraps the last failure. A toolbox that answers that
// the sandbox is not running (ErrSandboxNotRunning) or that it failed to start
// (ErrSandboxStartFailed, the answer after a reboot that failed) ends the wait
// with one read of the sandbox: a state other than started (error after a
// failed reboot) returns *SandboxTerminalStateError with the sandbox's reason,
// else the toolbox's error is returned. Any other failure returns at once. A handle with no toolbox URL (one
// built from an id) reads the sandbox once first. An answer without a status
// string returns ErrBadRequest (source SDK) with nothing waited for; with
// NoWait the answer is not read.
//
// For a stop and a start, the wait counts started only after it has seen the
// sandbox leave it (stopping, stopped or a start state), so the started before
// the restart never ends it. Each step waits as the README's "How waits work" describes; a state
// the events stream already held when a step began (possibly from before the
// restart) counts only once a fresh snapshot shows it if it is the target,
// while a held terminal state gets the shared confirming read, as for any
// wait. Refused credentials, a closed client, a missing sandbox and a response
// that breaks the API contract return their own error as for Wait
// (ErrAuthentication or ErrForbidden, ErrClientClosed, ErrNotFound,
// ErrBadRequest), except that a missing sandbox after a reported destroyed
// confirms it (*SandboxTerminalStateError).
//
// Reaching error, destroying or destroyed returns *SandboxTerminalStateError; so does a
// return to stopped or paused once the wait has seen the start begin. The wait
// runs out (ErrRequestTimeout) when the start after the stop is refused, or
// fails before the wait sees it begin, and the sandbox stays stopped (the
// reason is in Info().Error), and when the sandbox stops and starts again
// between two of the wait's observations (reads or events). Reads are not
// always in order: a read that shows a start state before the stop can let the
// started before the restart end the wait.
//
// Whether the sandbox can restart is the API's decision; a refusal surfaces as
// its typed error: a sandbox class that cannot restart (macOS, or a GPU sandbox
// that does not run in a virtual machine) returns ErrNotSupportedForClass, a
// sandbox that is not persistent, not running or already restarting
// ErrConflict with CodeConflict, a suspended organization ErrOrgSuspended, and
// a project at its monthly budget ErrProjectBudgetExceeded.
// ErrServiceUnavailable (503) means the platform could not start the restart
// or, for a GPU sandbox, that a restart is still under way: check the sandbox
// (its toolbox answers again once the reboot is done) before retrying, since a
// retry reboots it again.
func (s *Sandbox) Restart(ctx context.Context, opts *LifecycleWaitOptions) error {
	if err := s.client.ensureOpen(); err != nil {
		return err
	}
	budget, err := lifecycleOptions(opts)
	if err != nil {
		return err
	}
	w, err := s.newWait("restart", []SandboxState{SandboxStateStarted})
	if err != nil {
		return err
	}
	var accepted json.RawMessage
	request := apiRequest{Method: http.MethodPost, Path: w.path + "/restart", Result: &accepted}
	if err = s.client.api().do(ctx, request); err != nil {
		return err
	}
	if budget == NoWait {
		return nil
	}
	status, err := restartStatus(accepted)
	if err != nil {
		return err
	}
	w.deadline, w.contextDeadline = waitDeadline(ctx, budget)
	if status == restartInPlaceStatus {
		return s.awaitRebootedToolbox(ctx, w)
	}
	w.confirmHeld = true
	// A restart ends in started, the state it begins in, so a started seen
	// before the sandbox left it is the state before the restart: the wait
	// first sees the sandbox leave started, then come back through its start.
	// The phases of several targets read without wait=, so they may name
	// creating (the start's assigned).
	leaving := *w
	leaving.states = []SandboxState{
		SandboxStateStopping, SandboxStateStopped, SandboxStateQueued, SandboxStateCreating, SandboxStateStarting,
	}
	if err = leaving.run(ctx); err != nil {
		return err
	}
	if state := s.State(); state == SandboxStateStopping || state == SandboxStateStopped {
		starting := *w
		starting.states = []SandboxState{
			SandboxStateQueued, SandboxStateCreating, SandboxStateStarting, SandboxStateStarted,
		}
		if err = starting.run(ctx); err != nil {
			return err
		}
	}
	if s.State() == SandboxStateStarted {
		return nil
	}
	// The start has begun: a return to stopped or paused is its failure.
	w.terminal = append(slices.Clone(w.terminal), SandboxStateStopped, SandboxStatePaused)
	return w.run(ctx)
}

// Delete requests deletion and waits for destroyed or a subsequent 404.
// Timeout defaults to 60 seconds; NoWait returns after acceptance. A failed
// completion returns ErrRequestTimeout or *SandboxTerminalStateError; refused
// credentials (ErrAuthentication, ErrForbidden), a closed client
// (ErrClientClosed), a response that breaks the API contract (ErrBadRequest)
// and the caller's cancellation return their own error.
//
// The sandbox counts as gone when a plain read of it answers 404, when a
// complete batched read's successful answer omits it, or on the events
// socket's not-found, which counts only when the socket knew the sandbox
// (was_known) or this client has already seen a snapshot or event of it, as
// Wait describes. A batched read request that
// fails is never a missing sandbox and never completes the delete: a
// transient failure is retried within the budget, and any other ends the wait
// with its error (the request's own 404 as ErrNotImplemented, 501).
//
// The platform releases the sandbox's image and volumes a few seconds after it
// is destroyed: deleting them right away can return ErrConflict for a short
// while, so retry such a delete after a moment.
func (s *Sandbox) Delete(ctx context.Context, opts *LifecycleWaitOptions) error {
	return s.transition(ctx, lifecycleTransition{target: SandboxStateDestroyed}, opts)
}

type lifecycleTransition struct {
	action  string
	target  SandboxState
	failure SandboxState
}

func (s *Sandbox) transition(ctx context.Context, transition lifecycleTransition, opts *LifecycleWaitOptions) error {
	budget, err := lifecycleOptions(opts)
	if err != nil {
		return err
	}
	w, err := s.newWait(cmp.Or(transition.action, "delete"), []SandboxState{transition.target})
	if err != nil {
		return err
	}
	if transition.failure != "" {
		w.terminal = append(w.terminal, transition.failure)
	}
	// A macOS resume can change the boot mode: one read after the target
	// event fills it in. The class is checked when the event arrives: a
	// handle built from an id alone learns it only from a read during the wait.
	w.readAfterMacOSTarget = transition.action == "resume"
	request := apiRequest{Method: http.MethodPost, Path: w.path + "/" + transition.action}
	if transition.action == "" {
		request.Method, request.Path = http.MethodDelete, w.path
		w.missingIsDestroyed = true
	}
	var retryTime time.Duration
	if transition.action == "resume" {
		retryTime, err = s.client.retrySandboxCapacity(ctx, request, budget)
	} else {
		err = s.client.api().do(ctx, request)
	}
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
	return w.run(ctx)
}

// Start requests a cold boot of the sandbox identified by id, discarding saved
// memory and processes. It submits start without a preflight read and returns
// API refusals unchanged once retries end. Capacity retries share Timeout with
// readiness as on Sandbox.Start; NoWait disables them, WaitForever is unbounded.
func (c *Client) Start(ctx context.Context, id string, opts *LifecycleWaitOptions) error {
	s, err := c.lifecycleSandbox(id)
	if err != nil {
		return err
	}
	return s.Start(ctx, opts)
}

// Stop stops the sandbox identified by id, waiting up to 60 seconds by default.
func (c *Client) Stop(ctx context.Context, id string, opts *LifecycleWaitOptions) error {
	s, err := c.lifecycleSandbox(id)
	if err != nil {
		return err
	}
	return s.Stop(ctx, opts)
}

// Pause pauses the sandbox identified by id, waiting up to 60 seconds by default.
func (c *Client) Pause(ctx context.Context, id string, opts *LifecycleWaitOptions) error {
	s, err := c.lifecycleSandbox(id)
	if err != nil {
		return err
	}
	return s.Pause(ctx, opts)
}

// Resume resumes the paused sandbox identified by id, preserving memory and
// processes and waiting up to 60 seconds by default. See Sandbox.Resume.
// Capacity retries share Timeout with readiness as on Sandbox.Resume;
// NoWait disables them, WaitForever is unbounded.
func (c *Client) Resume(ctx context.Context, id string, opts *LifecycleWaitOptions) error {
	s, err := c.lifecycleSandbox(id)
	if err != nil {
		return err
	}
	return s.Resume(ctx, opts)
}

// Restart restarts the sandbox identified by id, waiting up to 60 seconds by
// default. See Sandbox.Restart.
func (c *Client) Restart(ctx context.Context, id string, opts *LifecycleWaitOptions) error {
	s, err := c.lifecycleSandbox(id)
	if err != nil {
		return err
	}
	return s.Restart(ctx, opts)
}

// Delete deletes the sandbox identified by id. See Sandbox.Delete for completion semantics.
func (c *Client) Delete(ctx context.Context, id string, opts *LifecycleWaitOptions) error {
	s, err := c.lifecycleSandbox(id)
	if err != nil {
		return err
	}
	return s.Delete(ctx, opts)
}

func (c *Client) lifecycleSandbox(id string) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if _, err := pathSegment(id); err != nil {
		return nil, err
	}
	return c.newSandbox(sandboxInit{Info: SandboxInfo{ID: id, Region: regionOf(id)}})
}
