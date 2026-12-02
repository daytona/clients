// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"go.daytona.com/sdk/v2/internal/events"
)

// waitPongDeadline is the longest the final check waits for any frame after
// its re-subscribe before it reads the sandbox once (contract
// client_rules.final_check, the liveness pong deadline): min(this, half the
// budget left at the re-subscribe).
const waitPongDeadline = 10 * time.Second

// resubscribeSentPoll is how often the final check looks whether its queued
// re-subscribe has gone out (it is batched into the next subscribe frame).
const resubscribeSentPoll = 10 * time.Millisecond

// finalCheckSchedule is when a wait of budget re-subscribes its id (after it
// began: when min(waitFinalCheck, budget/4) is left, jittered ±10%), and how
// long the socket may then stay silent before the one read:
// min(waitPongDeadline, half the budget left), so the read runs inside the
// budget.
func finalCheckSchedule(
	budget time.Duration, jitter func(time.Duration) time.Duration,
) (resubscribeAfter, silence time.Duration) {
	left := min(waitFinalCheck, budget/4)
	if jitter != nil {
		// ±10% on the mark.
		left = jitter(left)
	}
	return budget - left, min(waitPongDeadline, left/2)
}

type sandboxWatch struct {
	events   <-chan stateObservation
	activity events.WatchLiveness
}

// waitObserver is one wait's view of its sources: the events socket while it
// decides, the batched reads while it cannot.
type waitObserver struct {
	w     *sandboxWait
	watch sandboxWatch
	retry *waitReadRetry
	// member reads the sandbox in batches while set; once ends it after one
	// answer (the final check's read).
	member *batchMember
	once   bool
	// changes is closed when the watch's session starts or stops reading.
	changes <-chan struct{}
	// confirmSince is when a reported state began to be confirmed: only a
	// snapshot answering a subscribe sent since then decides it.
	confirmSince time.Time
	// finalAt is when the final check re-subscribes; resubscribedAt when it
	// did, while its pong deadline runs.
	finalAt        time.Time
	resubscribedAt time.Time
	// queuedAt is when the final check queued its re-subscribe, until it goes
	// out (resubscribedAt is then when it did).
	queuedAt time.Time
	// silence is how long the socket may stay quiet after the final check's
	// re-subscribe before the one read.
	silence time.Duration
	// batchRaw is the wire status this wait's latest batched read showed (the
	// batch reader reads it from its own goroutine).
	batchRaw atomic.Pointer[string]
}

// observe decides the wait from the events socket. A state the socket already
// held when the wait registered (a terminal one, and under confirmHeld a
// target too) is confirmed by re-subscribing the id: the snapshot that
// answers decides. A terminal state a live report shows (other than
// destroyed) is confirmed by one read of the sandbox (confirmLiveReport). A
// bounded wait re-subscribes once more when min(15 s, budget/4) (±10%) is
// left, and is read once in
// a batch when the socket then stays silent for min(the pong deadline, half
// the budget left), inside the budget. When no
// socket can decide (events off, the socket refused, failed or not yet open
// after a refused mint), the sandbox is read in batches; a read decides at
// once.
func (w *sandboxWait) observe(ctx context.Context, watch sandboxWatch, retry *waitReadRetry) error {
	o := &waitObserver{w: w, watch: watch, retry: retry}
	defer o.stopReading()
	if remaining := waitRemaining(w.deadline); remaining > 0 && watch.events != nil {
		resubscribeAfter, silence := finalCheckSchedule(remaining, watch.activity.Jitter)
		o.finalAt, o.silence = time.Now().Add(resubscribeAfter), silence
	}
	if watch.events == nil {
		o.startReading(ctx, false)
	} else {
		o.followReading(ctx)
	}
	for {
		decided, err := o.step(ctx)
		if decided {
			return err
		}
	}
}

func (o *waitObserver) followReading(ctx context.Context) {
	if o.watch.activity.Reading == nil {
		return
	}
	reading, changes := o.watch.activity.Reading()
	o.changes = changes
	switch {
	case reading:
		o.startReading(ctx, false)
	case o.member != nil && !o.once:
		o.stopReading()
	}
}

func (o *waitObserver) startReading(ctx context.Context, once bool) {
	if o.member != nil {
		if !once {
			o.once = false
		}
		return
	}
	o.once = once
	o.member = o.w.sandbox.client.batches().join(ctx, o.w.sandbox.id, func() batchQuery {
		return o.w.batchQuery(&o.batchRaw)
	}, o.w.deadline)
}

func (o *waitObserver) stopReading() {
	if o.member != nil {
		o.w.sandbox.client.batches().leave(o.member)
		o.member, o.once = nil, false
	}
}

func (o *waitObserver) nextTimer() time.Duration {
	next := time.Duration(-1)
	consider := func(at time.Time) {
		if at.IsZero() {
			return
		}
		delay := max(0, time.Until(at))
		if next < 0 || delay < next {
			next = delay
		}
	}
	consider(o.w.deadline)
	if o.member == nil {
		switch {
		case !o.queuedAt.IsZero():
			// Waiting for the re-subscribe to go out (the flush delay, the
			// subscribe budget).
			consider(time.Now().Add(resubscribeSentPoll))
		case o.resubscribedAt.IsZero():
			consider(o.finalAt)
		default:
			consider(o.resubscribedAt.Add(o.silence))
		}
	}
	return next
}

func (o *waitObserver) step(ctx context.Context) (bool, error) {
	w := o.w
	var timer <-chan time.Time
	if delay := o.nextTimer(); delay >= 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		timer = t.C
	}
	var results <-chan batchResult
	if o.member != nil {
		results = o.member.results
	}
	select {
	case <-ctx.Done():
		return true, transportError(ctx, ctx.Err())
	case <-w.sandbox.client.ctx.Done():
		return true, closedError()
	case <-o.changes:
		o.followReading(ctx)
		return false, nil
	case <-timer:
		return o.onTimer(ctx)
	case result := <-results:
		return o.onRead(ctx, result)
	case event, ok := <-o.watch.events:
		if !ok {
			// No socket decides any more: read in batches.
			o.watch.events, o.changes = nil, nil
			o.startReading(ctx, false)
			return false, nil
		}
		return o.onEvent(ctx, event)
	}
}

func (o *waitObserver) onTimer(ctx context.Context) (bool, error) {
	w := o.w
	if waitRemaining(w.deadline) == 0 {
		return true, w.expiredAt(ctx, w.deadline)
	}
	if o.member != nil {
		return false, nil
	}
	if !o.queuedAt.IsZero() {
		o.checkResubscribeSent()
		return false, nil
	}
	if o.resubscribedAt.IsZero() {
		if !o.finalAt.IsZero() && !time.Now().Before(o.finalAt) {
			o.queueFinalResubscribe()
		}
		return false, nil
	}
	if time.Now().Before(o.resubscribedAt.Add(o.silence)) {
		return false, nil
	}
	if frame := o.watch.activity.Frame; frame != nil && frame().LastReceivedAt.After(o.resubscribedAt) {
		// The socket spoke since: it decides.
		o.finalAt, o.resubscribedAt = time.Time{}, time.Time{}
		return false, nil
	}
	o.finalAt, o.resubscribedAt = time.Time{}, time.Time{}
	o.startReading(ctx, true)
	return false, nil
}

// queueFinalResubscribe asks for the final check's re-subscribe, batched
// into the session's next subscribe frame; its silence window starts once
// that frame goes out (checkResubscribeSent).
func (o *waitObserver) queueFinalResubscribe() {
	o.queuedAt = time.Now()
	if o.watch.activity.Resubscribe != nil {
		o.watch.activity.Resubscribe()
	}
	if o.watch.activity.SentAt == nil {
		o.queuedAt, o.resubscribedAt = time.Time{}, time.Now()
	}
}

// checkResubscribeSent starts the final check's silence window once its
// re-subscribe has gone out: min(the pong deadline, half the budget left then).
func (o *waitObserver) checkResubscribeSent() {
	sent := time.Time{}
	if o.watch.activity.SentAt != nil {
		sent = o.watch.activity.SentAt()
	}
	if sent.Before(o.queuedAt) {
		return
	}
	o.queuedAt, o.resubscribedAt = time.Time{}, sent
	if !o.w.deadline.IsZero() {
		o.silence = min(o.silence, max(0, o.w.deadline.Sub(sent))/2)
	}
}

// readFailed handles a batch request that failed for this member.
func (o *waitObserver) readFailed(ctx context.Context, err error) (bool, error) {
	if o.once && !batchFailureDecisive(err) {
		// The final check's one read: a failure that decides nothing leaves
		// the wait to run out, with it as the cause. A failed batch request
		// is never a not-found.
		o.retry.lastErr = err
		o.stopReading()
		return false, nil
	}
	if stopped := o.w.retryReadError(ctx, err, o.retry); stopped != nil {
		return true, stopped
	}
	return false, nil
}

func (o *waitObserver) onRead(ctx context.Context, result batchResult) (bool, error) {
	w := o.w
	if !w.deadline.IsZero() && waitRemaining(w.deadline) == 0 {
		// A result that lost the race with the deadline (as the Python and
		// TypeScript timers settle it) does not extend the wait.
		return true, w.expiredAt(ctx, w.deadline)
	}
	if result.err != nil {
		return o.readFailed(ctx, result.err)
	}
	if result.unknown {
		// Some endpoints went unread: the id is read again next round (the
		// final check's one read ends here).
		if o.once {
			o.stopReading()
		}
		return false, nil
	}
	var outcome stateObservation
	if result.found {
		outcome = w.acceptBatchItem(result.detail)
		raw := outcome.RawState
		o.batchRaw.Store(&raw)
	} else {
		var err error
		missing := newSDKError(CodeNotFound, 404, "sandbox "+w.sandbox.id+" was not found")
		outcome, err = w.accept(waitReadResult{err: missing})
		if err != nil {
			return true, err
		}
	}
	o.retry.succeeded()
	if decided, outcomeErr := w.readOutcome(outcome); decided {
		if outcomeErr == nil && w.target(outcome.State) && outcome.State != SandboxStateDestroyed &&
			w.needsReadAfterTarget() {
			// A batch-wait item carries neither the boot mode nor the
			// reservation a macOS start or resume changes.
			o.stopReading()
			return o.readAfterTarget(ctx)
		}
		return true, outcomeErr
	}
	o.confirmSince = time.Time{}
	if o.once {
		o.stopReading()
	}
	return false, nil
}

func (o *waitObserver) onEvent(ctx context.Context, event stateObservation) (bool, error) {
	w := o.w
	if event.NotFound {
		return w.eventNotFound()
	}
	target := w.target(event.State)
	terminal := slices.Contains(w.terminal, event.State)
	switch {
	case o.answers(event):
		// A snapshot of a subscribe sent since then: it decides.
		o.confirmSince = time.Time{}
		return o.decide(ctx, event, target, terminal)
	case event.Held:
		if o.heldNeedsConfirming(event, target, terminal) {
			// May be from before the operation: a fresh snapshot decides.
			o.confirm()
			return false, nil
		}
		return o.decide(ctx, event, target, terminal)
	case w.confirmHeld && !o.confirmSince.IsZero() && !event.Answered.IsZero():
		// A snapshot as of before this wait: it confirms nothing.
		return false, nil
	case target:
		return o.decide(ctx, event, target, terminal)
	case terminal:
		// A live report: the runner may push a terminal state that is
		// provisional (destroyed included), and a fresh snapshot shows the
		// same, so one read of the sandbox confirms it.
		return o.confirmLiveReport(ctx, event)
	default:
		w.sandbox.observeWait(event)
		return false, nil
	}
}

// answers reports whether event is a snapshot answering a subscribe sent
// since the wait's confirmation began.
func (o *waitObserver) answers(event stateObservation) bool {
	return !o.confirmSince.IsZero() && !event.Answered.IsZero() && !event.Answered.Before(o.confirmSince)
}

// heldNeedsConfirming reports whether a state the source held when the wait
// registered needs a fresh snapshot: a terminal one (destroyed included: a
// runner's report is provisional until the platform commits it), and under
// confirmHeld (restart) a target too.
func (o *waitObserver) heldNeedsConfirming(_ stateObservation, target, terminal bool) bool {
	return terminal || target && o.w.confirmHeld
}

// confirmLiveReport confirms a terminal state a live socket report showed
// with one read of the sandbox while budget remains (contract
// client_rules.confirm): a target returns, a terminal state no lag can show
// (or the reported state itself, shown again) fails with the read's state and
// reason, and any other state keeps the wait on the socket. Without budget,
// or when the read fails with anything but refused credentials, a missing
// sandbox or a closed client, the report itself fails the wait.
func (o *waitObserver) confirmLiveReport(ctx context.Context, event stateObservation) (bool, error) {
	w := o.w
	if waitRemaining(w.deadline) != 0 {
		fresh, err := w.read(ctx, waitReadOptions{deadline: w.deadline})
		switch {
		case err == nil:
			if w.target(fresh.State) {
				return true, nil
			}
			lagFree := irreversibleState(fresh.State) || fresh.State == event.State
			if slices.Contains(w.terminal, fresh.State) && lagFree {
				return true, w.terminalError(fresh)
			}
			return false, nil
		case errors.Is(err, ErrNotFound) && event.State == SandboxStateDestroyed:
			// A sandbox the read no longer finds confirms a destroyed report.
		case ctx.Err() != nil, errors.Is(err, ErrClientClosed), errors.Is(err, ErrAuthentication),
			errors.Is(err, ErrForbidden), errors.Is(err, ErrNotFound):
			return true, err
		}
	}
	return true, w.terminalError(w.observeEvent(event, false))
}

func (o *waitObserver) confirm() {
	o.confirmSince = time.Now()
	if o.watch.activity.Resubscribe != nil {
		o.watch.activity.Resubscribe()
	}
}

// decide ends the wait on a state the socket reported (or confirmed): a target
// returns (a macOS start or resume reads once more first), a terminal state
// fails, and any other state keeps waiting.
func (o *waitObserver) decide(ctx context.Context, event stateObservation, target, terminal bool) (bool, error) {
	w := o.w
	if !target && !terminal {
		w.sandbox.observeWait(event)
		return false, nil
	}
	reported := w.observeEvent(event, target)
	if !target {
		return true, w.terminalError(reported)
	}
	if !w.needsReadAfterTarget() || event.State == SandboxStateDestroyed {
		return true, nil
	}
	return o.readAfterTarget(ctx)
}

// readAfterTarget fills in what a macOS start or resume changes and no frame
// carries (the boot mode, the reservation) with one read within the budget. A
// failed read keeps the observed success; a read outside the targets polls on.
func (o *waitObserver) readAfterTarget(ctx context.Context) (bool, error) {
	w := o.w
	if waitRemaining(w.deadline) == 0 {
		return true, nil
	}
	started := time.Now()
	fresh, err := w.read(ctx, waitReadOptions{deadline: w.deadline})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, ErrClientClosed) {
			return true, err
		}
		return true, nil
	}
	if w.target(fresh.State) {
		return true, nil
	}
	// Only a state no lag can show decides here. Anything else (a read behind
	// the event, or a later transition) polls for the rest of the budget.
	if slices.Contains(w.terminal, fresh.State) && irreversibleState(fresh.State) {
		return true, w.terminalError(fresh)
	}
	w.spacing.observe(observedState(fresh), time.Since(started))
	w.lastRead = started
	return true, w.poll(ctx, o.retry)
}

// batchQuery is what this wait's batched reads hold for: its one target's wire
// status, or nothing for several targets.
func (w *sandboxWait) batchQuery(batchRaw *atomic.Pointer[string]) batchQuery {
	query := batchQuery{endpoint: w.sandbox.client.sandboxEndpoint(w.sandbox.id, w.region)}
	targets := slices.Compact(slices.Sorted(slices.Values(w.states)))
	if len(targets) != 1 {
		return query
	}
	status, err := waitWireState(targets[0])
	if err != nil {
		return query
	}
	key := w.waitQueryKey(targets[0])
	if raw := batchRaw.Load(); raw != nil && answeredAtOnce(key, status, *raw) {
		// The server would answer a read held for this query at once while the
		// sandbox stays like this: the id moves to the unheld reads, so one
		// sandbox does not turn its held batch into polling.
		return query
	}
	query.key, query.status = key, status
	return query
}

// answeredAtOnce reports whether the server answers a read held with key for
// status at once while the sandbox's wire status is raw: a loose wait answers
// on stopping, stopped, deleting, deleted, failed and lost as well as the
// target, wait_exact on failed and lost only.
func answeredAtOnce(key, status, raw string) bool {
	switch {
	case raw == "" || raw == status:
		return false
	case raw == "failed" || raw == "lost":
		return true
	case key == "wait_exact":
		return false
	}
	return raw == "stopping" || raw == "stopped" || raw == "deleting" || raw == "deleted"
}

// batchFailureDecisive reports whether a failed batch request ends a wait
// whatever its sandbox's state: refused credentials, a closed client or the
// caller's own end. Its 404 says nothing about any one sandbox.
func batchFailureDecisive(err error) bool {
	return errors.Is(err, ErrAuthentication) || errors.Is(err, ErrForbidden) ||
		errors.Is(err, ErrClientClosed) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

func (w *sandboxWait) eventNotFound() (bool, error) {
	if w.missingIsDestroyed {
		w.sandbox.observeGone()
		return true, nil
	}
	return true, newSDKError(CodeNotFound, 404,
		"sandbox "+w.sandbox.id+" is no longer present; its final state was not retained")
}

// observeEvent records the event on the handle verbatim: its error message,
// or its absence, replaces the handle's. The returned observation is what a
// raised terminal error reports: a terminal event without a message borrows
// the reason of a matching full read for the error only, read before the
// handle is updated.
func (w *sandboxWait) observeEvent(event stateObservation, success bool) stateObservation {
	reported := event
	if reported.Reason == "" && !success {
		reported.Reason = w.sandbox.readReasonFor(event)
	}
	w.sandbox.observeWait(event)
	return reported
}

// needsReadAfterTarget reports whether a target event is followed by a read:
// only for Start and Resume of a sandbox the handle knows is macOS when the
// event arrives.
func (w *sandboxWait) needsReadAfterTarget() bool {
	return w.readAfterMacOSTarget && w.sandbox.Info().Class == SandboxClassMacOS
}

// irreversibleState reports the terminal states a lagging read cannot show by
// lagging; operation-specific ones (started for a pause, stopped or paused for
// a start) are also the state before the operation.
func irreversibleState(state SandboxState) bool {
	switch state {
	case SandboxStateDestroying, SandboxStateDestroyed, SandboxStateError:
		return true
	case SandboxStateQueued, SandboxStateCreating, SandboxStateStarting, SandboxStateStarted,
		SandboxStateStopping, SandboxStateStopped, SandboxStatePausing, SandboxStatePaused,
		SandboxStateUnknown:
		return false
	}
	return false
}
