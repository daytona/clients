// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

// confirmWindow is how long a confirming read waits for others that fall due
// for ids of the same endpoint: they go out together (contract
// client_rules.confirm).
const confirmWindow = 20 * time.Millisecond

// confirmFetch is one report's confirming read in a collection window,
// shared by every wait on the report (its members). It runs under the
// client's context, not a wait's: bounded by the latest deadline among its
// members when its request is sent, and cancelled when its last member leaves.
type confirmFetch struct {
	id string
	// path is the sandbox's plain read path.
	path string
	// plain: a fenced wait's own read of the sandbox (readsItself), always
	// a plain GET.
	plain bool
	// deadline is the latest among the members' (zero: one has none), until
	// the window closes; members counts the waits still waiting for the read,
	// and gone is set (under the batcher's lock) when the last one leaves.
	// chunk is the request the read rides once the window closes.
	// deadlines holds each member's deadline (zero: none): the request is
	// bounded, when the window closes, by the latest among the members still
	// waiting for it.
	deadlines []time.Time
	members   int
	gone      bool
	// dropped: the window closed with no member left, so the fetch was not
	// read (done closed with cut).
	dropped bool
	chunk   *confirmChunk
	done    chan struct{}
	// batched: the window put the read in a batch-wait request (set when it
	// closes, under the batcher's lock).
	batched bool
	// full: a plain GET answered (the window held only this read), which
	// refreshes every field; else a batch-wait item.
	full  bool
	item  sandboxObservation
	found bool
	err   error
	// cut: the request ended on its own bound or cancellation, so no read
	// was had (a member that joined after the window closed, with budget
	// left, reads again).
	cut bool
	// answeredAt is when the request's answer (or failure) arrived, the same
	// for every read it answered: the re-read back-off runs from it.
	answeredAt time.Time
	// factor lengthens the back-off of the reports this window read (by
	// 0-20%, never shorter), drawn once per window so reports read together
	// fall due together.
	factor float64
}

// confirmRequest is one chunk of a window and its request context.
type confirmRequest struct {
	ctx     context.Context
	fetches []*confirmFetch
}

// confirmChunk is one batch request of confirming reads: bounded by the
// latest deadline among its waits, and cancelled when its last wait leaves.
type confirmChunk struct {
	cancel context.CancelFunc
	live   int
}

// confirmBatcher collects a client's confirming reads by socket endpoint.
// Reads that fall due within one window go out as one unheld batch-wait
// request (at most batchMaxIDs ids and batchMaxIDBytes encoded id bytes each),
// first reads and back-off re-reads alike; a window holding one id uses the
// plain GET /sandboxes/{id}, which also refreshes every detail field.
type confirmBatcher struct {
	mu      sync.Mutex
	windows map[string][]*confirmFetch
	// window is confirmWindow (tests set it before the first read).
	window time.Duration
	// random draws a window's back-off jitter (tests may set it).
	random func() float64
}

func (c *Client) confirmBatches() *confirmBatcher {
	c.confirmBatchOnce.Do(func() {
		c.confirmBatcher = &confirmBatcher{
			windows: make(map[string][]*confirmFetch), window: confirmWindow, random: rand.Float64,
		}
	})
	return c.confirmBatcher
}

// startConfirm registers a confirming read of the wait's sandbox, with the
// wait as its first member, in its endpoint's collection window. The read is
// the client's, not the wait's: it outlives the wait that started it while
// another member waits for it. plain: a fenced wait's own read (readsItself).
func (w *sandboxWait) startConfirm(plain bool) *confirmFetch {
	client := w.sandbox.client
	batcher := client.confirmBatches()
	fetch := &confirmFetch{
		id: w.sandbox.id, path: w.path, deadlines: []time.Time{w.deadline}, members: 1,
		done: make(chan struct{}), factor: 1, plain: plain,
	}
	endpoint := client.sandboxEndpoint(w.sandbox.id, w.region)
	batcher.mu.Lock()
	window, open := batcher.windows[endpoint]
	batcher.windows[endpoint] = append(window, fetch)
	batcher.mu.Unlock()
	if !open {
		batcher.start(client, endpoint)
	}
	return fetch
}

// start runs an endpoint's collection window on a client worker, so Close
// waits for it and its request. On a closed client the window's reads are
// answered at once with the closed-client error, so their members end.
func (b *confirmBatcher) start(client *Client, endpoint string) {
	client.workerMu.Lock()
	if err := client.ensureOpen(); err != nil {
		client.workerMu.Unlock()
		b.mu.Lock()
		fetches := b.windows[endpoint]
		delete(b.windows, endpoint)
		b.mu.Unlock()
		for _, fetch := range fetches {
			fetch.err = err
			close(fetch.done)
		}
		return
	}
	client.workers.Add(1)
	go func() {
		defer client.workers.Done()
		b.flush(client, endpoint)
	}()
	client.workerMu.Unlock()
}

// join adds a wait to a fetch's members; its deadline extends the request's
// bound while the window is still open. A fetch whose last member left while
// its window is still open is taken up again, so the joiner rides that one
// read; one the window already dropped or whose request was cancelled
// answers the joiner as cut (no read had), and it reads again.
func (b *confirmBatcher) join(fetch *confirmFetch, deadline time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fetch.members++
	if fetch.gone && fetch.chunk == nil && !fetch.dropped {
		fetch.gone = false
	}
	fetch.deadlines = append(fetch.deadlines, deadline)
}

// confirmAnswer is what a member takes from a finished fetch.
type confirmAnswer int

const (
	// answerRead: the read was had (fresh or err is its outcome).
	answerRead confirmAnswer = iota
	// answerEnded: this wait ended first (its caller, its budget, a closed
	// client); err is its own error, and it left the fetch.
	answerEnded
	// answerCut: the request ended on its own bound or cancellation with
	// this wait still waiting: no read was had for it.
	answerCut
	// answerFrame: a frame the watch delivered meanwhile decided the wait
	// (err is its outcome); it left the fetch.
	answerFrame
	// answerUnserved: the read was had, but it cannot decide this wait's
	// fenced wake (servesWake): the wait reads the sandbox itself. err is the
	// read's own failure, for the other members.
	answerUnserved
)

// servesWake reports whether a finished read can decide a fenced wake: a
// plain GET, or a batch-wait item that servesFencedWait (a failed request, or
// an answer that omits the id, says nothing of a plain GET).
func (fetch *confirmFetch) servesWake() bool {
	return fetch.full || (fetch.err == nil && fetch.found && fetch.item.wake.servesFencedWait())
}

// awaitConfirm waits, as one member, for fetch: its outcome taken into this
// wait's handle, or this wait's own end (it then leaves the fetch; last
// reports whether it was the last member). Each frame delivered on frames
// meanwhile goes to onFrame (ok false: the watch ended), and one that decides
// the wait ends it at once (answerFrame).
func (w *sandboxWait) awaitConfirm(
	ctx context.Context, fetch *confirmFetch,
	frames <-chan stateObservation, onFrame func(event stateObservation, ok bool) (bool, error),
) (fresh stateObservation, answer confirmAnswer, last bool, err error) {
	if answer, last, err = w.awaitFetch(ctx, fetch, frames, onFrame); answer != answerRead {
		return stateObservation{}, answer, last, err
	}
	batcher := w.sandbox.client.confirmBatches()
	// A close or a cancellation ready with the result wins over it, and so
	// does a budget spent before the wait took it (the wait was slow to
	// look): the read was not had for it.
	if stopped := w.ended(ctx); stopped != nil {
		return stateObservation{}, answerEnded, batcher.leave(fetch, w.deadline), stopped
	}
	if !w.deadline.IsZero() && waitRemaining(w.deadline) == 0 {
		return stateObservation{}, answerEnded, batcher.leave(fetch, w.deadline), w.expiredAt(ctx, w.deadline)
	}
	if fetch.cut {
		return stateObservation{}, answerCut, false, nil
	}
	switch {
	case fetch.err != nil:
		err = fetch.err
	case !fetch.found:
		err = newSDKError(CodeNotFound, 404, "sandbox "+w.sandbox.id+" was not found")
	}
	if w.wake != nil && !fetch.servesWake() {
		return stateObservation{}, answerUnserved, false, err
	}
	if err != nil {
		return stateObservation{}, answerRead, false, err
	}
	fresh, err = w.takeConfirmRead(fetch)
	return fresh, answerRead, false, err
}

// awaitFetch waits for fetch to finish (answerRead), for a frame onFrame
// says decides the wait (answerFrame), or for this wait's own end
// (answerEnded); on either of the last two the wait leaves the fetch.
func (w *sandboxWait) awaitFetch(
	ctx context.Context, fetch *confirmFetch,
	frames <-chan stateObservation, onFrame func(event stateObservation, ok bool) (bool, error),
) (confirmAnswer, bool, error) {
	client := w.sandbox.client
	batcher := client.confirmBatches()
	var expired <-chan time.Time
	if !w.deadline.IsZero() {
		timer := time.NewTimer(waitRemaining(w.deadline))
		defer timer.Stop()
		expired = timer.C
	}
	for {
		select {
		case event, ok := <-frames:
			if !ok {
				frames = nil
			}
			if decided, err := onFrame(event, ok); decided {
				return answerFrame, batcher.leave(fetch, w.deadline), err
			}
		case <-fetch.done:
			return answerRead, false, nil
		case <-ctx.Done():
			return answerEnded, batcher.leave(fetch, w.deadline), transportError(ctx, ctx.Err())
		case <-client.ctx.Done():
			return answerEnded, batcher.leave(fetch, w.deadline), closedError()
		case <-expired:
			// The budget ran out before the read answered: it was not had. A
			// budget that is the caller's context deadline is the caller's
			// error.
			return answerEnded, batcher.leave(fetch, w.deadline), w.expiredAt(ctx, w.deadline)
		}
	}
}

// takeConfirmRead takes a finished confirming read's sandbox into the wait's
// handle: a plain read's every field, a batch-wait item's as mergeBatchItem
// takes them.
func (w *sandboxWait) takeConfirmRead(fetch *confirmFetch) (stateObservation, error) {
	if fetch.full {
		return w.accept(waitReadResult{detail: fetch.item})
	}
	return w.acceptBatchItem(fetch.item)
}

// taken reports whether a fetch whose last member left was taken up again by
// a joiner (join), so it is still read.
func (b *confirmBatcher) taken(fetch *confirmFetch) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !fetch.gone
}

// leave records that one member stopped waiting for a fetch; true when it
// was the last. A fetch with no member left is not read, and the last fetch
// to leave a request cancels it.
func (b *confirmBatcher) leave(fetch *confirmFetch, deadline time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fetch.gone {
		return false
	}
	// Its deadline no longer bounds the request.
	if index := slices.IndexFunc(fetch.deadlines, deadline.Equal); index >= 0 {
		fetch.deadlines = slices.Delete(fetch.deadlines, index, index+1)
	}
	if fetch.members--; fetch.members > 0 {
		return false
	}
	fetch.gone = true
	if chunk := fetch.chunk; chunk != nil {
		if chunk.live--; chunk.live == 0 {
			chunk.cancel()
		}
	}
	return true
}

func (b *confirmBatcher) flush(client *Client, endpoint string) {
	// A close ends the window early: its requests run under the client's
	// context, so they end at once with the closed-client error.
	timer := time.NewTimer(b.window)
	select {
	case <-timer.C:
	case <-client.ctx.Done():
		timer.Stop()
	}
	b.mu.Lock()
	var fetches []*confirmFetch
	for _, fetch := range b.windows[endpoint] {
		// A wait that left during the window is not read: no read is had, and
		// a wait that joins it later is answered as cut.
		if fetch.gone {
			fetch.dropped, fetch.cut = true, true
			close(fetch.done)
			continue
		}
		fetches = append(fetches, fetch)
	}
	delete(b.windows, endpoint)
	// One jitter factor for every report this window reads.
	// Lengthened only (0-20%), so no step is shorter than stated.
	factor := 1 + 2*batchJitter*b.random()
	for _, fetch := range fetches {
		fetch.factor = factor
	}
	if len(fetches) == 0 {
		b.mu.Unlock()
		return
	}
	// One sandbox can have two reads in a window (a newer report's, while the
	// older one's still has members), under two spellings: each sandbox is
	// read once, as Python and TypeScript group a window's ids by identity.
	solo, batched := splitSolo(groupByIdentity(fetches))
	chunks := chunkGroups(batched)
	requests := make([]confirmRequest, 0, len(chunks))
	for _, chunk := range chunks {
		for _, fetch := range chunk {
			fetch.batched = true
		}
		requests = append(requests, confirmRequest{ctx: b.bind(client, chunk), fetches: chunk})
	}
	soloRequests := make([]confirmRequest, 0, len(solo))
	for _, group := range solo {
		soloRequests = append(soloRequests, confirmRequest{ctx: b.bind(client, group), fetches: group})
	}
	b.mu.Unlock()
	var group sync.WaitGroup
	for _, request := range requests {
		group.Go(func() { readConfirmChunk(request.ctx, client, endpoint, request.fetches) })
	}
	for _, request := range soloRequests {
		group.Go(func() { readConfirmSolo(request.ctx, client, request.fetches) })
	}
	group.Wait()
}

// splitSolo separates the sandboxes read alone with the plain GET from those
// batched. A sandbox with a fenced wait's own read is read alone: the wait
// makes it because a batch-wait answer could not decide its wake. A lone
// sandbox left to batch keeps the plain GET too, which refreshes every field.
func splitSolo(groups [][]*confirmFetch) (solo, batched [][]*confirmFetch) {
	for _, group := range groups {
		if slices.ContainsFunc(group, func(fetch *confirmFetch) bool { return fetch.plain }) {
			solo = append(solo, group)
		} else {
			batched = append(batched, group)
		}
	}
	if len(batched) == 1 {
		solo, batched = append(solo, batched[0]), nil
	}
	return solo, batched
}

// chunkGroups packs the batched sandboxes into batch-wait requests, within
// the request's id count and size limits.
func chunkGroups(batched [][]*confirmFetch) [][]*confirmFetch {
	var chunks [][]*confirmFetch
	var current []*confirmFetch
	bytes, sandboxes := 0, 0
	for _, group := range batched {
		cost := idCost(group[0].id)
		if sandboxes >= batchMaxIDs || (sandboxes > 0 && bytes+cost > batchMaxIDBytes) {
			chunks, current, bytes, sandboxes = append(chunks, current), nil, 0, 0
		}
		current, bytes, sandboxes = append(current, group...), bytes+cost, sandboxes+1
	}
	if len(current) > 0 {
		chunks = append(chunks, current)
	}
	return chunks
}

// bind gives a chunk its request context (entered with b.mu held): bounded by
// the latest deadline among its fetches' members (none when any has none),
// cancelled when its last member leaves or the client closes.
func (b *confirmBatcher) bind(client *Client, fetches []*confirmFetch) context.Context {
	var latest time.Time
	bounded := true
	for _, fetch := range fetches {
		for _, deadline := range fetch.deadlines {
			if deadline.IsZero() {
				bounded = false
			} else if deadline.After(latest) {
				latest = deadline
			}
		}
	}
	ctx, cancel := context.WithCancel(client.ctx)
	if bounded {
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, latest)
		parent := cancel
		cancel = func() { stop(); parent() }
	}
	chunk := &confirmChunk{cancel: cancel, live: len(fetches)}
	for _, fetch := range fetches {
		fetch.chunk = chunk
	}
	return ctx
}

// groupByIdentity groups a window's reads by sandbox identity, in order of
// first appearance.
func groupByIdentity(fetches []*confirmFetch) [][]*confirmFetch {
	var groups [][]*confirmFetch
	index := make(map[string]int, len(fetches))
	for _, fetch := range fetches {
		identity := sandboxIdentity(fetch.id)
		if at, ok := index[identity]; ok {
			groups[at] = append(groups[at], fetch)
			continue
		}
		index[identity] = len(groups)
		groups = append(groups, []*confirmFetch{fetch})
	}
	return groups
}

func readConfirmChunk(ctx context.Context, client *Client, endpoint string, fetches []*confirmFetch) {
	defer fetches[0].chunk.cancel()
	// One spelling per sandbox: the answer reaches every read by identity.
	members := make([]*batchMember, 0, len(fetches))
	ids := make([]string, 0, len(fetches))
	seen := make(map[string]bool, len(fetches))
	for _, fetch := range fetches {
		members = append(members, &batchMember{id: fetch.id})
		if identity := sandboxIdentity(fetch.id); !seen[identity] {
			seen[identity] = true
			ids = append(ids, fetch.id)
		}
	}
	// Its result decides only the waits still waiting for it.
	answer, err := client.batches().read(ctx, batchQuery{endpoint: endpoint}, members, ids, nil)
	answeredAt := time.Now()
	if ctx.Err() != nil && client.ctx.Err() == nil {
		// The request's own bound or cancellation: no read was had.
		for _, fetch := range fetches {
			fetch.cut = true
			close(fetch.done)
		}
		return
	}
	// A failed request is a failed read of each id (a 404 of the request is
	// batchRouteMissing already, never a missing sandbox).
	for _, fetch := range fetches {
		fetch.answeredAt = answeredAt
		identity := sandboxIdentity(fetch.id)
		switch {
		case err != nil:
			fetch.err = err
		case answer.refused[identity] != nil:
			fetch.err = answer.refused[identity]
		default:
			fetch.item, fetch.found = answer.found[identity]
			if !fetch.found && answer.partial {
				fetch.err = unreadError(fetch.id)
			}
		}
		close(fetch.done)
	}
}

// readConfirmSolo makes the confirming read of a lone sandbox (one read, or
// several under its spellings): the plain GET of the first, under their
// request context, its answer shared by every read.
func readConfirmSolo(ctx context.Context, client *Client, fetches []*confirmFetch) {
	fetch := fetches[0]
	defer fetch.chunk.cancel()
	spec := apiRequest{Path: fetch.path}
	var raw JSONValue
	spec.Result = &raw
	err := client.api().do(ctx, spec)
	answeredAt := time.Now()
	cut := ctx.Err() != nil && client.ctx.Err() == nil
	var item sandboxObservation
	if !cut && err == nil {
		item, err = parseSandbox(raw)
	}
	for _, shared := range fetches {
		shared.answeredAt = answeredAt
		switch {
		case cut:
			// The request's own bound or cancellation: no read was had.
			shared.cut = true
		case err != nil:
			shared.err = err
		default:
			shared.item, shared.found, shared.full = item, true, true
		}
		close(shared.done)
	}
}
