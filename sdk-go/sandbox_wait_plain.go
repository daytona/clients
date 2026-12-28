// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
)

// servesFencedWait reports whether a batch-wait item can decide a fenced
// wake: it carries start_pending, at a version above zero. A server that
// predates the wake fields omits start_pending, and one whose state overlay
// does not match the sandbox reports version 0: neither item says where the
// wake stands.
func (wake wakeObservation) servesFencedWait() bool {
	return wake.startPending != nil && wake.versionKnown && wake.version > 0
}

// batchServes reports whether a batched read's answer can decide the wait.
// Every answer serves an unfenced wait. A fenced wait takes only an item that
// servesFencedWait: a failed request, or an answer that omits the id, says
// nothing of a plain GET, and the wait reads the sandbox itself (plainRead).
func (w *sandboxWait) batchServes(result *batchResult) bool {
	if w.wake == nil || result.plain {
		return true
	}
	return result.err == nil && !result.unknown && result.found && result.detail.wake.servesFencedWait()
}

// plainRead reads a fenced wake's sandbox with one unheld
// GET /sandboxes/{id}, in place of a batched answer that cannot decide it
// (batchServes), as a batch result.
func (w *sandboxWait) plainRead(ctx context.Context) *batchResult {
	return plainResult(w.fetch(ctx, waitReadOptions{deadline: w.deadline}))
}

// plainResult is a plain read as a batch result: a 404 is the sandbox
// missing, as a batch that omits it.
func plainResult(read waitReadResult) *batchResult {
	switch {
	case errors.Is(read.err, ErrNotFound):
		return &batchResult{}
	case read.err != nil:
		return &batchResult{err: read.err, plain: true}
	default:
		return &batchResult{detail: read.detail, found: true, plain: true}
	}
}
