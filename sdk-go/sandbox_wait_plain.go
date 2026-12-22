// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"time"
)

// plainReads reads a fenced wake's sandbox with GET /sandboxes/{id} where
// other waits join a batch: batch-wait items omit the wake fields
// (start_pending, last_error), so a batched read never sees the queue give
// up. The answers reach the member's results as a batch's do, spaced as a
// wait's polls; once stops after one read. The member's stop ends the reads.
func (w *sandboxWait) plainReads(ctx context.Context, once bool) *batchMember {
	readCtx, cancel := context.WithCancel(ctx)
	member := &batchMember{id: w.sandbox.id, results: make(chan *batchResult, 1), once: once, stop: cancel}
	go func() {
		var spacing pollSpacing
		for readCtx.Err() == nil && waitRemaining(w.deadline) != 0 {
			started := time.Now()
			read := w.fetch(readCtx, waitReadOptions{deadline: w.deadline, longPoll: !once})
			if readCtx.Err() != nil {
				return
			}
			deliver(member, plainResult(read))
			if once {
				return
			}
			sleepContext(readCtx, spacing.observe(read.detail.info.RawState, time.Since(started)))
		}
	}()
	return member
}

// plainResult is a plain read as a batch result: a 404 is the sandbox
// missing, as a batch that omits it.
func plainResult(read waitReadResult) *batchResult {
	switch {
	case errors.Is(read.err, ErrNotFound):
		return &batchResult{}
	case read.err != nil:
		return &batchResult{err: read.err}
	default:
		return &batchResult{detail: read.detail, found: true, plain: true}
	}
}
