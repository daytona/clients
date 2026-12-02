// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"sync"
	"time"
)

// confirmWindow is how long a confirming read waits for others that fall due
// for ids of the same endpoint: they go out together (contract
// client_rules.confirm).
const confirmWindow = 20 * time.Millisecond

// confirmFetch is one wait's confirming read in a collection window.
type confirmFetch struct {
	id string
	// deadline is the wait's (zero: none); gone is set (under the batcher's
	// lock) when the wait stops waiting for the read, and chunk is the
	// request the read rides once the window closes.
	deadline time.Time
	gone     bool
	chunk    *confirmChunk
	done     chan struct{}
	// solo: the window held only this read, which the wait makes plainly.
	solo  bool
	item  sandboxObservation
	found bool
	err   error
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
}

func (c *Client) confirmBatches() *confirmBatcher {
	c.confirmBatchOnce.Do(func() {
		c.confirmBatcher = &confirmBatcher{windows: make(map[string][]*confirmFetch), window: confirmWindow}
	})
	return c.confirmBatcher
}

// confirmRead makes the wait's confirming read, batched with the others of
// its window. The answer decides as the plain read would: the sandbox's item,
// or, when the answer omits it, not found (a read that could not be had when
// the answer is partial). A failed batch request is a failed read of each id,
// never a missing sandbox.
func (w *sandboxWait) confirmRead(ctx context.Context) (stateObservation, error) {
	client := w.sandbox.client
	batcher := client.confirmBatches()
	fetch := &confirmFetch{id: w.sandbox.id, deadline: w.deadline, done: make(chan struct{})}
	endpoint := client.sandboxEndpoint(w.sandbox.id, w.region)
	batcher.mu.Lock()
	window, open := batcher.windows[endpoint]
	batcher.windows[endpoint] = append(window, fetch)
	batcher.mu.Unlock()
	if !open {
		go batcher.flush(client, endpoint)
	}
	var expired <-chan time.Time
	if !w.deadline.IsZero() {
		timer := time.NewTimer(waitRemaining(w.deadline))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-fetch.done:
		// A close or a cancellation ready with the result wins over it.
		if stopped := w.ended(ctx); stopped != nil {
			batcher.leave(fetch)
			return stateObservation{}, stopped
		}
	case <-ctx.Done():
		batcher.leave(fetch)
		return stateObservation{}, transportError(ctx, ctx.Err())
	case <-client.ctx.Done():
		batcher.leave(fetch)
		return stateObservation{}, closedError()
	case <-expired:
		// The budget ran out before the read answered: it was not had. A
		// budget that is the caller's context deadline is the caller's error.
		batcher.leave(fetch)
		return stateObservation{}, w.expiredAt(ctx, w.deadline)
	}
	switch {
	case fetch.solo:
		return w.read(ctx, waitReadOptions{deadline: w.deadline})
	case fetch.err != nil:
		return stateObservation{}, fetch.err
	case !fetch.found:
		return stateObservation{}, newSDKError(CodeNotFound, 404, "sandbox "+w.sandbox.id+" was not found")
	}
	return w.acceptBatchItem(fetch.item)
}

// leave records that a fetch's wait stopped waiting for its read; the last
// wait to leave a request cancels it.
func (b *confirmBatcher) leave(fetch *confirmFetch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fetch.gone {
		return
	}
	fetch.gone = true
	if chunk := fetch.chunk; chunk != nil {
		if chunk.live--; chunk.live == 0 {
			chunk.cancel()
		}
	}
}

func (b *confirmBatcher) flush(client *Client, endpoint string) {
	time.Sleep(b.window)
	b.mu.Lock()
	var fetches []*confirmFetch
	for _, fetch := range b.windows[endpoint] {
		// A wait that left during the window is not read.
		if !fetch.gone {
			fetches = append(fetches, fetch)
		}
	}
	delete(b.windows, endpoint)
	if len(fetches) <= 1 {
		b.mu.Unlock()
		if len(fetches) == 1 {
			fetches[0].solo = true
			close(fetches[0].done)
		}
		return
	}
	var chunks [][]*confirmFetch
	var current []*confirmFetch
	bytes := 0
	for _, fetch := range fetches {
		cost := idCost(fetch.id)
		if len(current) >= batchMaxIDs || (len(current) > 0 && bytes+cost > batchMaxIDBytes) {
			chunks, current, bytes = append(chunks, current), nil, 0
		}
		current, bytes = append(current, fetch), bytes+cost
	}
	chunks = append(chunks, current)
	requests := make([]confirmRequest, 0, len(chunks))
	for _, chunk := range chunks {
		requests = append(requests, confirmRequest{ctx: b.bind(client, chunk), fetches: chunk})
	}
	b.mu.Unlock()
	var group sync.WaitGroup
	for _, request := range requests {
		group.Go(func() { readConfirmChunk(request.ctx, client, endpoint, request.fetches) })
	}
	group.Wait()
}

// bind gives a chunk its request context (entered with b.mu held): bounded by
// the latest deadline among its waits (none when any has none), cancelled
// when its last wait leaves or the client closes.
func (b *confirmBatcher) bind(client *Client, fetches []*confirmFetch) context.Context {
	var latest time.Time
	bounded := true
	for _, fetch := range fetches {
		if fetch.deadline.IsZero() {
			bounded = false
		} else if fetch.deadline.After(latest) {
			latest = fetch.deadline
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

// confirmBatchFailure is a batch request that failed with 404: a failed read
// of each id, never a missing sandbox (it does not unwrap to ErrNotFound).
type confirmBatchFailure struct{ cause error }

func (f confirmBatchFailure) Error() string { return "sandbox batch read failed: " + f.cause.Error() }

func readConfirmChunk(ctx context.Context, client *Client, endpoint string, fetches []*confirmFetch) {
	defer fetches[0].chunk.cancel()
	members := make([]*batchMember, 0, len(fetches))
	for _, fetch := range fetches {
		members = append(members, &batchMember{id: fetch.id})
	}
	// Its result decides only the waits still waiting for it.
	answer, _, err := client.batches().read(ctx, batchQuery{endpoint: endpoint}, members, nil)
	if err != nil && errors.Is(err, ErrNotFound) {
		// A 404 of the batch request says nothing about any one sandbox.
		err = confirmBatchFailure{cause: err}
	}
	for _, fetch := range fetches {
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
