// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// execFollowIdle bounds how long a run's output stream may deliver nothing
// before it is treated as dropped and resumed from the last event's cursor.
// A healthy quiet stream costs one reconnect; a silently dropped one no
// longer holds the run until its timeout.
var execFollowIdle = 45 * time.Second

// execDeadlineReadBound bounds the process read after a run's timeout, like
// the read slack of a wait round, so a stalled read cannot stretch the run.
var execDeadlineReadBound = 5 * time.Second

func (s *Processes) runStreaming(
	ctx context.Context, body processCreateRequest, options ExecOptions,
) (*ProcessResult, error) {
	// run already validated the timeout before choosing the streaming path.
	budget := boundedTimeout(options.Timeout)
	requestTimeout := time.Duration(0)
	if options.Timeout != 0 && budget == 0 {
		requestTimeout = NoTimeout
	}
	handle, err := s.start(ctx, body, requestTimeout)
	if err != nil {
		return handle.creationFailureResult(), err
	}
	started := time.Now()
	streamCtx, cancel := context.WithCancel(ctx)
	if budget > 0 {
		cancel()
		streamCtx, cancel = context.WithTimeout(ctx, budget)
	}
	defer cancel()
	logs, err := options.consume(streamCtx, handle)
	if err == nil {
		wait, waitErr := handle.waitRemaining(ctx, started, budget)
		if waitErr != nil {
			return processResult(handle.id, WaitResult{Reason: ProcessReasonUnknown}, logs), waitErr
		}
		return processResult(handle.id, *wait, logs), nil
	}
	var deliveryErr *outputDeliveryError
	if errors.As(err, &deliveryErr) {
		handle.stopAfterOutputFailure(ctx, ProcessSignalTerminate)
		return processResult(handle.id, WaitResult{Reason: ProcessReasonUnknown}, logs), err
	}
	if ctx.Err() != nil {
		return processResult(handle.id, WaitResult{Reason: ProcessReasonUnknown}, logs), transportError(ctx, err)
	}
	if !errors.Is(streamCtx.Err(), context.DeadlineExceeded) || !errors.Is(err, context.DeadlineExceeded) {
		return processResult(handle.id, WaitResult{Reason: ProcessReasonUnknown}, logs), err
	}
	return handle.recoverExec(ctx, options, logs)
}

func (h *ProcessHandle) recoverExec(
	ctx context.Context, options ExecOptions, logs []LogFrame,
) (*ProcessResult, error) {
	cursor := ""
	if len(logs) > 0 {
		cursor = logs[len(logs)-1].Cursor
	}
	snapshot, readErr := h.collectLogPages(ctx, cursor, 8)
	seen := make(map[string]bool, len(logs))
	for _, frame := range logs {
		seen[frame.Cursor] = true
	}
	// Preserve replay semantics; exclude only overlap with the live stream.
	for _, frame := range snapshot {
		if !seen[frame.Cursor] {
			if ctx.Err() != nil {
				result := processResult(h.id, WaitResult{Reason: ProcessReasonUnknown}, logs)
				return result, transportError(ctx, ctx.Err())
			}
			logs = append(logs, frame)
			if err := options.deliver(frame); err != nil {
				h.stopAfterOutputFailure(ctx, ProcessSignalTerminate)
				return processResult(h.id, WaitResult{Reason: ProcessReasonUnknown}, logs), err
			}
		}
	}
	if ctx.Err() != nil {
		return processResult(h.id, WaitResult{Reason: ProcessReasonUnknown}, logs), transportError(ctx, ctx.Err())
	}
	if readErr != nil {
		return processResult(h.id, WaitResult{Reason: ProcessReasonUnknown}, logs), readErr
	}
	// A process that ended by the deadline reports how it ended, not timed_out.
	readCtx, cancel := context.WithTimeout(ctx, execDeadlineReadBound)
	defer cancel()
	info, err := h.Get(readCtx)
	if ctx.Err() != nil {
		// The caller cancelled during the read: that, not timed_out, is the answer.
		return processResult(h.id, WaitResult{Reason: ProcessReasonUnknown}, logs), transportError(ctx, ctx.Err())
	}
	if err == nil && info.State == ProcessStateTerminal {
		return processResult(h.id, info.WaitResult, logs), nil
	}
	return processResult(h.id, WaitResult{Reason: ProcessReasonTimedOut}, logs), nil
}

// consume follows the output until EOF, resuming from the last event's cursor
// whenever the stream goes idle for execFollowIdle or drops.
func (o ExecOptions) consume(ctx context.Context, handle *ProcessHandle) ([]LogFrame, error) {
	logs := make([]LogFrame, 0)
	var ended chan struct{}
	if handle.createdEnded {
		ended = make(chan struct{})
		close(ended)
	}
	err := handle.followResuming(ctx, execFollowIdle, ended, func(event ProcessLogEvent) error {
		value, ok := event.(ProcessLogFrameEvent)
		if !ok {
			return nil
		}
		logs = append(logs, value.Frame)
		return o.deliver(value.Frame)
	})
	return logs, err
}

// processFollowResumes bounds the follow requests in a row that fail without
// delivering an event before a run gives up on its output stream.
const processFollowResumes = 3

// followResuming follows the log until EOF and hands each event to onEvent.
// It resumes from the last event's cursor when the stream goes idle for idle
// (zero: no idle bound) or drops: a reset connection, a stream that ends before
// eof, or a retryable HTTP status. A drop is retried after the read backoff,
// at most processFollowResumes times in a row without progress, so a reset
// stream does not lose the run's result; a request counts as progress only
// when it moved the cursor. Every other error, an error from onEvent
// included, returns at once.
//
// Once the process is known to have ended (a state event on the stream, or
// ended closed by the caller) the follow, resumes included, gets
// followAfterEndGrace to reach eof. When the grace runs out the request or
// pause in progress is cancelled and the rest of the log is read by pages
// from the last event's cursor (collectLogPagesBudget, which ends on a
// repeated cursor and has the collection ceiling), handed to onEvent as frame
// events. Events the
// stream delivers after the end count toward the same ceiling
// (logCollectionMaxFrames events, logCollectionMaxBytes of frame data); past
// it the follow returns ErrPayloadTooLarge without handing on the event that
// passed it.
func (h *ProcessHandle) followResuming(
	ctx context.Context, idle time.Duration, ended <-chan struct{}, onEvent func(ProcessLogEvent) error,
) error {
	followCtx, after, release := h.newFollowAfterEnd(ctx, ended)
	defer release()
	counted := func(event ProcessLogEvent) error {
		if err := after.count(event); err != nil {
			return err
		}
		return onEvent(event)
	}
	cursor := ""
	failures := 0
	var delay time.Duration
	for {
		opened := cursor
		next, dropped, err := h.followOnce(followCtx, cursor, idle, counted)
		cursor = next
		// Only the grace's own cancellation (its cause travels in the
		// request's error) or a drop hands over to the pages; an error of
		// onEvent or of the ceiling is returned as it is.
		if graceEnded(ctx, followCtx) && (dropped != nil || errors.Is(err, errFollowAfterEndGrace)) {
			return h.followRestByPages(ctx, cursor, after, onEvent)
		}
		if err != nil || dropped == nil {
			return err
		}
		if cursor != opened {
			failures, delay = 0, 0
		}
		if errors.Is(dropped, errProcessLogIdle) {
			continue
		}
		failures++
		if failures > processFollowResumes {
			return dropped
		}
		var pause time.Duration
		delay, pause = readRetryDelay(delay, dropped)
		if err = processFollowPause(followCtx, h.sandbox.client.ctx, pause); err != nil {
			if graceEnded(ctx, followCtx) && errors.Is(err, errFollowAfterEndGrace) {
				return h.followRestByPages(ctx, cursor, after, onEvent)
			}
			return err
		}
	}
}

// followAfterEndGrace is how long a follow may stay open once its process is
// known to have ended before the rest of the log is read by pages. A healthy
// stream sends its last frames and eof well within it.
var followAfterEndGrace = 10 * time.Second

// errFollowAfterEndGrace is the cause a follow is cancelled with when the
// grace after the end runs out.
var errFollowAfterEndGrace = errors.New("process log follow outlasted its grace after the process ended")

// newFollowAfterEnd returns the context a follow's requests and pauses run
// under, cancelled when the grace after the end runs out, its tracker, and
// the function that releases both. A closed ended marks the end.
func (h *ProcessHandle) newFollowAfterEnd(
	ctx context.Context, ended <-chan struct{},
) (context.Context, *followAfterEnd, func()) {
	followCtx, cancel := context.WithCancelCause(ctx)
	after := &followAfterEnd{processID: h.id, cancel: cancel}
	if ended != nil {
		select {
		case <-ended:
			// Already known (a terminal create): the end applies from the
			// first event the follow reads.
			after.markEnded()
			return followCtx, after, after.releaser(cancel)
		default:
		}
		go func() {
			select {
			case <-ended:
				after.markEnded()
			case <-followCtx.Done():
			}
		}()
	}
	return followCtx, after, after.releaser(cancel)
}

// releaser stops the grace timer, so it never fires after the follow
// returned, and cancels the follow's context.
func (f *followAfterEnd) releaser(cancel context.CancelCauseFunc) func() {
	return func() {
		f.stop()
		cancel(nil)
	}
}

// graceEnded reports whether followCtx was cancelled because the grace after
// the end ran out, while the caller's ctx is still live.
func graceEnded(ctx, followCtx context.Context) bool {
	return ctx.Err() == nil && errors.Is(context.Cause(followCtx), errFollowAfterEndGrace)
}

// followRestByPages reads the log after cursor by pages and hands each frame
// to onEvent; past the collection ceiling it hands on the frames read before
// the page that passed it and returns ErrPayloadTooLarge.
func (h *ProcessHandle) followRestByPages(
	ctx context.Context, cursor string, after *followAfterEnd, onEvent func(ProcessLogEvent) error,
) error {
	// A page read from a cursor retention has passed fails (CURSOR_EXPIRED)
	// rather than skip frames, so the pages need no gap signal of their own.
	frames, _, readErr := h.collectLogPagesBudget(ctx, cursor, 0, &after.budget)
	for _, frame := range frames {
		if err := onEvent(ProcessLogFrameEvent{Cursor: frame.Cursor, Frame: frame}); err != nil {
			return err
		}
	}
	return readErr
}

// followAfterEnd tracks a follow once its process has ended.
type followAfterEnd struct {
	processID string
	cancel    context.CancelCauseFunc
	mu        sync.Mutex
	ended     bool
	stopped   bool
	timer     *time.Timer
	events    int
	budget    logBudget
}

// markEnded records the end and arms the grace timer, once.
func (f *followAfterEnd) markEnded() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended || f.stopped {
		return
	}
	f.ended = true
	f.timer = time.AfterFunc(followAfterEndGrace, func() { f.cancel(errFollowAfterEndGrace) })
}

func (f *followAfterEnd) isEnded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ended
}

// stop disarms the grace timer; a markEnded after it (the end arriving as
// the follow returns) arms none.
func (f *followAfterEnd) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	if f.timer != nil {
		f.timer.Stop()
	}
}

// count counts an event the follow read. Every event after the end counts
// toward the ceiling, state events included; the state event that reports
// the end does not.
func (f *followAfterEnd) count(event ProcessLogEvent) error {
	if !f.isEnded() {
		if _, ok := event.(ProcessLogStateEvent); ok {
			f.markEnded()
		}
		return nil
	}
	f.events++
	if f.events > logCollectionMaxFrames {
		return logTooLong(f.processID)
	}
	if frame, ok := event.(ProcessLogFrameEvent); ok {
		return f.budget.data(f.processID, len(frame.Frame.Data))
	}
	return nil
}

// followOnce follows one log request from cursor. It returns the last
// event's cursor and either the drop that ended the request (errProcessLogIdle
// for an idle stream), a failure to return, or neither once the log ended.
func (h *ProcessHandle) followOnce(
	ctx context.Context, cursor string, idle time.Duration, onEvent func(ProcessLogEvent) error,
) (next string, dropped, failure error) {
	for event, err := range h.streamLogs(ctx, &ProcessLogsOptions{Cursor: cursor}, idle) {
		if errors.Is(err, errProcessLogIdle) {
			return cursor, err, nil
		}
		if err != nil {
			if ctx.Err() == nil && processFollowDropped(err) {
				return cursor, err, nil
			}
			return cursor, nil, err
		}
		if ctx.Err() != nil {
			return cursor, nil, transportError(ctx, ctx.Err())
		}
		switch value := event.(type) {
		case ProcessLogFrameEvent:
			cursor = value.Cursor
		case ProcessLogStateEvent:
			cursor = value.Cursor
		case ProcessLogWarningEvent:
			cursor = value.Cursor
		case ProcessLogEOFEvent:
			cursor = value.Cursor
		}
		if err = onEvent(event); err != nil {
			return cursor, nil, err
		}
	}
	return cursor, nil, nil
}

// processFollowDropped reports whether a follow stream failed in transit
// rather than with an answer: no response, a stream cut before eof, the
// client's own timer, HTTP 429 (other than LIMIT_EXCEEDED) or a 5xx other
// than 501.
func processFollowDropped(err error) bool {
	return errors.Is(err, ErrConnection) || errors.Is(err, ErrClientTimeout) || readRetryable(err)
}

func processFollowPause(ctx, client context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return transportError(ctx, ctx.Err())
	case <-client.Done():
		return closedError()
	case <-timer.C:
		return nil
	}
}

func (o ExecOptions) deliver(frame LogFrame) error {
	var writer io.Writer
	switch frame.Channel {
	case LogChannelStdout, LogChannelPTY:
		writer = o.Stdout
	case LogChannelStderr:
		writer = o.Stderr
	case LogChannelSetup, LogChannelDisplay, LogChannelExecuteResult, LogChannelError, LogChannelUnknown:
		// Other frames remain available through the result.
	}
	if writer == nil {
		return nil
	}
	written, err := io.WriteString(writer, frame.Data)
	if err == nil && written != len(frame.Data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return &outputDeliveryError{wrapError(err, "write process output")}
	}
	return nil
}
