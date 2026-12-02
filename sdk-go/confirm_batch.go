// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// confirmWindow is how long a confirming read waits for others that fall due
// for ids of the same endpoint: they go out together (contract
// client_rules.confirm).
const confirmWindow = 20 * time.Millisecond

// confirmFetch is one wait's confirming read in a collection window.
type confirmFetch struct {
	id   string
	done chan struct{}
	// solo: the window held only this read, which the wait makes plainly.
	solo  bool
	item  sandboxObservation
	found bool
	err   error
}

// confirmBatcher collects a client's confirming reads by socket endpoint.
// Reads that fall due within one window go out as one unheld batch-wait
// request (at most batchMaxIDs ids and batchMaxIDBytes encoded id bytes each),
// first reads and back-off re-reads alike; a window holding one id keeps its
// plain GET /sandboxes/{id}, which reaches one cell where a batch reaches them
// all.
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
	fetch := &confirmFetch{id: w.sandbox.id, done: make(chan struct{})}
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
	case <-ctx.Done():
		return stateObservation{}, transportError(ctx, ctx.Err())
	case <-client.ctx.Done():
		return stateObservation{}, closedError()
	case <-expired:
		// The budget ran out before the read answered: it was not had.
		return stateObservation{}, waitTimeout(nil)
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

func (b *confirmBatcher) flush(client *Client, endpoint string) {
	time.Sleep(b.window)
	b.mu.Lock()
	fetches := b.windows[endpoint]
	delete(b.windows, endpoint)
	b.mu.Unlock()
	if len(fetches) == 1 {
		fetches[0].solo = true
		close(fetches[0].done)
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
	var group sync.WaitGroup
	for _, chunk := range chunks {
		group.Go(func() { readConfirmChunk(client, endpoint, chunk) })
	}
	group.Wait()
}

// confirmBatchFailure is a batch request that failed with 404: a failed read
// of each id, never a missing sandbox (it does not unwrap to ErrNotFound).
type confirmBatchFailure struct{ cause error }

func (f confirmBatchFailure) Error() string { return "sandbox batch read failed: " + f.cause.Error() }

func readConfirmChunk(client *Client, endpoint string, fetches []*confirmFetch) {
	members := make([]*batchMember, 0, len(fetches))
	for _, fetch := range fetches {
		members = append(members, &batchMember{id: fetch.id})
	}
	answer, _, err := client.batches().read(client.ctx, batchQuery{endpoint: endpoint}, members, nil)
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
				fetch.err = fmt.Errorf("sandbox %s was not read: some endpoints went unread", fetch.id)
			}
		}
		close(fetch.done)
	}
}
