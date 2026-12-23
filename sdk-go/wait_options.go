// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"slices"
	"time"
)

// LifecycleWaitOptions controls completion of a lifecycle operation.
// Timeout defaults to 60 seconds; NoWait returns after acceptance, and
// WaitForever (or a duration above 2,147,483.647 seconds) removes the SDK deadline.
// The context always bounds the operation. Other negative durations are invalid.
type LifecycleWaitOptions struct {
	// Timeout is the completion budget, not the ordinary HTTP request timeout.
	Timeout time.Duration
	// QueueTimeout is how long the server lets a Start, Resume or Restart
	// wait for capacity before it sends the sandbox back to rest (stopped, or
	// paused for a resume) and the wait returns *QueueTimeoutError. Nil omits
	// it: the server default is one day, capped by the deployment. WaitForever
	// selects the deployment's maximum; otherwise use whole seconds (1 to
	// 86400; 0 is sent and refused by the server). It is sent only when set,
	// is never derived from Timeout, and a short one (for example 10 to 30
	// seconds) is the fail-fast choice for callers that fail over to another
	// region. Stop, Pause and Delete refuse it with ErrBadRequest.
	QueueTimeout *time.Duration
}

// WaitOptions selects the state and budget for Sandbox.Wait.
type WaitOptions struct {
	// Until defaults to started when nil. An empty slice is invalid.
	// Valid targets are queued, starting, started, pausing, paused, stopping,
	// stopped, destroying and destroyed. Any one target completes the wait.
	Until []SandboxState
	// Timeout defaults to 60 seconds. NoWait skips observation; WaitForever
	// removes the SDK deadline. The context deadline still applies.
	Timeout time.Duration
}

const (
	waitSlice       = 30 * time.Second
	waitReadSlack   = 5 * time.Second
	waitMinInterval = 200 * time.Millisecond
	waitMaxInterval = 2 * time.Second
	// waitPendingInterval is the first spacing of a wake pending in the
	// queue (pollSpacing).
	waitPendingInterval = time.Second
	// waitFinalCheck is the most of a wait's budget left when it subscribes
	// again (contract client_rules.final_check).
	waitFinalCheck = 15 * time.Second
)

// pollSpacing is the spacing of a wait's reads. A read that answers the same
// wire status as the read before it doubles the spacing, up to
// waitMaxInterval; one that answers another resets it to waitMinInterval. The
// next read starts once the spacing has passed since the previous one began,
// so a read that took longer (one the server held, for instance) is followed
// at once. A state that does not move then costs one read per waitMaxInterval
// instead of one per waitMinInterval, however long each read takes, and the
// read after a change still follows within waitMinInterval. The zero value is
// ready to use.
//
// A read that shows a fenced wake still pending in the queue is spaced
// waitPendingInterval after the first such read, then waitMaxInterval: the
// queue is waiting for capacity, which frees up on no faster scale.
type pollSpacing struct {
	interval time.Duration
	last     string
	seen     bool
	pending  bool
}

// current is the spacing due after the latest read.
func (p *pollSpacing) current() time.Duration {
	if p.interval == 0 {
		return waitMinInterval
	}
	return p.interval
}

// observe records a read that answered state after elapsed and returns the
// pause due before the next read (zero when none is).
func (p *pollSpacing) observe(state string, elapsed time.Duration) time.Duration {
	return p.observeRead(state, false, elapsed)
}

// observeRead is observe for a read that may show a wake still pending.
func (p *pollSpacing) observeRead(state string, pending bool, elapsed time.Duration) time.Duration {
	switch {
	case pending && p.pending:
		p.interval = waitMaxInterval
	case pending:
		p.interval = waitPendingInterval
	case p.seen && !p.pending && state == p.last:
		p.interval = min(p.current()*2, waitMaxInterval)
	default:
		p.interval = waitMinInterval
	}
	p.last, p.seen, p.pending = state, true, pending
	return max(0, p.interval-elapsed)
}

func lifecycleWaitBudget(value time.Duration) (time.Duration, error) {
	switch {
	case value == 0:
		return time.Minute, nil
	case value == NoWait || value == WaitForever:
		return value, nil
	case value < 0:
		return 0, badRequest("wait budget must be positive, NoWait, or WaitForever")
	case value > maxTimerDuration:
		return WaitForever, nil
	default:
		return value, nil
	}
}

func lifecycleOptions(opts *LifecycleWaitOptions) (time.Duration, error) {
	if opts == nil {
		return lifecycleWaitBudget(0)
	}
	return lifecycleWaitBudget(opts.Timeout)
}

// waitDeadline returns the earlier of the SDK wait budget and the context's
// deadline, and whether the context's deadline is the one that binds.
func waitDeadline(ctx context.Context, budget time.Duration) (time.Time, bool) {
	deadline, _ := ctx.Deadline()
	if budget > 0 {
		local := time.Now().Add(budget)
		if deadline.IsZero() || local.Before(deadline) {
			return local, false
		}
	}
	return deadline, !deadline.IsZero()
}

func waitRemaining(deadline time.Time) time.Duration {
	if deadline.IsZero() {
		return WaitForever
	}
	return max(0, time.Until(deadline))
}

func waitTimeout(cause error) *Error {
	failure := newSDKError(CodeRequestTimeout, 408, "sandbox failed to reach the requested state before timeout")
	failure.Err = cause
	return failure
}

func waitWireState(state SandboxState) (string, error) {
	switch state {
	case SandboxStateQueued:
		return "queued", nil
	case SandboxStateStarting:
		return "booting", nil
	case SandboxStateStarted:
		return "running", nil
	case SandboxStatePausing, SandboxStatePaused, SandboxStateStopping, SandboxStateStopped:
		return string(state), nil
	case SandboxStateDestroying:
		return "deleting", nil
	case SandboxStateDestroyed:
		return "deleted", nil
	case SandboxStateUnknown, SandboxStateCreating, SandboxStateError:
		return "", badRequest("invalid sandbox wait state: " + string(state))
	default:
		return "", badRequest("invalid sandbox wait state: " + string(state))
	}
}

type sandboxWait struct {
	sandbox *Sandbox
	// operation names the call the wait belongs to in a terminal-state error.
	operation string
	// region is the sandbox's region when the wait began: with its id, it
	// names the socket endpoint its batched reads share.
	region   string
	path     string
	states   []SandboxState
	terminal []SandboxState
	deadline time.Time
	// contextDeadline reports that deadline is the caller's context deadline:
	// reaching it is the caller's context.DeadlineExceeded, not the SDK's
	// wait timeout, even before the context's own timer has fired.
	contextDeadline    bool
	missingIsDestroyed bool
	// confirmHeld (start, and restart's phases) does not take a target the events source
	// replays from what it held when the wait registered
	// (stateObservation.Held), which may be from before the operation: the
	// wait re-subscribes the id, and only a snapshot answering a subscribe
	// sent since then decides. A held terminal state gets the shared
	// confirming read, as for any wait (sandbox_wait_confirm.go). A frame
	// received after the wait registered is taken as for any wait.
	confirmHeld bool
	// versionedStarted: a fenced restart's first step, which a started ends
	// only at a known version (at or above the fence): an unversioned one
	// may be the started before the restart (wakeVerdict).
	versionedStarted bool
	// readAfterMacOSTarget follows a target report of started with one read
	// when the handle's class is macOS as the report arrives (a read during
	// the wait may have learned it). An event carries the state and the error
	// message; the boot mode and the reservation a macOS sandbox coming up
	// changes are in neither a frame nor a batch item, so the waits of a
	// sandbox coming up set it: Start, Resume,
	// and the create and fork waits. Other fields that move on
	// a transition (StartedAt, StoppedAt, UpdatedAt, SpotEvictedAt,
	// lifecycle-policy deadlines, the activity clock) stay as of the last read.
	readAfterMacOSTarget bool
	// lastRead is when the read after a macOS target that handed over to
	// polling began; the first poll read keeps the spacing after it.
	lastRead time.Time
	// spacing paces the single reads that follow a macOS target read.
	spacing pollSpacing
	// wake is the fence of a start, resume or restart whose 202 reported
	// its version: every observation is judged by the wake rule first
	// (wakeVerdict). Nil keeps every other wait, and a wake an older server
	// accepted, as they were.
	wake *wakeFence
	// submitted is the handle's submission sequence number
	// (Sandbox.noteSubmission) of the start, resume, restart or stop POST
	// this wait sent. A capacity retry renumbers it before each attempt, so
	// it holds the accepted attempt's number.
	submitted uint64
}

func (w *sandboxWait) target(state SandboxState) bool { return slices.Contains(w.states, state) }

// terminalError is the error for a terminal state the wait observed: a
// create that was never placed before its deadline is a *QueueTimeoutError,
// any other a *SandboxTerminalStateError.
func (w *sandboxWait) terminalError(outcome stateObservation) error {
	if w.operation == "create" && outcome.RawState == "failed" && outcome.Reason == createQueueTimedOut {
		return createQueueTimeoutError(w.sandbox.id, w.sandbox.Info().CreateTimeoutAt)
	}
	message := w.operation + " did not complete: sandbox " + w.sandbox.id + " is " + string(outcome.State)
	if outcome.Reason != "" {
		message += ": " + outcome.Reason
	}
	return &SandboxTerminalStateError{
		SDKError:  newSDKError("CONFLICT", 409, message),
		SandboxID: w.sandbox.id,
		State:     outcome.State, RawState: outcome.RawState, Reason: outcome.Reason, Operation: w.operation,
	}
}

// ended is the closed client's or the caller's error once either has ended:
// checked after a select took a result, which Go may pick over a close or a
// cancellation that became ready with it. A close or a cancellation wins.
func (w *sandboxWait) ended(ctx context.Context) error {
	if err := w.sandbox.client.ensureOpen(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return transportError(ctx, ctx.Err())
	}
	return nil
}

func (w *sandboxWait) check(ctx context.Context) error {
	if err := w.sandbox.client.ensureOpen(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return transportError(ctx, ctx.Err())
	}
	if waitRemaining(w.deadline) == 0 {
		return w.expiredAt(ctx, w.deadline)
	}
	return nil
}

// expiredAt is the error for a wait read bounded by deadline once it has
// passed: the caller's context.DeadlineExceeded when deadline is the wait's
// own deadline and that came from the caller's context (even before the
// context's timer fired), else the SDK's wait timeout.
func (w *sandboxWait) expiredAt(ctx context.Context, deadline time.Time) error {
	if w.contextDeadline && deadline.Equal(w.deadline) {
		return transportError(ctx, context.DeadlineExceeded)
	}
	return waitTimeout(nil)
}
