// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Confirming reads (contract client_rules.confirm). A terminal state the
// events socket reports that is not a wait's target, destroyed included,
// whether a frame brought it or the source held it when the wait registered,
// is provisional until the platform commits it: one confirming read of the
// sandbox decides (batched with the others that fall due within the
// collection window, a plain read when alone). A read that shows a state the wait goes on through refutes the
// report: frames and held states repeating it decide nothing. While it keeps
// repeating it is read again on a back-off (confirmRereadAfter, then every
// confirmRereadMax, each lengthened by 0-20%, never shortened): the first read may have been answered
// before the platform committed the report, and a commit of a status the
// socket already shows sends no new frame. The reads of one report are shared
// by every wait on the sandbox (by identity, whatever the spelling) in one
// client.
var (
	confirmRereadAfter = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}
	confirmRereadMax   = 30 * time.Second
)

// confirmRereadDelay is the pause before the next read of a report read
// reads times.
func confirmRereadDelay(reads int) time.Duration {
	if reads >= 1 && reads <= len(confirmRereadAfter) {
		return confirmRereadAfter[reads-1]
	}
	return confirmRereadMax
}

type confirmBook struct {
	mu  sync.Mutex
	ids map[string]*confirmSandbox
}

// confirmSandbox is one sandbox's waits and its latest terminal report.
type confirmSandbox struct {
	waits  int
	report *confirmReport
	// dropped is the version of the newest applied state that dropped a
	// report (dropShared; hasDropped once one did): a terminal frame older
	// than it, still queued for another wait, is no new report.
	dropped    float64
	hasDropped bool
	// applied is the version of the newest state any wait on the sandbox
	// applied (dropShared; hasApplied once one did), with or without a report
	// to drop: a terminal frame older than it, still queued for another wait,
	// is no new report, as in Python and TypeScript, whose hubs apply frames
	// in arrival order and drop a report a newer state supersedes.
	applied    float64
	hasApplied bool
}

// confirmReport is the confirming reads of one terminal report. A newer report
// replaces the pointer, never the contents: a read still on the wire for an
// older report writes only into its own. The latest read's result (the state
// it showed, or its error) belongs to the report and is shared; each wait
// judges it against its own targets, and the re-reads go on while a wait
// still finds the report refuted.
type confirmReport struct {
	key     string
	version float64
	reads   int
	// lastAt is when the latest read's answer arrived (confirmFetch.answeredAt,
	// one instant for every report its request read): the re-read back-off
	// runs from it,
	// lengthened by factor (0-20%, never shortened), drawn by the window that
	// read it.
	lastAt time.Time
	factor float64
	// fetch is the read on the wire, nil when none is; every wait on the
	// report waits for it as one of its members.
	fetch *confirmFetch
	has   bool
	fresh stateObservation
	err   error
	// refuted: a read of the report refuted it for some wait; a frame that
	// repeats it decides nothing for any wait, a target of another wait
	// included (as in Python and TypeScript).
	refuted bool
	// read is the fetch that answered the latest read: a wait that joins
	// after it takes its sandbox into its own handle (every field the read
	// carried), as the members did.
	read *confirmFetch
}

func (c *Client) confirmations() *confirmBook {
	c.confirmOnce.Do(func() { c.confirmBook = &confirmBook{ids: make(map[string]*confirmSandbox)} })
	return c.confirmBook
}

// acquire registers a wait on id; release ends it, and the last one drops the
// id's reports.
func (b *confirmBook) acquire(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := sandboxIdentity(id)
	s := b.ids[key]
	if s == nil {
		s = &confirmSandbox{}
		b.ids[key] = s
	}
	s.waits++
}

func (b *confirmBook) release(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := sandboxIdentity(id)
	if s := b.ids[key]; s != nil {
		if s.waits--; s.waits <= 0 {
			delete(b.ids, key)
		}
	}
}

func reportKey(event stateObservation) string {
	return event.RawState + "@" + strconv.FormatFloat(event.Version, 'g', -1, 64)
}

// confirmTerminal confirms a terminal report that is not the wait's target.
// An older report than the one this wait (or the sandbox) is confirming
// changes nothing: it never stops a newer report's re-reads.
func (o *waitObserver) confirmTerminal(ctx context.Context, event stateObservation) (bool, error) {
	if o.newerThan(event) {
		return false, nil
	}
	if o.reportKey != reportKey(event) {
		o.rereadAt, o.judged, o.judgedReads = time.Time{}, nil, 0
	}
	if !event.Held && !o.repeatsRefuted(event) {
		// The handle takes the report before its read, as Python and
		// TypeScript do: a read refused (401, 403, a closed client) or a 404
		// still leaves it showing what the stream reported. A repeat of a
		// report a read refuted leaves it as that read showed it.
		o.w.observeWait(event)
	}
	o.report, o.reportKey = event, reportKey(event)
	return o.confirmRead(ctx, false)
}

// repeatsRefuted reports whether event repeats the sandbox's report that a
// read refuted: it decides nothing, for a wait whose target it is too.
func (o *waitObserver) repeatsRefuted(event stateObservation) bool {
	book := o.w.sandbox.client.confirmations()
	book.mu.Lock()
	defer book.mu.Unlock()
	s := book.ids[sandboxIdentity(o.w.sandbox.id)]
	return s != nil && s.report != nil && s.report.refuted && s.report.key == reportKey(event)
}

// newerThan reports whether this wait, or the sandbox's latest report, is
// confirming a report newer than event, or a newer applied state dropped the
// sandbox's report (each wait takes its frames in its own time, so one still
// queued for it may predate that state).
func (o *waitObserver) newerThan(event stateObservation) bool {
	if o.reportKey != "" && o.report.Version > event.Version {
		return true
	}
	book := o.w.sandbox.client.confirmations()
	book.mu.Lock()
	defer book.mu.Unlock()
	return book.ids[sandboxIdentity(o.w.sandbox.id)].newerThan(event.Version)
}

// newerThan reports whether the sandbox's latest report is newer than
// version, or a newer applied state dropped its report (entered with the book
// locked; a nil sandbox has none).
func (s *confirmSandbox) newerThan(version float64) bool {
	if s == nil {
		return false
	}
	return (s.report != nil && s.report.version > version) || (s.hasDropped && s.dropped > version) ||
		(s.hasApplied && s.applied > version)
}

// dropReport ends this wait's part in its report's re-reads: the socket
// reported another state at least as new, so the report no longer stands.
func (o *waitObserver) dropReport(event stateObservation) {
	if o.reportKey == "" || event.Version < o.report.Version {
		return
	}
	o.report, o.reportKey, o.rereadAt = stateObservation{}, "", time.Time{}
	o.judged, o.judgedReads = nil, 0
}

// dropShared drops the sandbox's shared report when a state applied under any
// spelling of the sandbox supersedes it (another status, at least as new), as
// Python and TypeScript drop their confirmation by identity whoever receives
// the frame: the same status reported again is a new report, read again, and
// a read still on the wire for the dropped one decides nothing (its waits go
// on, reportSuperseded). A held replay is no newly applied state.
func (o *waitObserver) dropShared(event stateObservation) {
	if event.Held || event.NotFound {
		return
	}
	book := o.w.sandbox.client.confirmations()
	book.mu.Lock()
	defer book.mu.Unlock()
	s := book.ids[sandboxIdentity(o.w.sandbox.id)]
	if s == nil {
		return
	}
	if !s.hasApplied || event.Version > s.applied {
		s.applied, s.hasApplied = event.Version, true
	}
	if s.report != nil && s.report.key != reportKey(event) && event.Version >= s.report.version {
		s.report = nil
		if !s.hasDropped || event.Version > s.dropped {
			s.dropped, s.hasDropped = event.Version, true
		}
	}
}

// reportSuperseded reports whether the sandbox's shared report is no longer r
// (or, with r nil, this wait's report no longer stands): a state applied
// under another spelling dropped it, or a newer report replaced it.
func (o *waitObserver) reportSuperseded(r *confirmReport) bool {
	book := o.w.sandbox.client.confirmations()
	book.mu.Lock()
	defer book.mu.Unlock()
	s := book.ids[sandboxIdentity(o.w.sandbox.id)]
	if r != nil {
		return s == nil || s.report != r
	}
	if s == nil {
		return false
	}
	if s.report == nil {
		return s.hasDropped && s.dropped >= o.report.Version
	}
	return s.report.key != o.reportKey && s.report.version >= o.report.Version
}

// confirmStep is what confirmRead does next with the shared report.
type confirmStep int

const (
	// stepReport: the wait ends on the report itself.
	stepReport confirmStep = iota
	// stepShared: a read this wait has not judged yet (another wait's, or
	// one before this wait joined): the wait judges it against its targets.
	stepShared
	// stepRepeated: a report the latest read refuted for this wait,
	// repeated; it decides nothing.
	stepRepeated
	// stepAwait: another wait's read of the report is on the wire.
	stepAwait
	// stepRead: this wait makes the read.
	stepRead
	// stepNewer: the sandbox's latest report is newer than this wait's,
	// whose frame will reach it; nothing to do yet.
	stepNewer
)

// next picks the step for the current report (entered with the book locked).
func (o *waitObserver) next(s *confirmSandbox, reread bool) confirmStep {
	if s == nil {
		return stepReport
	}
	r := s.report
	if r == nil || r.key != o.reportKey {
		// A newer state another wait applied since this wait's report
		// arrived (confirmTerminal checked before taking the lock) dropped
		// or replaced the report: it is not read again.
		if s.newerThan(o.report.Version) {
			return stepNewer
		}
		s.report = &confirmReport{key: o.reportKey, version: o.report.Version}
		r = s.report
	}
	switch {
	case r.fetch != nil:
		return stepAwait
	case r.has && (o.judged != r || o.judgedReads != r.reads):
		// A read this wait has not judged: another wait's read stands for
		// its own (re-)read.
		return stepShared
	case r.has && !reread:
		// Refuted for this wait by the latest read, and repeated.
		return stepRepeated
	case waitRemaining(o.w.deadline) == 0:
		if r.has {
			// Refuted, and the budget is spent: the wait's own timeout ends it.
			return stepRepeated
		}
		return stepReport
	}
	return stepRead
}

// confirmRead reads (or shares the read of) the current report: the first
// read, or with reread the next re-read of a refuted report.
func (o *waitObserver) confirmRead(ctx context.Context, reread bool) (bool, error) {
	w := o.w
	book := w.sandbox.client.confirmations()
	for {
		book.mu.Lock()
		s := book.ids[sandboxIdentity(w.sandbox.id)]
		step := o.next(s, reread)
		switch step {
		case stepNewer:
			book.mu.Unlock()
			return false, nil
		case stepReport:
			book.mu.Unlock()
			return o.reportDecides(ctx)
		case stepShared:
			r := s.report
			if o.readsItself(r) {
				o.plainRead = w.startConfirm(true)
				fetch := o.plainRead
				book.mu.Unlock()
				decided, again, err := o.await(ctx, book, r, fetch)
				if again {
					continue
				}
				return decided, err
			}
			fresh, err, read := r.fresh, r.err, r.read
			judgedBefore, readAt := o.judged == r && o.judgedReads == r.reads, r.lastAt
			book.mu.Unlock()
			return o.takeShared(ctx, book, r, sharedRead{fresh, err, read, readAt}, judgedBefore)
		case stepRepeated:
			o.repeatedAt = time.Now()
			o.scheduleReread(s.report)
			book.mu.Unlock()
			return false, nil
		case stepAwait:
			r, fetch := s.report, s.report.fetch
			w.sandbox.client.confirmBatches().join(fetch, w.deadline)
			book.mu.Unlock()
			decided, again, err := o.await(ctx, book, r, fetch)
			if again {
				continue
			}
			return decided, err
		case stepRead:
		}
		r := s.report
		// The read is the client's, not this wait's: it outlives the wait
		// while another member waits for it.
		r.fetch = w.startConfirm(false)
		r.reads++
		fetch := r.fetch
		book.mu.Unlock()
		decided, again, err := o.await(ctx, book, r, fetch)
		if again {
			continue
		}
		return decided, err
	}
}

// readsItself reports whether a fenced wait with budget left makes its own
// plain read instead of taking r's stored read: a batch-wait request's
// outcome that cannot decide its wake (unservedWake). A failed plain read
// stands for it.
func (o *waitObserver) readsItself(r *confirmReport) bool {
	return o.unservedWake(r.read) && waitRemaining(o.w.deadline) != 0
}

// unservedWake reports whether read, a stored confirming read, cannot decide
// this wait's fenced wake: a batch-wait item without start_pending or at
// version 0, the request's failure, or an answer that omits the id
// (confirmFetch.servesWake).
func (o *waitObserver) unservedWake(read *confirmFetch) bool {
	return o.w.wake != nil && read != nil && read.batched && !read.servesWake()
}

// sharedRead is a stored confirming read of a report: what it showed (or
// its error), the fetch that made it, and when it ended.
type sharedRead struct {
	fresh stateObservation
	err   error
	read  *confirmFetch
	at    time.Time
}

// takeShared judges a stored read of r this wait has not judged yet (another
// wait's, or one made before it joined).
func (o *waitObserver) takeShared(
	ctx context.Context, book *confirmBook, r *confirmReport, shared sharedRead, judgedBefore bool,
) (bool, error) {
	w := o.w
	spent := waitRemaining(w.deadline) == 0
	if o.unservedWake(shared.read) {
		return o.unservedAtDeadline(ctx, r)
	}
	if spent && !judgedBefore && shared.at.After(w.deadline) {
		// A read that ended after this wait's deadline: the report was still
		// unconfirmed for it when its budget ran out, so it ends with the
		// reported state (as when the budget runs out while a read is on the
		// wire). A closed client or the caller's own deadline or cancellation
		// still wins (reportDecides).
		return o.reportDecides(ctx)
	}
	if spent && judgedBefore {
		// A re-read of a report this wait already refuted, reached past its
		// budget: the deadline decides, taking first the frames the watch
		// delivered before it (atDeadline), else the wait times out.
		if stopped := w.ended(ctx); stopped != nil {
			return true, stopped
		}
		return o.atDeadline(ctx)
	}
	if stopped := w.ended(ctx); stopped != nil {
		return true, stopped
	}
	if spent && w.contextDeadline {
		// The caller's own deadline passed: it wins, as cancellation.
		return true, w.expiredAt(ctx, w.deadline)
	}
	// A read that ended before this wait's deadline is judged as Python and
	// TypeScript judge a stored read when a wait registers, even if this wait
	// reaches it late: a target succeeds, a terminal state no lag can show
	// raises with the read's state, and a refuting read leaves the wait to
	// its own timeout.
	fresh, err, own := shared.fresh, shared.err, false
	if shared.read != nil && err == nil {
		// The handle takes the shared read as its members' did.
		fresh, err = w.takeConfirmRead(shared.read)
		own = true
	}
	decided, outcomeErr := o.judge(ctx, fresh, err, own)
	if !decided {
		book.mu.Lock()
		o.refutedBy(r)
		book.mu.Unlock()
		if spent {
			// The budget is spent: the deadline decides, taking first the
			// frames the watch delivered before it (atDeadline).
			return o.atDeadline(ctx)
		}
	}
	return decided, outcomeErr
}

// unservedAtDeadline ends a fenced wait whose stored read of r cannot decide
// its wake, reached with no budget for its own (readsItself): no read was
// had for it, so the deadline decides as with the read on the wire. A report
// this wait already refuted leaves it to time out; else the report decides.
func (o *waitObserver) unservedAtDeadline(ctx context.Context, r *confirmReport) (bool, error) {
	if stopped := o.w.ended(ctx); stopped != nil {
		return true, stopped
	}
	if o.judged == r {
		return o.atDeadline(ctx)
	}
	return o.reportDecides(ctx)
}

// await waits, as one of its members, for the read on the wire for r. The
// first member to take its outcome records it in r for the waits that join
// later; each member judges it against its own targets. again: no read was
// had for this wait (the request ended on its own bound, or every other
// member left it), and the wait goes on to the next step.
func (o *waitObserver) await(
	ctx context.Context, book *confirmBook, r *confirmReport, fetch *confirmFetch,
) (decided, again bool, err error) {
	onFrame := func(event stateObservation, ok bool) (bool, error) { return o.frameDuringRead(ctx, event, ok) }
	fresh, answer, last, readErr := o.w.awaitConfirm(ctx, fetch, o.watch.events, onFrame)
	book.mu.Lock()
	switch answer {
	case answerFrame:
		if last && !o.w.sandbox.client.confirmBatches().taken(fetch) {
			o.unread(r, fetch)
		}
		book.mu.Unlock()
		return true, false, readErr
	case answerUnserved:
		// The read cannot decide this wait's fenced wake: it is stored for
		// the other members, and this wait goes on to read the sandbox
		// itself (readsItself), or, with no budget left, to the deadline
		// (takeShared).
		o.store(r, fetch, fresh, readErr)
		book.mu.Unlock()
		return false, true, nil
	case answerEnded:
		if last && !o.w.sandbox.client.confirmBatches().taken(fetch) {
			// No member is left: the read is not had, and a wait on the report
			// that comes later reads it again.
			o.unread(r, fetch)
		}
		book.mu.Unlock()
		decided, err = o.reportDecides(ctx)
		return decided, false, err
	case answerCut:
		o.unread(r, fetch)
		book.mu.Unlock()
		// No read was had for this wait. The frames delivered meanwhile come
		// before another read, as for an answer: a newer target decides, and
		// a newer state (or one applied under another spelling) means the
		// report no longer stands, so it is not read again.
		if handled, won, queuedErr := o.queuedFirst(ctx); handled {
			return won, false, queuedErr
		}
		if o.reportSuperseded(r) {
			return false, false, nil
		}
		return false, true, nil
	case answerRead:
	}
	o.store(r, fetch, fresh, readErr)
	book.mu.Unlock()
	if o.reportSuperseded(r) {
		// A state applied meanwhile, under another spelling of the sandbox,
		// dropped the report: the read decides nothing (Python and TypeScript
		// cancel it), and the wait goes on.
		return false, false, nil
	}
	decided, err = o.judge(ctx, fresh, readErr, true)
	if !decided {
		book.mu.Lock()
		o.refutedBy(r)
		book.mu.Unlock()
	}
	return decided, false, err
}

// store records a finished read of r (entered with the book locked): the
// report's read on the wire, or this wait's own plain read (plainRead).
func (o *waitObserver) store(r *confirmReport, fetch *confirmFetch, fresh stateObservation, readErr error) {
	if r.fetch == fetch || o.plainRead == fetch {
		// The back-off runs from when the request's answer arrived: a slow
		// read does not bring the next one forward, and every report one
		// request read falls due at the same instant, whenever its waits take
		// the result. A fenced wait's own plain read (plainRead) is recorded
		// too, so its re-reads keep the back-off; it counts as a read of the
		// report, so the waits that judged the previous one take its answer
		// instead of reading again.
		r.has, r.fresh, r.err, r.factor = true, fresh, readErr, fetch.factor
		r.lastAt = cmp.Or(fetch.answeredAt, time.Now())
		r.read = fetch
		if r.fetch == fetch {
			r.fetch = nil
		} else {
			r.reads++
		}
	}
	o.plainRead = nil
}

// unread takes back a read that was not had (entered with the book locked).
func (o *waitObserver) unread(r *confirmReport, fetch *confirmFetch) {
	if o.plainRead == fetch {
		o.plainRead = nil
		return
	}
	if r.fetch != fetch {
		return
	}
	r.reads--
	r.fetch = nil
}

// queuedTargetWins takes the frames the watch queued while this wait was busy
// with a confirming read, every one the hub has handed to the watch so far
// (drainDelivered: some may still be on their way from the watch's backlog
// into its channel): decided when one reports a target newer than the
// report, or correcting it at its own version (or, for a wait for destroyed,
// the sandbox's NOT_FOUND), which wins over the read, as Python and
// TypeScript settle a target at once while a report is being confirmed. The
// target is decided as any target frame is (decide): the handle takes it,
// and a macOS start or resume reads once more after it. The other frames are
// kept, in order, for the next steps (o.queued); those queued before this
// call are not judged again.
func (o *waitObserver) queuedTargetWins(ctx context.Context) (bool, error) {
	earlier := len(o.queued)
	pending := o.drainDelivered(ctx)
	o.queued = pending[:earlier:earlier]
	return o.targetWins(ctx, pending[earlier:])
}

// frameDuringRead takes a frame the watch delivered while this wait awaits a
// confirming read (ok false: the watch ended, which the next step handles):
// decided when it wins over the read (targetWins), else it is kept, in
// order, for the steps after the read.
func (o *waitObserver) frameDuringRead(ctx context.Context, event stateObservation, ok bool) (bool, error) {
	o.watch.took(ok)
	if !ok {
		o.watch.events, o.watchEnded = nil, true
		return false, nil
	}
	return o.targetWins(ctx, []stateObservation{event})
}

// targetWins judges frames taken off the watch during a confirming read, in
// order, as queuedTargetWins describes: decided by the first that wins over
// the read; the others are appended to o.queued.
func (o *waitObserver) targetWins(ctx context.Context, events []stateObservation) (bool, error) {
	for _, event := range events {
		if event.NotFound && o.w.missingIsDestroyed {
			// The sandbox is gone: a wait for destroyed has its target.
			o.w.sandbox.observeGone()
			return true, nil
		}
		// A newer version, or a correction of the report at its own
		// version (another status).
		newer := event.Version > o.report.Version ||
			(event.Version == o.report.Version && event.RawState != o.report.RawState)
		if !event.NotFound && newer && o.w.wakeTarget(event) && !o.unconfirmedForStep(event) {
			return o.decide(ctx, event, true, slices.Contains(o.w.terminal, event.State))
		}
		o.queued = append(o.queued, event)
	}
	return false, nil
}

// refutedBy records that r's latest read refuted the report for this wait,
// and arms its next re-read (entered with the book locked).
func (o *waitObserver) refutedBy(r *confirmReport) {
	// Only a read that showed a state refutes the report; a failed one, which
	// decided nothing for this wait, does not.
	if r.err == nil {
		r.refuted = true
	}
	o.judged, o.judgedReads = r, r.reads
	o.scheduleReread(r)
}

// scheduleReread arms this wait's next re-read of a refuted report, on the
// back-off from when the report's latest read was answered (entered with the
// book locked).
func (o *waitObserver) scheduleReread(r *confirmReport) {
	factor := r.factor
	if factor == 0 {
		factor = 1
	}
	o.rereadAt = r.lastAt.Add(time.Duration(float64(confirmRereadDelay(r.reads)) * factor))
}

// reportDecides ends the wait on the report itself: no budget for the read,
// or the read could not be had.
func (o *waitObserver) reportDecides(ctx context.Context) (bool, error) {
	// A closed client, the caller's cancellation and the caller's own context
	// deadline still win; a spent SDK budget does not: the report itself is
	// the outcome (Python and TypeScript raise it too).
	if err := o.w.sandbox.client.ensureOpen(); err != nil {
		return true, err
	}
	if ctx.Err() != nil {
		return true, transportError(ctx, ctx.Err())
	}
	if o.w.contextDeadline && waitRemaining(o.w.deadline) == 0 {
		// The caller's own deadline passed (its timer can fire before the
		// context reports it): the caller's deadline wins, as cancellation.
		return true, o.w.expiredAt(ctx, o.w.deadline)
	}
	if decided, err := o.queuedTargetWins(ctx); decided {
		return true, err
	}
	if o.queuedSupersedes() || o.w.wakeTarget(o.report) || o.reportSuperseded(nil) {
		// A newer state arrived meanwhile: the report no longer stands (as
		// Python and TypeScript drop a confirmation when a frame with another
		// status or a higher version is applied); or the report is this
		// wait's own target (a repeat of a report a read refuted), which a
		// failed read decides nothing for (judge ends a wait on a missing
		// sandbox itself, except after a reported destroyed; the report
		// raises only for the waits it is a terminal state of, as in Python
		// and TypeScript); or a state applied under another spelling of the
		// sandbox dropped the shared report. The wait goes on; with the budget
		// spent, the deadline decides, taking those frames first (atDeadline).
		if waitRemaining(o.w.deadline) == 0 {
			return o.atDeadline(ctx)
		}
		return false, nil
	}
	return true, o.w.reportError(o.w.observeEvent(o.report, false))
}

// queuedSupersedes reports whether a frame the watch delivered while this
// wait was busy with a confirming read reports a newer state than the report
// (a higher version, or a correction of it at its own version, or the
// sandbox gone). Call it after queuedTargetWins, which takes the frames off
// the watch into o.queued.
func (o *waitObserver) queuedSupersedes() bool {
	for _, event := range o.queued {
		if event.NotFound || event.Version > o.report.Version ||
			(event.Version == o.report.Version && event.RawState != o.report.RawState) {
			return true
		}
	}
	return false
}

// judge decides the wait by a confirming read (own: this wait made it, and
// its handle already took it): a target returns, a terminal state no lag can
// show (or the reported state itself, shown again) fails with the read's
// state and reason, and any other state keeps the wait on the socket. A failed
// read decides with the report itself, except refused credentials, a closed
// client, the caller's cancellation, a response that breaks the contract (the
// SDK's own 400) and a missing sandbox (which confirms a destroyed report),
// each returned as itself.
func (o *waitObserver) judge(ctx context.Context, fresh stateObservation, err error, own bool) (bool, error) {
	w := o.w
	if err != nil {
		return o.judgeFailed(ctx, err)
	}
	target := w.target(fresh.State)
	lagFree := irreversibleState(fresh.State) || fresh.State == o.report.State
	terminal := slices.Contains(w.terminal, fresh.State) && lagFree
	fresh = o.withReportWake(fresh, own)
	if !own {
		// Another wait's read: the handle takes it too, whatever it decides.
		w.observeWait(fresh)
	}
	switch w.wakeVerdict(fresh) {
	case wakeStale, wakePending:
		target, terminal = false, false
	case wakeSettled:
		if handled, decided, queuedErr := o.queuedFirst(ctx); handled {
			return decided, queuedErr
		}
		return true, w.wakeError(fresh)
	case wakeOpen:
	}
	if !target && !terminal {
		return false, nil
	}
	if handled, decided, queuedErr := o.queuedFirst(ctx); handled {
		return decided, queuedErr
	}
	if target {
		// A confirming read that shows a target decides as any target does: a
		// macOS sandbox coming up started reads once more after a batch item,
		// which carries neither the boot mode nor the reservation, but not
		// after a plain GET, which carries both (Python's full_read,
		// TypeScript's fullRead).
		if !fresh.fullRead && w.needsReadAfterTarget(fresh.State) {
			o.stopReading()
			return o.readAfterTarget(ctx)
		}
		return true, nil
	}
	return true, w.terminalError(fresh)
}

// withReportWake is a confirming read of a fenced wake with the report's wake
// fields it confirms (withReportWake). The handle takes them from this wait's
// own read, so Info agrees with the outcome; another wait's read is taken
// whole afterwards.
func (o *waitObserver) withReportWake(fresh stateObservation, own bool) stateObservation {
	w := o.w
	if w.wake == nil {
		return fresh
	}
	merged := withReportWake(fresh, o.report)
	if own && merged.Wake != fresh.Wake && w.wakeVerdict(merged) != wakeStale {
		w.sandbox.observeWake(merged)
	}
	return merged
}

// judgeFailed decides the wait by a confirming read that failed (judge).
func (o *waitObserver) judgeFailed(ctx context.Context, err error) (bool, error) {
	switch {
	case errors.Is(err, ErrNotFound) && o.report.State == SandboxStateDestroyed:
	case errors.Is(err, ErrNotFound) && o.w.missingIsDestroyed:
		// A missing sandbox completes a wait for destroyed, unless a frame
		// queued while the read was on the wire superseded the report it
		// confirmed (queuedFirst), as for any other answer.
		if handled, decided, queuedErr := o.queuedFirst(ctx); handled {
			return decided, queuedErr
		}
		o.w.sandbox.observeGone()
		return true, nil
	case ctx.Err() != nil, errors.Is(err, ErrClientClosed):
		return true, err
	case errors.Is(err, ErrAuthentication), errors.Is(err, ErrForbidden), errors.Is(err, ErrNotFound),
		breaksContract(err):
		// A response that breaks the contract is that error, as for any
		// other response, after the frames queued meanwhile (queuedFirst),
		// as for a read that showed a state.
		if handled, decided, queuedErr := o.queuedFirst(ctx); handled {
			return decided, queuedErr
		}
		return true, err
	}
	return o.reportDecides(ctx)
}

// queuedFirst takes the frames queued while a read was on the wire before its
// answer decides: a newer target wins over the read (decided); any other
// newer state means the report it confirmed no longer stands, so its answer
// decides nothing (Python and TypeScript drop the confirmation when that
// frame arrives and ignore the read), and the queued frames decide next.
// handled reports whether either applied; err is the decided target's
// outcome (decide: a macOS start or resume reads once more).
func (o *waitObserver) queuedFirst(ctx context.Context) (handled, decided bool, err error) {
	if won, wonErr := o.queuedTargetWins(ctx); won {
		return true, true, wonErr
	}
	return o.queuedSupersedes(), false, nil
}

// breaksContract reports whether a read failed because its response broke the
// contract (the SDK's own 400), not because the request failed.
func breaksContract(err error) bool {
	var sdkErr *Error
	return errors.As(err, &sdkErr) && sdkErr.StatusCode == 400 && sdkErr.Source == "SDK"
}
