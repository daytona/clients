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
// report: frames and held states repeating it decide nothing. While it keeps
// repeating it is read again on a back-off (confirmRereadAfter, then every
// confirmRereadMax, each jittered): the first read may have been answered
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
}

// confirmReport is the confirming reads of one terminal report. A newer report
// replaces the pointer, never the contents: a read still on the wire for an
// older report writes only into its own.
type confirmReport struct {
	key     string
	version float64
	reads   int
	lastAt  time.Time
	// busy is closed when the read on the wire ends.
	busy    chan struct{}
	has     bool
	fresh   stateObservation
	err     error
	refuted bool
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
func (o *waitObserver) confirmTerminal(ctx context.Context, event stateObservation) (bool, error) {
	if o.reportKey != reportKey(event) {
		o.rereadAt = time.Time{}
	}
	o.report, o.reportKey = event, reportKey(event)
	return o.confirmRead(ctx, false)
}

// dropReport ends this wait's part in its report's re-reads: the socket
// reported another state, so the report no longer stands.
func (o *waitObserver) dropReport() {
	o.report, o.reportKey, o.rereadAt = stateObservation{}, "", time.Time{}
}

// confirmStep is what confirmRead does next with the shared report.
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
		if r != nil && r.version > o.report.Version {
			return stepNewer
		}
		s.report = &confirmReport{key: o.reportKey, version: o.report.Version}
		r = s.report
	}
	switch {
	case r.busy != nil:
		return stepAwait
	case r.has && !r.refuted:
		return stepShared
	case r.refuted && (!reread || r.reads > o.rereadFor):
		// A repeat, or another wait already made the re-read this wait was
		// due to make: it waits for the next one.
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
			fresh, err := s.report.fresh, s.report.err
			book.mu.Unlock()
			return o.judge(ctx, fresh, err, false)
		case stepRepeated:
			o.repeatedAt = time.Now()
			o.scheduleReread(s.report)
			book.mu.Unlock()
			return false, nil
		case stepAwait:
			busy := s.report.busy
			book.mu.Unlock()
			if stop := o.awaitRead(ctx, busy); stop {
				return o.reportDecides(ctx)
			}
			continue
		case stepRead:
		}
		return o.read(ctx, book, s.report)
	}
}

// read makes the confirming read of r (entered with the book locked, which it
// releases) and records it in r for the other waits on the id.
func (o *waitObserver) read(ctx context.Context, book *confirmBook, r *confirmReport) (bool, error) {
	busy := make(chan struct{})
	r.busy = busy
	r.reads++
	r.lastAt = time.Now()
	book.mu.Unlock()
	fresh, err := o.w.read(ctx, waitReadOptions{deadline: o.w.deadline})
	decided, outcomeErr := o.judge(ctx, fresh, err, true)
	book.mu.Lock()
	defer book.mu.Unlock()
	r.has, r.fresh, r.err, r.busy, r.refuted = true, fresh, err, nil, !decided
	if !decided {
		o.scheduleReread(r)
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

// scheduleReread arms this wait's next re-read of a refuted report, on the
// back-off from the report's latest read (entered with the book locked).
func (o *waitObserver) scheduleReread(r *confirmReport) {
	jitter := func(d time.Duration) time.Duration { return d }
	if o.watch.activity.Jitter != nil {
		jitter = o.watch.activity.Jitter
	}
	o.rereadFor = r.reads
	o.rereadAt = r.lastAt.Add(jitter(confirmRereadDelay(r.reads)))
}

// reportDecides ends the wait on the report itself: no budget for the read,
// or the read could not be had.
func (o *waitObserver) reportDecides(ctx context.Context) (bool, error) {
	// A closed client or the caller's cancellation still wins; a spent budget
	// does not: the report itself is the outcome (Python and TypeScript raise
	// it too).
	if err := o.w.sandbox.client.ensureOpen(); err != nil {
		return true, err
	}
	if ctx.Err() != nil {
		return true, transportError(ctx, ctx.Err())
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
