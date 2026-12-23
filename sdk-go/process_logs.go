// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/url"
	"strconv"
	"time"
)

// LogPage reads one retained log page. ErrCursorExpired includes the server's
// first available cursor. The result owns its frames.
func (h *ProcessHandle) LogPage(ctx context.Context, opts *ProcessLogsOptions) (*ProcessLogPage, error) {
	query, err := processLogQuery(opts)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err = h.request(ctx, toolboxRequest{Path: "/logs", Query: query, Result: &raw}); err != nil {
		return nil, err
	}
	return parseProcessLogPage(raw, processLogEncoding(opts))
}

// Logs follows replayed and live log frames until EOF. For terminal-state and
// retention-warning events use StreamLogs. Breaking iteration closes only this stream.
func (h *ProcessHandle) Logs(ctx context.Context, opts *ProcessLogsOptions) iter.Seq2[LogFrame, error] {
	events := h.StreamLogs(ctx, opts)
	return func(yield func(LogFrame, error) bool) {
		for event, err := range events {
			if err != nil {
				yield(LogFrame{}, err)
				return
			}
			switch value := event.(type) {
			case ProcessLogFrameEvent:
				if !yield(value.Frame, nil) {
					return
				}
			case ProcessLogStateEvent, ProcessLogWarningEvent, ProcessLogEOFEvent:
				// The frame-only view intentionally omits control events.
			}
		}
	}
}

func processLogQuery(opts *ProcessLogsOptions) (url.Values, error) {
	query := make(url.Values)
	if opts == nil {
		return query, nil
	}
	if opts.Limit < 0 {
		return nil, badRequest("Limit must be non-negative")
	}
	if opts.Encoding != "" && opts.Encoding != LogEncodingText && opts.Encoding != LogEncodingBase64 {
		return nil, badRequest("Encoding must be text or base64")
	}
	if opts.Cursor != "" {
		query.Set("cursor", opts.Cursor)
	}
	if opts.Limit > 0 {
		query.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Encoding != "" {
		query.Set("encoding", string(opts.Encoding))
	}
	return query, nil
}

func processLogEncoding(opts *ProcessLogsOptions) LogEncoding {
	if opts != nil && opts.Encoding != "" {
		return opts.Encoding
	}
	return LogEncodingText
}

func parseProcessLogPage(raw json.RawMessage, encoding LogEncoding) (*ProcessLogPage, error) {
	object, err := parseObject(raw, "process log page")
	if err != nil {
		return nil, err
	}
	frames, err := field[[]json.RawMessage](object, "frames", true)
	if err != nil {
		return nil, err
	}
	cursor, cursorErr := field[string](object, "nextCursor", true)
	truncated, truncatedErr := field[bool](object, "truncatedHead", true)
	eof, eofErr := field[bool](object, "eof", true)
	first, firstErr := field[string](object, "firstAvailableCursor", false)
	if err = errors.Join(cursorErr, truncatedErr, eofErr, firstErr); err != nil {
		return nil, err
	}
	result := &ProcessLogPage{
		Items: make([]LogFrame, 0, len(frames)), NextCursor: cursor, TruncatedHead: truncated,
		EOF: eof, FirstAvailableCursor: first,
	}
	for _, rawFrame := range frames {
		frame, parseErr := parseProcessFrame(rawFrame, encoding)
		if parseErr != nil {
			return nil, parseErr
		}
		result.Items = append(result.Items, frame)
	}
	return result, nil
}

func parseProcessFrame(raw json.RawMessage, encoding LogEncoding) (LogFrame, error) {
	object, err := parseObject(raw, "log frame")
	if err != nil {
		return LogFrame{}, err
	}
	cursor, cursorErr := field[string](object, "cursor", true)
	channel, channelErr := field[string](object, "channel", true)
	data, dataErr := field[string](object, "data", true)
	stamp, stampErr := integerField(object, "timestamp", true)
	if err = errors.Join(cursorErr, channelErr, dataErr, stampErr); err != nil {
		return LogFrame{}, err
	}
	return LogFrame{
		Cursor: cursor, Channel: processLogChannel(channel), RawChannel: channel, Data: data,
		Timestamp: time.UnixMilli(stamp).UTC(), Encoding: encoding, RawEncoding: string(encoding),
	}, nil
}

func (h *ProcessHandle) collectLogs(ctx context.Context, maxPages int, initial *ProcessLogPage) ([]LogFrame, error) {
	if initial == nil {
		logs, _, err := h.collectLogPagesBudget(ctx, "", maxPages, &logBudget{})
		return logs, err
	}
	// The create's inline page is the walk's first page: it counts toward the
	// collection ceiling.
	budget := &logBudget{pages: 1}
	if err := budget.frames(h.id, initial.Items); err != nil {
		return make([]LogFrame, 0), err
	}
	logs := append(make([]LogFrame, 0, len(initial.Items)), initial.Items...)
	if initial.EOF {
		return logs, nil
	}
	// The create snapshot predates waiting; even an empty snapshot can have
	// output after it by the time replay begins.
	remaining := maxPages
	if maxPages > 0 {
		remaining--
		if remaining == 0 {
			return logs, nil
		}
	}
	tail, _, err := h.collectLogPagesBudget(ctx, initial.NextCursor, remaining, budget)
	return append(logs, tail...), err
}

func (h *ProcessHandle) collectLogPages(ctx context.Context, cursor string, maxPages int) ([]LogFrame, error) {
	logs, _, err := h.collectLogPagesHead(ctx, cursor, maxPages)
	return logs, err
}

// The most of a log the SDK reads after its process ended: pages, and bytes
// of frame data (decoded, for a PTY's base64). Both sit far above what a
// sandbox keeps of one process's log, so only a log that never ends reaches
// them; the read then returns ErrPayloadTooLarge instead of returning part of
// the output. A run that follows its log on a stream counts the events it
// reads after the process ended against logCollectionMaxFrames, the frames of
// that many pages at the sandbox's default page size. Same values as the
// Python and TypeScript SDKs' and the CLI's. Variables so tests can lower
// them.
var (
	logCollectionMaxPages  = 4096
	logCollectionMaxBytes  = 256 * 1024 * 1024
	logCollectionMaxFrames = 4096 * 1000
)

// logTooLong is the error of a log read past the collection ceiling.
func logTooLong(processID string) *Error {
	return newSDKError(CodePayloadTooLarge, 413, fmt.Sprintf(
		"process %s log is longer than the SDK reads after the process ends (%d pages or %d MiB); "+
			"read it a page at a time with LogPage or follow it with StreamLogs",
		processID, logCollectionMaxPages, logCollectionMaxBytes/(1024*1024)))
}

// logBudget counts a log read against the collection ceiling.
type logBudget struct {
	pages int
	bytes int
}

// page admits one more page read, or returns the ceiling error.
func (b *logBudget) page(processID string) error {
	if b.pages >= logCollectionMaxPages {
		return logTooLong(processID)
	}
	b.pages++
	return nil
}

// frames counts the frame data of a page read, and returns the ceiling error
// once it passes logCollectionMaxBytes.
func (b *logBudget) frames(processID string, frames []LogFrame) error {
	for _, frame := range frames {
		b.bytes += len(frame.Data)
	}
	return b.data(processID, 0)
}

// data counts n more bytes of output, and returns the ceiling error once the
// total passes logCollectionMaxBytes.
func (b *logBudget) data(processID string, n int) error {
	b.bytes += n
	if b.bytes > logCollectionMaxBytes {
		return logTooLong(processID)
	}
	return nil
}

// collectLogPagesHead is collectLogPages that also reports whether the first
// page read says retention removed the log's head. It ends at the log's end,
// an empty page, or a next cursor it already read from; maxPages > 0 stops it
// after that many pages, and past the collection ceiling it returns
// ErrPayloadTooLarge with the frames read before the page that passed it.
func (h *ProcessHandle) collectLogPagesHead(
	ctx context.Context, cursor string, maxPages int,
) ([]LogFrame, bool, error) {
	return h.collectLogPagesBudget(ctx, cursor, maxPages, &logBudget{})
}

func (h *ProcessHandle) collectLogPagesBudget(
	ctx context.Context, cursor string, maxPages int, budget *logBudget,
) ([]LogFrame, bool, error) {
	logs := make([]LogFrame, 0)
	truncatedHead := false
	seen := map[string]bool{cursor: true}
	for pages := 0; maxPages == 0 || pages < maxPages; pages++ {
		if err := budget.page(h.id); err != nil {
			return logs, truncatedHead, err
		}
		page, err := h.LogPage(ctx, &ProcessLogsOptions{Cursor: cursor})
		if err != nil {
			return logs, truncatedHead, err
		}
		if pages == 0 {
			truncatedHead = page.TruncatedHead
		}
		if err = budget.frames(h.id, page.Items); err != nil {
			return logs, truncatedHead, err
		}
		logs = append(logs, page.Items...)
		if page.EOF || page.NextCursor == "" || len(page.Items) == 0 || seen[page.NextCursor] {
			return logs, truncatedHead, nil
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return logs, truncatedHead, nil
}
