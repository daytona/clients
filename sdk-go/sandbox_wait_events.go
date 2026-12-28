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

// waitPongDeadline is the longest the final check waits for this id's own
// answer after its re-subscribe before it reads the sandbox once (contract
// client_rules.final_check, the liveness pong deadline): min(this, half the
// budget left at the re-subscribe).
const waitPongDeadline = 10 * time.Second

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
	// received counts the updates taken from events (WatchLiveness.Delivered
	// counts those handed to it).
	received uint64
}

// took records an update taken from the watch: ok false means it ended.
func (s *sandboxWatch) took(ok bool) {
	if ok {
		s.received++
	}
}

// waitObserver is one wait's view of its sources: the events socket while it
// decides, the batched reads while it cannot.
type waitObserver struct {
	w     *sandboxWait
	watch sandboxWatch
	retry *waitReadRetry
	// member reads the sandbox in batches while set; once ends it after one
	// answer (the final check's read), which is unheld: it reads the sandbox
	// as it is now (unheld mirrors once for the batch reader's goroutine).
	member *batchMember
	// plainRead is a fenced wait's own confirming read while the report's
	// shared read is a batch-wait item, which carries no wake fields.
	plainRead *confirmFetch
	once      bool
	unheld    atomic.Bool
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
	// out (resubscribedAt is then when it did). sendBy is when, still not
	// out (a socket that dropped and whose reconnect hangs), it is no answer
	// either: the one read runs then.
	queuedAt time.Time
	sendBy   time.Time
	// sendLate: sendBy passed while the session had an open connection, so
	// the wait goes on for the send (the client's own pacing delays it), and
	// reads once if the connection closes first (checkUnsent).
	sendLate bool
	// silence is how long the socket may stay quiet after the final check's
	// re-subscribe before the one read.
	silence time.Duration
	// batchRaw is the wire status this wait's latest batched read showed (the
	// batch reader reads it from its own goroutine).
	batchRaw atomic.Pointer[string]
	// report is the terminal report being confirmed (reportKey names it);
	// rereadAt is when its one re-read is due, and repeatedAt when a frame
	// last repeated it after a read refuted it.
	report     stateObservation
	reportKey  string
	rereadAt   time.Time
	repeatedAt time.Time
	// judged is the report whose read judgedReads this wait judged last and
	// found refuting it: a later read, by any wait, is judged in turn.
	judged      *confirmReport
	judgedReads int
	// sent is closed when the id's next subscribe goes out, while the final
	// check's queued re-subscribe has not (WatchLiveness.SentAt).
	sent <-chan struct{}
	// finalAnswered: a snapshot of this id answered the final check's
	// re-subscribe; limited is closed when the id is refused with LIMIT
	// meanwhile (WatchLiveness.Limited).
	finalAnswered bool
	limited       <-chan struct{}
	// queued holds frames taken off the watch while the wait looked for a
	// newer target during a confirming read (queuedTargetWins), handled
	// first by the next steps; watchEnded, that the watch closed meanwhile.
	queued     []stateObservation
	watchEnded bool
	// finalMoves is the watch's move count when the final check queued its
	// re-subscribe: after a move, it re-subscribes on the new session.
	finalMoves uint64
}

// observe decides the wait from the events socket. A terminal state that is
// not a target, destroyed included, whether a frame reports it or the socket
// held it when the wait registered, is confirmed by a confirming read shared
// by every wait on the sandbox (by identity) in the client, batched with the
// others that fall due together (a plain read when alone: confirmTerminal);
// a report that read refuted decides nothing when repeated, held or not.
// Under confirmHeld, a held target is confirmed by re-subscribing the id: the
// snapshot that answers decides. A bounded wait the event stream decides (a
// wait read in batches has none) re-subscribes once more when
// min(15 s, budget/4) (±10%) is left, and is read once in a batch, unheld,
// when this id's own answer does not arrive within min(the pong deadline,
// half the budget left), inside the budget; another id's frame or a pong does
// not count. The README's "How waits work" states the full rules. When no
// socket can decide (events off, the socket refused, failed or not yet open
// after a refused mint), the sandbox is read in batches; a read decides at
// once.
func (w *sandboxWait) observe(ctx context.Context, watch sandboxWatch, retry *waitReadRetry) error {
	o := &waitObserver{w: w, watch: watch, retry: retry}
	defer o.stopReading()
	book := w.sandbox.client.confirmations()
	book.acquire(w.sandbox.id)
	defer book.release(w.sandbox.id)
	if w.confirmHeld && watch.events != nil && watch.activity.Pending {
		// A snapshot of a subscribe sent before this step is on its way (the
		// held state is hidden meanwhile): it may predate the operation, so
		// only the snapshot of a fresh subscribe, or a live event, decides.
		o.confirm()
	}
	if remaining := waitRemaining(w.deadline); remaining > 0 && watch.events != nil {
		resubscribeAfter, silence := finalCheckSchedule(remaining, watch.activity.Jitter)
		o.finalAt, o.silence = time.Now().Add(resubscribeAfter), silence
	}
	if watch.events == nil {
		o.startReading(ctx, false)
	} else if decided, err := o.followReading(ctx); decided {
		return err
	}
	for {
		decided, err := o.step(ctx)
		if decided {
			return err
		}
	}
}

// onReadingChange follows a change of the socket's reading mode, which may
// also have opened or closed its connection (checkUnsent).
func (o *waitObserver) onReadingChange(ctx context.Context) (bool, error) {
	if decided, err := o.followReading(ctx); decided {
		return true, err
	}
	o.checkUnsent(ctx)
	return false, nil
}

// followReading follows the socket's reading mode: batched reads while it
// reads, none otherwise. Before the batched reads start, the frames the watch
// has already delivered are judged (judgeDelivered): a target among them
// decides the wait with no request, as Python and TypeScript settle such a
// waiter before their socket starts reading. It reports whether they did.
func (o *waitObserver) followReading(ctx context.Context) (bool, error) {
	if o.watch.activity.Reading == nil {
		return false, nil
	}
	reading, changes := o.watch.activity.Reading()
	if reading && o.member == nil {
		if decided, err := o.judgeDelivered(ctx); decided {
			return true, err
		}
		// Judging may have read (a confirming read): the mode is read again.
		reading, changes = o.watch.activity.Reading()
	}
	o.changes = changes
	o.checkMoved()
	switch {
	case reading:
		o.startReading(ctx, false)
	case o.member != nil && !o.once:
		o.stopReading()
	}
	return false, nil
}

func (o *waitObserver) startReading(ctx context.Context, once bool) {
	if o.member != nil {
		// A member already reads the wait. The final check's one read stays
		// one, whatever the socket does before its answer: it ends with that
		// answer (endOnce), and the batched reads follow only if no socket
		// can decide then.
		return
	}
	o.once = once
	o.unheld.Store(once)
	w := o.w
	// The final check's one read never rides a request already on the wire:
	// it reads the sandbox as it is after its re-subscribe went unanswered,
	// and an answer to an earlier request may predate that. A fenced wait's
	// query is unheld (readsHeld), so it shares only unheld rounds.
	o.member = w.sandbox.client.batches().join(ctx, w.sandbox.id, func() batchQuery {
		return w.batchQuery(&o.batchRaw, o.unheld.Load())
	}, w.deadline, w.readDecides, !w.mayRide() || once, once, w.wake != nil)
}

// endOnce ends the final check's one read once it is answered: the wait goes
// on with batched reads if no socket can decide now, else on the socket.
func (o *waitObserver) endOnce(ctx context.Context) {
	o.stopReading()
	if o.socketCannotDecide() {
		o.startReading(ctx, false)
	}
}

// socketCannotDecide reports whether the wait is read in batches now: its
// watch ended, or its socket is reading.
func (o *waitObserver) socketCannotDecide() bool {
	if o.watch.events == nil {
		return true
	}
	if o.watch.activity.Reading == nil {
		return false
	}
	reading, _ := o.watch.activity.Reading()
	return reading
}

func (o *waitObserver) stopReading() {
	if o.member != nil {
		o.w.sandbox.client.batches().leave(o.member)
		o.member, o.once = nil, false
		o.unheld.Store(false)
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
	consider(o.rereadAt)
	if o.member == nil {
		switch {
		case !o.queuedAt.IsZero():
			// Waiting for the re-subscribe to go out (the flush delay, the
			// subscribe budget): o.sent wakes the step, or sendBy decides
			// (checkUnsent); once it passed on an open connection, a send or
			// the connection's end (o.changes) does.
			if !o.sendLate {
				consider(o.sendBy)
			}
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
	if handled, decided, err := o.takeQueued(ctx); handled {
		return decided, err
	}
	var results <-chan *batchResult
	if o.member != nil {
		results = o.member.results
	}
	sent, limited := o.finalCheckSignals()
	select {
	case <-ctx.Done():
		return true, transportError(ctx, ctx.Err())
	case <-w.sandbox.client.ctx.Done():
		return true, closedError()
	case <-o.changes:
		return o.onReadingChange(ctx)
	case <-timer:
		return o.onTimer(ctx)
	case <-sent:
		if !o.checkMoved() {
			o.checkResubscribeSent()
		}
		return false, nil
	case <-limited:
		// A move since the re-subscribe starts the check over on the new
		// session: a refusal there answers none of this wait's requests (as
		// Python and TypeScript look for a move before a LIMIT).
		if !o.checkMoved() {
			o.checkLimited(ctx)
		}
		return false, nil
	case result := <-results:
		o.member.next()
		if stopped := w.ended(ctx); stopped != nil {
			return true, stopped
		}
		return o.onRead(ctx, result)
	case event, ok := <-o.watch.events:
		o.watch.took(ok)
		return o.onWatch(ctx, event, ok)
	}
}

// batchOutcome is what a batched read's answer shows: its item, or the
// sandbox missing.
func (o *waitObserver) batchOutcome(result *batchResult) (stateObservation, error) {
	w := o.w
	if !result.found {
		missing := newSDKError(CodeNotFound, 404, "sandbox "+w.sandbox.id+" was not found")
		return w.accept(waitReadResult{err: missing})
	}
	var outcome stateObservation
	var err error
	if result.plain {
		outcome, err = w.accept(waitReadResult{detail: result.detail})
	} else {
		outcome, err = w.acceptBatchItem(result.detail)
	}
	if err != nil {
		return outcome, err
	}
	raw := outcome.RawState
	o.batchRaw.Store(&raw)
	return outcome, nil
}

// judgeDelivered handles, through the frame path (onEvent), every frame the
// watch has delivered so far, in order, before a read's answer is judged.
// They stay queued while each is judged, so a confirming read one of them
// starts sees the later ones (queuedSupersedes). The watch's end is left for
// the next step (takeQueued), and so are the frames a confirming read queues
// meanwhile (queuedTargetWins), delivered after the answer.
func (o *waitObserver) judgeDelivered(ctx context.Context) (bool, error) {
	o.queued = o.drainDelivered(ctx)
	for n := len(o.queued); n > 0 && len(o.queued) > 0; n-- {
		event := o.queued[0]
		o.queued = o.queued[1:]
		if stopped := o.w.ended(ctx); stopped != nil {
			return true, stopped
		}
		if decided, err := o.onEvent(ctx, event); decided {
			return true, err
		}
	}
	return false, nil
}

// onWatch handles what the watch delivered: a frame, or its end.
func (o *waitObserver) onWatch(ctx context.Context, event stateObservation, ok bool) (bool, error) {
	if stopped := o.w.ended(ctx); stopped != nil {
		return true, stopped
	}
	if !ok {
		// No socket decides any more: read in batches.
		o.watch.events, o.changes = nil, nil
		o.startReading(ctx, false)
		return false, nil
	}
	return o.onEvent(ctx, event)
}

// takeQueued handles what queuedTargetWins took off the watch before the next
// select: one queued frame, or the watch's end. handled reports whether it did.
func (o *waitObserver) takeQueued(ctx context.Context) (handled, decided bool, err error) {
	if len(o.queued) > 0 {
		event := o.queued[0]
		o.queued = o.queued[1:]
		if stopped := o.w.ended(ctx); stopped != nil {
			return true, true, stopped
		}
		decided, err = o.onEvent(ctx, event)
		return true, decided, err
	}
	if o.watchEnded {
		// No socket decides any more: read in batches.
		o.watchEnded, o.changes = false, nil
		o.startReading(ctx, false)
		return true, false, nil
	}
	return false, false, nil
}

// finalCheckSignals are what the final check waits on besides its timer: its
// re-subscribe going out, then a LIMIT refusal of the id.
func (o *waitObserver) finalCheckSignals() (sent, limited <-chan struct{}) {
	if o.member != nil {
		return nil, nil
	}
	if !o.queuedAt.IsZero() {
		sent = o.sent
	}
	if !o.resubscribedAt.IsZero() {
		limited = o.limited
	}
	return sent, limited
}

func (o *waitObserver) onTimer(ctx context.Context) (bool, error) {
	w := o.w
	if waitRemaining(w.deadline) == 0 {
		return o.atDeadline(ctx)
	}
	if !o.rereadAt.IsZero() && !time.Now().Before(o.rereadAt) {
		return o.onReread(ctx)
	}
	if o.member != nil {
		return false, nil
	}
	if !o.queuedAt.IsZero() {
		o.checkUnsent(ctx)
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
	if o.checkMoved() {
		return false, nil
	}
	// Frames the hub handed to the watch before the window ended, some still
	// on their way from the watch's backlog, are taken first (the next steps
	// handle them, in order): the id's answer among them counts.
	if pending := o.drainDelivered(ctx); len(pending) > 0 {
		o.queued = pending
		return false, nil
	}
	// Only this id's own answer counts: a snapshot answering the
	// re-subscribe (a NOT_FOUND decides on its own). Another id's frame or a
	// pong does not, and a snapshot repeating a refuted report answers
	// nothing: the read still runs.
	if o.finalAnswered && o.repeatedAt.Before(o.resubscribedAt) {
		o.endFinalCheck()
		return false, nil
	}
	o.finalRead(ctx)
	return false, nil
}

// onReread makes the due re-read of a refuted report. Frames delivered before
// it fell due come first: a target or a newer state among them saves the read.
func (o *waitObserver) onReread(ctx context.Context) (bool, error) {
	if decided, err := o.judgeDelivered(ctx); decided {
		return true, err
	}
	if o.rereadAt.IsZero() || time.Now().Before(o.rereadAt) {
		// A delivered frame ended or moved the re-reads.
		return false, nil
	}
	o.rereadAt = time.Time{}
	return o.confirmRead(ctx, true)
}

// checkUnsent reads once when the final check's re-subscribe is still not out
// after its window and the session has no open connection (it dropped and its
// reconnect hangs): no answer can come. While a connection is open, the delay
// is the client's own pacing (the flush delay, the subscribe budget): the wait
// goes on for the send, whose silence window then runs, and reads once if the
// connection closes before it (o.changes wakes the step), inside the budget.
func (o *waitObserver) checkUnsent(ctx context.Context) {
	if o.member != nil || o.queuedAt.IsZero() || time.Now().Before(o.sendBy) {
		return
	}
	// A move re-queues the re-subscribe on the new session (the window is
	// kept), which then decides.
	o.checkMoved()
	if o.queuedAt.IsZero() {
		return
	}
	if o.watch.activity.Open != nil && o.watch.activity.Open() {
		o.sendLate = true
		return
	}
	if o.queueDelivered(ctx) {
		// The queued frames come first; the window has passed, so the timer
		// looks again right after them (sendLate would leave no timer
		// armed), and the read follows unless one of them answered.
		o.sendLate = false
		return
	}
	o.queuedAt, o.sendBy, o.sent, o.sendLate = time.Time{}, time.Time{}, nil, false
	o.finalRead(ctx)
}

// queueDelivered takes the frames the hub has handed to the watch so far
// (drainDelivered) for the next steps, before a final-check signal starts its
// one read: a target or the id's answer among them saves the read. True when
// there were any; the signal is looked at again after them.
func (o *waitObserver) queueDelivered(ctx context.Context) bool {
	pending := o.drainDelivered(ctx)
	o.queued = pending
	return len(pending) > 0
}

func (o *waitObserver) endFinalCheck() {
	o.finalAt, o.resubscribedAt, o.finalAnswered, o.limited = time.Time{}, time.Time{}, false, nil
}

// finalRead reads the sandbox once, through the batched reads.
func (o *waitObserver) finalRead(ctx context.Context) {
	o.endFinalCheck()
	o.startReading(ctx, true)
}

// checkLimited reads at once when the id was refused with LIMIT since the
// final check's re-subscribe went out: no snapshot will answer it.
func (o *waitObserver) checkLimited(ctx context.Context) {
	if o.watch.activity.Limited == nil {
		o.limited = nil
		return
	}
	at, next := o.watch.activity.Limited()
	if !at.IsZero() && !at.Before(o.resubscribedAt) {
		if o.queueDelivered(ctx) {
			return
		}
		o.finalRead(ctx)
		return
	}
	o.limited = next
}

// queueFinalResubscribe asks for the final check's re-subscribe, batched
// into the session's next subscribe frame; its silence window starts once
// that frame goes out (checkResubscribeSent).
func (o *waitObserver) queueFinalResubscribe() {
	if o.queuedAt.IsZero() {
		// The send window runs from the first queueing: a move before the
		// frame went out (checkMoved) keeps it.
		o.sendBy = time.Now().Add(o.silence)
		if !o.w.deadline.IsZero() {
			o.sendBy = time.Now().Add(min(o.silence, max(0, time.Until(o.w.deadline))/2))
		}
		o.sendLate = false
	}
	o.queuedAt = time.Now()
	if o.watch.activity.Moves != nil {
		o.finalMoves = o.watch.activity.Moves()
	}
	if o.watch.activity.Resubscribe != nil {
		// A window shorter than the flush delay sends the frame at once.
		o.watch.activity.Resubscribe(max(0, time.Until(o.sendBy)))
	}
	if o.watch.activity.SentAt == nil {
		o.queuedAt, o.sendBy, o.resubscribedAt = time.Time{}, time.Time{}, time.Now()
		o.finalAnswered = false
		o.armLimited(o.resubscribedAt)
		return
	}
	o.checkResubscribeSent()
}

// checkMoved restarts a pending final check on the watch's new session when
// routing moved the watch since its re-subscribe was queued: a send or a
// snapshot of the old session, or one the target sent for its own watches,
// answers none of this wait's requests. True when it restarted.
func (o *waitObserver) checkMoved() bool {
	if o.watch.activity.Moves == nil || (o.queuedAt.IsZero() && o.resubscribedAt.IsZero()) {
		return false
	}
	if o.watch.activity.Moves() == o.finalMoves {
		return false
	}
	o.resubscribedAt, o.finalAnswered, o.limited, o.sent = time.Time{}, false, nil, nil
	o.queueFinalResubscribe()
	return true
}

// armLimited makes the step wait for a LIMIT refusal of the id: one since the
// re-subscribe went out at sent reads at once (the next step).
func (o *waitObserver) armLimited(sent time.Time) {
	if o.watch.activity.Limited == nil {
		return
	}
	at, next := o.watch.activity.Limited()
	o.limited = next
	if !at.IsZero() && !at.Before(sent) {
		closed := make(chan struct{})
		close(closed)
		o.limited = closed
	}
}

// checkResubscribeSent starts the final check's silence window once its
// re-subscribe has gone out: min(the pong deadline, half the budget left then).
func (o *waitObserver) checkResubscribeSent() {
	if o.queuedAt.IsZero() {
		// Already learned of (an answer taken first did, noteFinalAnswer):
		// a later look must not forget that answer.
		return
	}
	sent, next := o.watch.activity.SentAt()
	if sent.Before(o.queuedAt) {
		// Not out yet: wake when the id's next subscribe goes out.
		o.sent = next
		return
	}
	o.queuedAt, o.sendBy, o.resubscribedAt, o.sent = time.Time{}, time.Time{}, sent, nil
	o.finalAnswered = false
	if !o.w.deadline.IsZero() {
		o.silence = min(o.silence, max(0, o.w.deadline.Sub(sent))/2)
	}
	o.armLimited(sent)
}

// readFailed handles a batch request that failed for this member.
func (o *waitObserver) readFailed(ctx context.Context, err error, plain bool) (bool, error) {
	// A batch-wait request's every 429 is transient (batchReadRetryable).
	transient := batchReadRetryable
	if plain {
		// A plain read of the sandbox (plainRead): a 429 naming
		// LIMIT_EXCEEDED is final there.
		transient = readRetryable
	}
	if o.once && transient(err) && !batchFailureDecisive(err) {
		// The final check's one read is not retried: a transient failure
		// leaves the wait to run out, with it as the cause. Any other failure
		// ends the wait with that error, never as a not-found.
		o.retry.lastErr = err
		o.endOnce(ctx)
		return false, nil
	}
	if stopped := o.w.check(ctx); stopped != nil {
		return true, stopped
	}
	if !o.retry.missedIf(err, transient) {
		return true, err
	}
	return false, nil
}

func (o *waitObserver) onRead(ctx context.Context, result *batchResult) (bool, error) {
	w := o.w
	if !w.deadline.IsZero() && waitRemaining(w.deadline) == 0 {
		// A result that lost the race with the deadline (as the Python and
		// TypeScript timers settle it) does not extend the wait: the
		// deadline decides, as when its timer is taken first.
		return o.atDeadline(ctx)
	}
	// Frames the hub handed to the watch before this answer, some still on
	// their way from the watch's backlog, are judged first, in order, as
	// Python and TypeScript dispatch a frame when it arrives: a target among
	// them ends the wait, and the read's answer then decides nothing.
	if decided, err := o.judgeDelivered(ctx); decided {
		return true, err
	}
	if w.batchServes(result) {
		return o.judgeRead(ctx, result)
	}
	// The batched answer cannot decide this fenced wake: the wait reads the
	// sandbox itself, unheld, and stays in its batch (an answer omitting the
	// sandbox leaves it there: keepOmitted; it joins again when anything else
	// took it out). A failed read's backoff,
	// or the server's hint, still spaces those reads while the batch reads
	// the sandbox: until it passes, the answer decides nothing.
	member := o.member
	if o.retry.remaining() > 0 && member != nil && w.sandbox.client.batches().placed(member) {
		return false, nil
	}
	plain, decided, err := o.plainReadJudgingFrames(ctx)
	if decided {
		return true, err
	}
	if stopped := w.ended(ctx); stopped != nil {
		return true, stopped
	}
	if decided, err = o.judgeRead(ctx, plain); decided {
		return true, err
	}
	return o.keepBatched(ctx, member)
}

// plainReadJudgingFrames makes the wait's own plain read while it goes on
// judging the frames the watch delivers, through the frame path (onEvent), as
// judgeDelivered judges those delivered before an answer: a frame that
// decides the wait ends it at once (decided), and the read is abandoned. The
// watch's end is left for the next step (takeQueued).
func (o *waitObserver) plainReadJudgingFrames(ctx context.Context) (*batchResult, bool, error) {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan *batchResult, 1)
	go func() { done <- o.w.plainRead(readCtx) }()
	for {
		select {
		case result := <-done:
			return result, false, nil
		case event, ok := <-o.watch.events:
			o.watch.took(ok)
			if !ok {
				o.watch.events, o.watchEnded = nil, true
				continue
			}
			if decided, err := o.onEvent(ctx, event); decided {
				cancel()
				<-done
				return nil, true, err
			}
		}
	}
}

// keepBatched joins the wait's batch again when a batched answer its own
// plain read overruled took it out, while member still reads it. An answer
// the batch delivered while the plain read was in flight (one that decided
// the member and so took it out) is judged first: leaving the batch would
// drop it unread.
func (o *waitObserver) keepBatched(ctx context.Context, member *batchMember) (bool, error) {
	if member == nil || o.member != member || o.w.sandbox.client.batches().placed(member) {
		return false, nil
	}
	select {
	case result := <-member.results:
		member.next()
		if decided, err := o.onRead(ctx, result); decided {
			return true, err
		}
		return o.keepBatched(ctx, member)
	default:
	}
	o.stopReading()
	if o.socketCannotDecide() {
		o.startReading(ctx, false)
	}
	return false, nil
}

// judgeRead judges a read's answer: a batched one, or a fenced wait's own
// plain read.
func (o *waitObserver) judgeRead(ctx context.Context, result *batchResult) (bool, error) {
	w := o.w
	if result.err != nil {
		return o.readFailed(ctx, result.err, result.plain)
	}
	if result.unknown {
		// Some endpoints went unread: the id is read again next round (the
		// final check's one read ends here). It is a read that was not had:
		// the wait's timeout carries it as its cause, as in Python and
		// TypeScript.
		o.retry.lastErr = unreadError(w.sandbox.id)
		if o.once {
			o.endOnce(ctx)
		}
		return false, nil
	}
	outcome, err := o.batchOutcome(result)
	if err != nil {
		return true, err
	}
	o.retry.succeeded()
	if decided, outcomeErr := w.readOutcome(outcome); decided {
		if outcomeErr == nil && w.target(outcome.State) && !outcome.fullRead && w.needsReadAfterTarget(outcome.State) {
			// A batch-wait item carries neither the boot mode nor the
			// reservation a macOS start or resume changes; a plain read
			// carries both.
			o.stopReading()
			return o.readAfterTarget(ctx)
		}
		return true, outcomeErr
	}
	o.confirmSince = time.Time{}
	if o.once {
		o.endOnce(ctx)
	}
	return false, nil
}

func (o *waitObserver) onEvent(ctx context.Context, event stateObservation) (bool, error) {
	w := o.w
	o.noteFinalAnswer(event)
	if ruled, decided, err := o.firstRuling(ctx, event); ruled {
		return decided, err
	}
	target := w.target(event.State)
	terminal := slices.Contains(w.terminal, event.State)
	switch {
	case target && o.repeatsRefuted(event):
		// A repeat of a report a read refuted decides nothing, not even for
		// a wait whose target it is: the wait judges that stored read
		// instead (Python and TypeScript return for the whole id).
		return o.confirmTerminal(ctx, event)
	case o.answers(event):
		// A snapshot of a subscribe sent since then: it decides a target; a
		// terminal state is confirmed by a read like any other.
		o.confirmSince = time.Time{}
		if terminal && !target {
			return o.confirmTerminal(ctx, event)
		}
		return o.decide(ctx, event, target, terminal)
	case event.Held && target && w.confirmHeld:
		// A held target may predate the operation (a start, or a restart,
		// which ends where it began): a fresh snapshot decides.
		o.confirm()
		return false, nil
	case w.confirmHeld && !o.confirmSince.IsZero() && !event.Answered.IsZero():
		// A snapshot as of before this wait: it confirms nothing.
		return false, nil
	case target:
		return o.decide(ctx, event, target, terminal)
	case terminal:
		// A terminal report, live or held, destroyed included, may be
		// provisional even when a fresh snapshot repeats it, so one read of
		// the sandbox confirms it.
		return o.confirmTerminal(ctx, event)
	default:
		return o.decide(ctx, event, target, terminal)
	}
}

// atDeadline ends a wait whose budget is spent. Frames the watch delivered
// before the deadline but the wait has not handled yet (its timer and the
// frames were ready together) are taken first, in order, as Python and
// TypeScript dispatch a frame when it arrives: a target ends the wait in
// success, a sandbox gone ends it as a not-found does, any other state is
// recorded on the handle (as Python and TypeScript record every frame on
// arrival), and the latest terminal report still standing (not one the wait's read already refuted,
// and not superseded by a later state) ends it: by a read of it another wait
// stored before this wait's deadline, judged as takeShared does, else with
// that reported state. Otherwise the wait times out.
func (o *waitObserver) atDeadline(ctx context.Context) (bool, error) {
	w := o.w
	pending := o.drainDelivered(ctx)
	if stopped := w.ended(ctx); stopped != nil {
		return true, stopped
	}
	var report *stateObservation
	var applied appliedAtDeadline
	for _, event := range pending {
		target := w.target(event.State)
		terminal := slices.Contains(w.terminal, event.State)
		verdict := w.wakeVerdict(event)
		switch {
		case event.NotFound:
			return w.eventNotFound()
		case verdict != wakeOpen:
			if decided, err := o.wakeAtDeadline(event, verdict, &applied, &report); decided {
				return true, err
			}
		case target && o.repeatsRefuted(event):
			// A repeat of a report a read refuted decides nothing for a wait
			// whose target it is, as in onEvent: it is judged like the report.
			report = o.standingReport(event, report)
		case target && !o.unconfirmedForStep(event):
			return o.decide(ctx, event, true, terminal)
		case target:
			// The held target of a start's wait or a restart step, not yet
			// confirmed, or a snapshot from before the wait or step: it
			// decides nothing.
		case !terminal:
			// Another state: an earlier report no longer stands, and the
			// handle records it, with decide's bookkeeping for a frame handled
			// in time.
			o.dropShared(event)
			o.dropReport(event)
			w.observeWait(event)
			applied.note(event)
			report = nil
		case o.staleAtDeadline(event, applied):
		default:
			report = o.standingReport(event, report)
		}
	}
	if report != nil {
		o.report, o.reportKey = *report, reportKey(*report)
		return o.reportAtDeadline(ctx)
	}
	return true, w.expiredAt(ctx, w.deadline)
}

// appliedAtDeadline is the newest state the deadline drain applied that is
// neither a target nor a terminal state: an older terminal frame behind it in
// the backlog no longer stands, as the book's newerThan rules for frames
// handled in time.
type appliedAtDeadline struct {
	version float64
	has     bool
}

func (a *appliedAtDeadline) note(event stateObservation) {
	if !event.Held && (!a.has || event.Version > a.version) {
		a.version, a.has = event.Version, true
	}
}

// staleAtDeadline reports whether a terminal frame the deadline drain takes
// is older than a state already applied: the book's newer report or state,
// or a newer one the drain applied before it.
func (o *waitObserver) staleAtDeadline(event stateObservation, applied appliedAtDeadline) bool {
	return o.newerThan(event) || (applied.has && event.Version < applied.version)
}

// standingReport is the report a terminal frame leaves standing at the
// deadline: the frame's own, unless it repeats a report this wait's read
// already refuted with no newer finished read of it this wait has not judged
// (then current stays).
func (o *waitObserver) standingReport(event stateObservation, current *stateObservation) *stateObservation {
	if o.reportKey == reportKey(event) && o.judged != nil && !o.unjudgedReadOf(event) {
		return current
	}
	return &event
}

// reportAtDeadline ends a wait on the report it holds once its deadline
// fired. A read of that report already stored (another wait's) is judged as
// the stored-read path does (takeShared): a read that ended before the
// deadline decides by what it showed, not by the report.
func (o *waitObserver) reportAtDeadline(ctx context.Context) (bool, error) {
	book := o.w.sandbox.client.confirmations()
	book.mu.Lock()
	if s := book.ids[sandboxIdentity(o.w.sandbox.id)]; s != nil && s.report != nil &&
		s.report.key == o.reportKey && s.report.has && s.report.fetch == nil {
		r := s.report
		shared := sharedRead{r.fresh, r.err, r.read, r.lastAt}
		judgedBefore := o.judged == r && o.judgedReads == r.reads
		book.mu.Unlock()
		return o.takeShared(ctx, book, r, shared, judgedBefore)
	}
	book.mu.Unlock()
	return o.reportDecides(ctx)
}

// unjudgedReadOf reports whether the client holds a finished read of event's
// report newer than the one this wait judged.
func (o *waitObserver) unjudgedReadOf(event stateObservation) bool {
	book := o.w.sandbox.client.confirmations()
	book.mu.Lock()
	defer book.mu.Unlock()
	s := book.ids[sandboxIdentity(o.w.sandbox.id)]
	if s == nil || s.report == nil {
		return false
	}
	r := s.report
	return r.key == reportKey(event) && r.has && r.fetch == nil && (o.judged != r || o.judgedReads != r.reads)
}

// drainDelivered takes the frames queued for the wait and every one the hub
// has handed to the watch so far, in order. Some may still be on their way
// from the hub's backlog into the channel: it waits for exactly those
// (WatchLiveness.Delivered), and stops if the watch ends or the client
// closes. A source that does not count takes what is ready.
func (o *waitObserver) drainDelivered(ctx context.Context) []stateObservation {
	pending := o.queued
	o.queued = nil
	var delivered uint64
	if o.watch.activity.Delivered != nil {
		delivered = o.watch.activity.Delivered()
	}
	for o.watch.events != nil {
		var event stateObservation
		var ok bool
		if o.watch.received < delivered {
			select {
			case event, ok = <-o.watch.events:
			case <-ctx.Done():
				return pending
			case <-o.w.sandbox.client.ctx.Done():
				return pending
			}
		} else {
			var ready bool
			if event, ok, ready = receiveReady(o.watch.events); !ready {
				break
			}
		}
		o.watch.took(ok)
		if !ok {
			o.watch.events, o.watchEnded = nil, true
			break
		}
		pending = append(pending, event)
	}
	return pending
}

// mayRide reports whether the wait may take the answer of a batched request
// that was on the wire before it joined (batchSlot.rides). That answer may
// predate the wait's own operation, so a wait it could mislead never does:
// one confirming held states (Restart, whose steps end where the sandbox
// began), and one with a terminal state a lagging read can show (an
// operation's own failure state, such as started for a pause, which is also
// the state before it).
func (w *sandboxWait) mayRide() bool {
	return !w.confirmHeld && !slices.ContainsFunc(w.terminal, func(state SandboxState) bool {
		return !irreversibleState(state)
	})
}

// receiveReady takes a value channel has ready, without waiting.
func receiveReady(channel <-chan stateObservation) (event stateObservation, ok, ready bool) {
	select {
	case event, ok = <-channel:
		return event, ok, true
	default:
		return stateObservation{}, false, false
	}
}

// unreadError is the failed read of a sandbox a partial batch answer omitted.
func unreadError(id string) error {
	return newSDKError(CodeServiceUnavailable, 503, "sandbox "+id+" was not read: some endpoints went unread")
}

// noteFinalAnswer records a snapshot of this id answering the final check's
// re-subscribe.
func (o *waitObserver) noteFinalAnswer(event stateObservation) {
	if o.checkMoved() {
		return
	}
	if !o.queuedAt.IsZero() && o.watch.activity.SentAt != nil {
		// The hub signals the send before it publishes the answer, but the
		// step may take the answer first: learn of the send now, so the
		// answer to it counts.
		o.checkResubscribeSent()
	}
	if !o.resubscribedAt.IsZero() && !event.Answered.IsZero() && !event.Answered.Before(o.resubscribedAt) {
		o.finalAnswered = true
	}
}

// answers reports whether event is a snapshot answering a subscribe sent
// since the wait's confirmation began.
// unconfirmedForStep reports whether event cannot decide a confirmHeld wait
// (Start's wait, Restart's steps): a held state, or a snapshot answering a subscribe sent before the
// step's confirmation began. Every path that takes a frame (onEvent, a frame
// queued during a confirming read, the frames drained at the deadline) applies
// it.
func (o *waitObserver) unconfirmedForStep(event stateObservation) bool {
	if !o.w.confirmHeld {
		return false
	}
	if event.Held {
		return true
	}
	return !o.confirmSince.IsZero() && !event.Answered.IsZero() && event.Answered.Before(o.confirmSince)
}

func (o *waitObserver) answers(event stateObservation) bool {
	return !o.confirmSince.IsZero() && !event.Answered.IsZero() && !event.Answered.Before(o.confirmSince)
}

func (o *waitObserver) confirm() {
	o.confirmSince = time.Now()
	if o.watch.activity.Resubscribe != nil {
		o.watch.activity.Resubscribe(0)
	}
}

// decide ends the wait on a state the socket reported (or confirmed): a target
// returns (a macOS start or resume reads once more first), a terminal state
// fails, and any other state keeps waiting.
func (o *waitObserver) decide(ctx context.Context, event stateObservation, target, terminal bool) (bool, error) {
	w := o.w
	o.dropShared(event)
	if !target && !terminal {
		// Another state: a report being confirmed no longer stands, and its
		// re-reads stop for this wait.
		o.dropReport(event)
		w.observeWait(event)
		return false, nil
	}
	reported := w.observeEvent(event, target)
	if !target {
		return true, w.terminalError(reported)
	}
	if !w.needsReadAfterTarget(event.State) {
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
	// A fenced wait judges the read by the wake rule first: one from before
	// the wake, or still pending, polls on; one the server settled ends it.
	decided, ruled, err := w.wakeRead(fresh)
	switch {
	case ruled && decided:
		return true, err
	case ruled:
	case w.target(fresh.State):
		return true, nil
	// Only a state no lag can show decides here. Anything else (a read behind
	// the event, or a later transition) polls for the rest of the budget.
	case slices.Contains(w.terminal, fresh.State) && irreversibleState(fresh.State):
		return true, w.terminalError(fresh)
	}
	w.spacing.observeRead(observedState(fresh), w.wakeQueued(fresh), time.Since(started))
	w.lastRead = started
	return true, w.poll(ctx, o.retry)
}

// batchQuery is what this wait's batched reads hold for: its one target's wire
// status, or nothing for several targets.
func (w *sandboxWait) batchQuery(batchRaw *atomic.Pointer[string], unheld bool) batchQuery {
	query := batchQuery{endpoint: w.sandbox.client.sandboxEndpoint(w.sandbox.id, w.region)}
	if unheld || !w.readsHeld() {
		// The final check's one read, or a fenced wake's: the sandbox as it
		// is now.
		return query
	}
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
	w.observeWait(event)
	return reported
}

// needsReadAfterTarget reports whether a target report of state is followed
// by a read: only when it is started, for the waits of a sandbox coming up
// (Start, Resume, the create and fork waits) that the
// handle knows is macOS when the report arrives. A fork that ends paused or
// stopped, or a destroyed sandbox, has nothing new to fill in.
func (w *sandboxWait) needsReadAfterTarget(state SandboxState) bool {
	return state == SandboxStateStarted && w.readAfterMacOSTarget && w.sandbox.Info().Class == SandboxClassMacOS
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
