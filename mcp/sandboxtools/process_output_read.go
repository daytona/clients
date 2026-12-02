// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"net/url"
	"time"
)

func (o *processOutput) read(ctx context.Context, c *call, id string) (processRecord, error) {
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
		record, err = c.getProcess(ctx, id)
		if err != nil {
			return record, err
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
		// Opaque daemon cursors cannot order the retention floor against the
		// saved range end. Report the expired range rather than read past it.
		if o.cursor.End != nil {
			return err
		}
		if floors[guest.FirstAvailableCursor] {
			return &localError{"INVALID_RESPONSE", "the daemon repeated a retention cursor"}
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
	// pages and the tail replay together never parse more than logParseLimit;
	// a page cut by it ends the read like one past logPageLimit.
	budget := min(logPageLimit, logParseLimit-o.parsedBytes)
	if budget <= 0 {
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
	if err == nil && o.parsedBytes >= logParseLimit {
		err = errOutputStop
	}
	o.stopAtLimit(err)
	return err
}
