// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"net/url"
	"time"
)

// read reads the process's output and its record. known is a record already
// read for the process, such as the create's, or zero.
func (o *processOutput) read(ctx context.Context, c *call, id string, known processRecord) (processRecord, error) {
	var record processRecord
	seen := make(map[logPosition]bool)
	for {
		start := o.cursor.Position
		if !o.pageReady {
			if seen[start] {
				return record, &localError{"INVALID_RESPONSE", "process log page repeated a cursor"}
			}
			seen[start] = true
			if err := o.fetchPage(ctx, c, id); err != nil {
				return record, err
			}
		}
		var err error
		var parsed int64
		record, parsed, err = c.readProcess(ctx, id, logParseLimit-o.parsedBytes)
		o.parsedBytes += parsed
		if errors.Is(err, errRecordBudget) && processRecordIDValid(known.ID) {
			// The budget ran out before this record: stop where the read got
			// to, with the last record read, as at any other limit.
			record, err = known, nil
			o.stopped = true
		}
		if err != nil {
			return record, err
		}
		known = record
		if o.parsedBytes >= o.parseCeiling() {
			o.stopped = true
		}
		o.truncatedHead = o.truncatedHead || record.TruncatedHead
		if o.finished(record) || waitBudget(ctx, time.Hour) == 0 {
			if record.State == "terminal" && o.atRecordEnd(record) {
				o.flushTerminal()
			}
			o.window.alignTail()
			return record, o.resolveTail(ctx, c, id)
		}
		o.pageReady = false
	}
}

func (o *processOutput) atRecordEnd(record processRecord) bool {
	return o.cursor.Position.Offset == 0 &&
		(record.LastCursor == "" || o.page.next == record.LastCursor)
}

func (o *processOutput) finished(record processRecord) bool {
	atEnd := o.atRecordEnd(record)
	caughtUp := o.page.frames < o.page.limit && !o.page.eof
	return o.stopped || (o.page.eof && atEnd) || (caughtUp && (record.State != "terminal" || atEnd))
}

func (o *processOutput) fetchPage(ctx context.Context, c *call, id string) error {
	// Retention floors only move forward, so a floor seen before means the
	// daemon is cycling between cursors.
	floors := make(map[string]bool)
	for {
		err := o.requestPage(ctx, c, id)
		if err == nil || errors.Is(err, ErrBodyLimit) || errors.Is(err, errOutputStop) {
			return nil
		}
		var guest *daemonError
		if !errors.As(err, &guest) || guest.Status != 409 || guest.Code != "CURSOR_EXPIRED" {
			return err
		}
		o.parsedBytes += int64(guest.size)
		// Opaque daemon cursors cannot order the retention floor against the
		// saved range end. Report the expired range rather than read past it.
		if o.cursor.End != nil {
			return err
		}
		if floors[guest.FirstAvailableCursor] {
			return &localError{"INVALID_RESPONSE", "the daemon repeated a retention cursor"}
		}
		if len(floors) >= logRecoveries || o.parsedBytes >= o.parseCeiling() {
			// The output is evicted faster than it is read, or the daemon keeps
			// answering so: stop here, as at the deadline, and resume later.
			o.stopped = true
			return nil
		}
		floors[guest.FirstAvailableCursor] = true
		if resumeErr := o.resumeExpired(guest.FirstAvailableCursor); resumeErr != nil {
			return resumeErr
		}
		if waitBudget(ctx, time.Hour) == 0 {
			o.stopped = true
			return nil
		}
	}
}

func (o *processOutput) requestPage(ctx context.Context, c *call, id string) (err error) {
	// A page may use only what is left of the call's parse budget, so the
	// call never parses more than logParseLimit; a page cut by it ends the
	// read like one past logPageLimit.
	budget := min(logPageLimit, o.parseCeiling()-o.parsedBytes)
	if budget < logPageFloor {
		// Too little is left for a page, or for the daemon's answer when it
		// refuses one: stop here, as at the limit.
		o.stopAtLimit(errOutputStop)
		return errOutputStop
	}
	query := url.Values{"encoding": {"base64"}, "limit": {"5000"}}
	if o.cursor.Position.After != "" {
		query.Set("cursor", o.cursor.Position.After)
	}
	resp, err := c.do(ctx, requestSpec{Path: "/processes/" + id + "/logs", Query: query, Limit: budget})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	err = o.scanPage(scanner)
	o.page.limit = 5000
	if err == nil {
		err = scanner.finish()
	}
	o.parsedBytes += scanner.offset
	if err == nil && o.parsedBytes >= o.parseCeiling() {
		err = errOutputStop
	}
	o.stopAtLimit(err)
	return err
}

// chargeError counts a daemon error body the call read and goes on past, such
// as a create's retention answer, against the parse budget.
func (o *processOutput) chargeError(err error) {
	var guest *daemonError
	if errors.As(err, &guest) {
		o.parsedBytes += int64(guest.size)
	}
}

// parseCeiling is the parse budget this read may use: all of logParseLimit for
// the tail replay, and all but logReplayReserve for the forward read.
func (o *processOutput) parseCeiling() int64 {
	if o.replay != nil {
		return logParseLimit
	}
	return logParseLimit - logReplayReserve
}
