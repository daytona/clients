// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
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
// is provisional until the platform commits it: one plain read of the sandbox
// decides. A read that shows a state the wait goes on through refutes the
// report: frames and held states repeating it decide nothing. It is read once
// more about confirmRereadAfter later (the first read may have been answered
// before the platform committed it), and after that only the final check
// reads. The reads of one report are shared by every wait on the sandbox in
// one client.
const (
	confirmRereadAfter = 2 * time.Second
	confirmMaxReads    = 2
)

type confirmBook struct {
	mu  sync.Mutex
	ids map[string]*confirmEntry
}

// confirmEntry is the confirming reads of one sandbox's latest terminal report.
type confirmEntry struct {
	waits   int
	key     string
	reads   int
	firstAt time.Time
	// busy is closed when the read on the wire ends.
	busy    chan struct{}
	has     bool
	fresh   stateObservation
	err     error
	refuted bool
}

func (c *Client) confirmations() *confirmBook {
	c.confirmOnce.Do(func() { c.confirmBook = &confirmBook{ids: make(map[string]*confirmEntry)} })
	return c.confirmBook
}

// acquire registers a wait on id; release ends it, and the last one drops the
// id's reports.
func (b *confirmBook) acquire(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.ids[id]
	if e == nil {
		e = &confirmEntry{}
		b.ids[id] = e
	}
	e.waits++
}

func (b *confirmBook) release(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.ids[id]; e != nil {
		if e.waits--; e.waits <= 0 {
			delete(b.ids, id)
		}
	}
}

func reportKey(event stateObservation) string {
	return event.RawState + "@" + strconv.FormatFloat(event.Version, 'g', -1, 64)
}

// confirmTerminal confirms a terminal report that is not the wait's target.
func (o *waitObserver) confirmTerminal(ctx context.Context, event stateObservation) (bool, error) {
	o.report, o.reportKey = event, reportKey(event)
	return o.confirmRead(ctx, false)
}

// confirmStep is what confirmRead does next with the shared entry.
type confirmStep int

const (
	// stepReport: the wait ends on the report itself.
	stepReport confirmStep = iota
	// stepShared: another wait's read decides this one.
	stepShared
	// stepRepeated: a report a read refuted, repeated; it decides nothing.
	stepRepeated
	// stepAwait: another wait's read of the report is on the wire.
	stepAwait
	// stepRead: this wait makes the read.
	stepRead
)

// next picks the step for the current report (entered with the book locked;
// e is nil when the id has no entry).
func (o *waitObserver) next(e *confirmEntry, reread bool) confirmStep {
	switch {
	case e == nil:
		return stepReport
	case e.refuted && reread && e.reads >= confirmMaxReads && e.has:
		// Another wait made the re-read: it decides for this one too.
		return stepShared
	case e.refuted && (!reread || e.reads >= confirmMaxReads):
		return stepRepeated
	case e.busy != nil:
		return stepAwait
	case e.has && !e.refuted:
		return stepShared
	case waitRemaining(o.w.deadline) == 0:
		return stepReport
	}
	return stepRead
}

// confirmRead reads (or shares the read of) the current report: the first
// read, or with reread the second, about confirmRereadAfter after the first.
func (o *waitObserver) confirmRead(ctx context.Context, reread bool) (bool, error) {
	w := o.w
	book := w.sandbox.client.confirmations()
	for {
		book.mu.Lock()
		e := book.ids[w.sandbox.id]
		if e != nil && e.key != o.reportKey {
			*e = confirmEntry{waits: e.waits, key: o.reportKey}
		}
		switch o.next(e, reread) {
		case stepReport:
			book.mu.Unlock()
			return o.reportDecides(ctx)
		case stepShared:
			fresh, err := e.fresh, e.err
			book.mu.Unlock()
			return o.judge(ctx, fresh, err, false)
		case stepRepeated:
			o.repeatedAt = time.Now()
			o.scheduleReread(e)
			book.mu.Unlock()
			return false, nil
		case stepAwait:
			busy := e.busy
			book.mu.Unlock()
			if stop := o.awaitRead(ctx, busy); stop {
				return o.reportDecides(ctx)
			}
			continue
		case stepRead:
		}
		return o.read(ctx, book, e)
	}
}

// read makes the confirming read of e's report (entered with the book locked,
// which it releases) and records it for the other waits on the id.
func (o *waitObserver) read(ctx context.Context, book *confirmBook, e *confirmEntry) (bool, error) {
	busy := make(chan struct{})
	e.busy, e.refuted = busy, false
	if e.reads++; e.reads == 1 {
		e.firstAt = time.Now()
	}
	book.mu.Unlock()
	fresh, err := o.w.read(ctx, waitReadOptions{deadline: o.w.deadline})
	decided, outcomeErr := o.judge(ctx, fresh, err, true)
	book.mu.Lock()
	defer book.mu.Unlock()
	e.has, e.fresh, e.err, e.busy = true, fresh, err, nil
	if !decided && e.key == o.reportKey {
		e.refuted = true
		o.scheduleReread(e)
	}
	close(busy)
	return decided, outcomeErr
}

// awaitRead waits for another wait's read of the same report; true when the
// wait must decide without it (its budget, its context or the client ended).
func (o *waitObserver) awaitRead(ctx context.Context, busy <-chan struct{}) bool {
	var expired <-chan time.Time
	if !o.w.deadline.IsZero() {
		t := time.NewTimer(waitRemaining(o.w.deadline))
		defer t.Stop()
		expired = t.C
	}
	select {
	case <-busy:
		return false
	case <-ctx.Done():
	case <-o.w.sandbox.client.ctx.Done():
	case <-expired:
	}
	return true
}

// scheduleReread arms the one re-read of a refuted report (entered with the
// book locked).
func (o *waitObserver) scheduleReread(e *confirmEntry) {
	if e.reads >= confirmMaxReads || !o.rereadAt.IsZero() {
		return
	}
	jitter := func(d time.Duration) time.Duration { return d }
	if o.watch.activity.Jitter != nil {
		jitter = o.watch.activity.Jitter
	}
	o.rereadAt = e.firstAt.Add(jitter(confirmRereadAfter))
}

// reportDecides ends the wait on the report itself: no budget for the read,
// or the read could not be had.
func (o *waitObserver) reportDecides(ctx context.Context) (bool, error) {
	if err := o.w.check(ctx); err != nil {
		return true, err
	}
	return true, o.w.terminalError(o.w.observeEvent(o.report, false))
}

// judge decides the wait by a confirming read (own: this wait made it, and
// its handle already took it): a target returns, a terminal state no lag can
// show (or the reported state itself, shown again) fails with the read's
// state and reason, and any other state keeps the wait on the socket. A failed
// read decides with the report itself, except refused credentials, a closed
// client and a missing sandbox (which confirms a destroyed report).
func (o *waitObserver) judge(ctx context.Context, fresh stateObservation, err error, own bool) (bool, error) {
	w := o.w
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound) && o.report.State == SandboxStateDestroyed:
		case errors.Is(err, ErrNotFound) && w.missingIsDestroyed:
			w.sandbox.observeGone()
			return true, nil
		case ctx.Err() != nil, errors.Is(err, ErrClientClosed), errors.Is(err, ErrAuthentication),
			errors.Is(err, ErrForbidden), errors.Is(err, ErrNotFound):
			return true, err
		}
		return true, w.terminalError(w.observeEvent(o.report, false))
	}
	target := w.target(fresh.State)
	lagFree := irreversibleState(fresh.State) || fresh.State == o.report.State
	terminal := slices.Contains(w.terminal, fresh.State) && lagFree
	if !own && (target || terminal) {
		w.sandbox.observeWait(fresh)
	}
	switch {
	case target:
		return true, nil
	case terminal:
		return true, w.terminalError(fresh)
	}
	return false, nil
}
