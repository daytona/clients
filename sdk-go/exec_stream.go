// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"io"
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
	err := handle.followResuming(ctx, execFollowIdle, func(event ProcessLogEvent) error {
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
func (h *ProcessHandle) followResuming(
	ctx context.Context, idle time.Duration, onEvent func(ProcessLogEvent) error,
) error {
	cursor := ""
	failures := 0
	var delay time.Duration
	for {
		opened := cursor
		next, dropped, err := h.followOnce(ctx, cursor, idle, onEvent)
		cursor = next
		if err != nil || dropped == nil {
			return err
		}
		if errors.Is(dropped, errProcessLogIdle) {
			continue
		}
		if cursor != opened {
			failures, delay = 0, 0
		}
		failures++
		if failures > processFollowResumes {
			return dropped
		}
		var pause time.Duration
		delay, pause = readRetryDelay(delay, dropped)
		if err = processFollowPause(ctx, h.sandbox.client.ctx, pause); err != nil {
			return err
		}
	}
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
