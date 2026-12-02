// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"time"
)

type outputCheckpoint struct {
	cursor   logCursor
	sequence int
}

type outputReplay struct {
	window   *outputWindow
	resolved bool
}

// observe resolves the compact ring's raw sequence back to one exact opaque
// daemon cursor. It consumes no output twice: replay is discarded.
func (r *outputReplay) observe(cursor logCursor, sequence int) bool {
	if len(r.window.tail) == 0 {
		r.resolved = true
		return true
	}
	if sequence != r.window.tail[0].sequence {
		return false
	}
	r.window.tail[0].before = &cursor
	r.window.alignTail()
	if len(r.window.tail) == 0 || r.window.tail[0].sequence == sequence {
		r.resolved = true
		return true
	}
	return false
}

// Only hostile, high-overhead tiny frames need this replay. Ordinary frames keep
// the tail's cursor directly. Metadata never grows with guest cursor lengths;
// replay shares both the original deadline and the total raw-byte read bound.
func (o *processOutput) resolveTail(ctx context.Context, c *call, id string) error {
	if o.window.checkpoint == nil || o.window.omitted == 0 || len(o.window.tail) == 0 {
		return nil
	}
	checkpoint := o.window.checkpoint
	replay := &processOutput{
		cursor: checkpoint.cursor, sequence: checkpoint.sequence,
		replay: &outputReplay{window: &o.window}, readBytes: o.readBytes, parsedBytes: o.parsedBytes,
	}
	replay.cursor.Mode, replay.cursor.End = "next", nil
	for waitBudget(ctx, time.Hour) > 0 {
		// Frames without output advance the cursor but not the sequence.
		before, at := replay.sequence, replay.cursor.Position
		err := replay.requestPage(ctx, c, id)
		if replay.replay.resolved {
			return nil
		}
		var guest *daemonError
		switch {
		case errors.As(err, &guest) && guest.Status == 409 && guest.Code == "CURSOR_EXPIRED":
			o.truncatedHead = true
			o.discardTail()
			return nil
		case errors.Is(err, errOutputStop), errors.Is(err, ErrBodyLimit):
			o.discardTail()
			return nil
		case err != nil:
			return err
		case before == replay.sequence && at == replay.cursor.Position:
			o.discardTail()
			return nil
		}
	}
	o.discardTail()
	return nil
}

func (o *processOutput) discardTail() {
	// If the exact tail boundary is no longer recoverable, put those bytes in
	// the omitted interval rather than returning an invented or duplicate cut.
	for len(o.window.tail) > 0 {
		o.window.trimTail()
	}
}
