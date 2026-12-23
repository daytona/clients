// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
)

func (s *Interpreter) collectCode(
	ctx context.Context, handle *ProcessHandle, execution runCodeExecution,
) (*RunCodeResult, error) {
	options := execution.options
	if options.Stdout != nil || options.Stderr != nil ||
		options.OnOutput != nil || options.OnError != nil || options.OnLog != nil {
		return s.streamCode(ctx, handle, execution)
	}
	output := newRunCodeOutput(options, handle.ID(), s.logger())
	wait, err := s.waitCode(ctx, handle, execution.budget)
	if err != nil {
		return output.finish(InterpreterProcess{
			ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
		}), err
	}
	if err = output.collect(ctx, handle, wait); err != nil {
		return output.finish(InterpreterProcess{
			ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
		}), err
	}
	return output.complete(handle.ID(), *wait)
}

func (o *runCodeOutput) collect(ctx context.Context, handle *ProcessHandle, wait *WaitResult) error {
	maxPages := 0
	if wait.Reason == ProcessReasonTimedOut {
		maxPages = 8
	}
	frames, truncatedHead, readErr := handle.collectLogPagesHead(ctx, "", maxPages)
	if truncatedHead && len(o.seen) == 0 {
		// Retention removed the log's head: its first frames may be the tail
		// of a payload. (A later page cannot follow a gap: reading past an
		// evicted cursor fails instead. The snapshot of a streamed run that
		// timed out starts where the stream did, after its frames.)
		o.gap()
	}
	for _, frame := range frames {
		if err := o.append(frame); err != nil {
			return err
		}
	}
	return readErr
}

type runCodeWait struct {
	result *WaitResult
	err    error
}

func (s *Interpreter) streamCode(
	ctx context.Context, handle *ProcessHandle, execution runCodeExecution,
) (*RunCodeResult, error) {
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	done := make(chan runCodeWait, 1)
	// Closed once the wait reports the run ended: the rest of the stream is
	// then bounded in time, and read by pages past that (followResuming).
	ended := make(chan struct{})
	go func() {
		result, err := s.waitCode(waitCtx, handle, execution.budget)
		if err != nil || result.Reason == ProcessReasonTimedOut {
			cancelStream()
		} else {
			close(ended)
		}
		done <- runCodeWait{result: result, err: err}
	}()
	output := newRunCodeOutput(execution.options, handle.ID(), s.logger())
	deliveryFailed, streamErr := output.stream(streamCtx, handle, ended)
	if streamErr != nil {
		cancelWait()
	}
	wait := <-done // Always join the waiter before returning or releasing the queue.
	if deliveryFailed {
		handle.stopAfterOutputFailure(ctx, ProcessSignalInterrupt)
		return output.finish(InterpreterProcess{
			ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
		}), streamErr
	}
	if streamErr != nil && !errors.Is(streamErr, context.Canceled) {
		return output.finish(InterpreterProcess{
			ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
		}), streamErr
	}
	if wait.err != nil {
		return output.finish(InterpreterProcess{
			ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
		}), wait.err
	}
	if streamErr != nil && wait.result.Reason != ProcessReasonTimedOut {
		return output.finish(InterpreterProcess{
			ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
		}), streamErr
	}
	if wait.result.Reason == ProcessReasonTimedOut {
		// The kernel may still be running after interrupt grace. Read a bounded
		// snapshot and deduplicate frames already delivered through the stream.
		if err := output.collect(ctx, handle, wait.result); err != nil {
			var deliveryErr *outputDeliveryError
			if errors.As(err, &deliveryErr) {
				handle.stopAfterOutputFailure(ctx, ProcessSignalInterrupt)
			}
			return output.finish(InterpreterProcess{
				ProcessID: handle.ID(), WaitResult: WaitResult{Reason: ProcessReasonUnknown},
			}), err
		}
	}
	return output.complete(handle.ID(), *wait.result)
}

// stream follows the output, resuming from the last event's cursor when the
// stream drops, so a reset connection does not lose the run's result.
func (o *runCodeOutput) stream(ctx context.Context, handle *ProcessHandle, ended <-chan struct{}) (bool, error) {
	err := handle.followResuming(ctx, 0, ended, func(event ProcessLogEvent) error {
		switch value := event.(type) {
		case ProcessLogFrameEvent:
			return o.append(value.Frame)
		case ProcessLogWarningEvent:
			// A resume after a dropped connection is exact and sends no warning;
			// one is sent only when retention evicted the frames right after the
			// cursor (the log's head, for a stream from its start), which include
			// the rest of any payload still pending. Its surviving frames may be
			// the tail of a payload.
			o.gap()
		case ProcessLogStateEvent, ProcessLogEOFEvent:
			// Wait owns the outcome; only log frames contribute interpreter output.
		}
		return nil
	})
	var deliveryErr *outputDeliveryError
	if errors.As(err, &deliveryErr) {
		return true, err
	}
	if err != nil && ctx.Err() != nil {
		return false, transportError(ctx, ctx.Err())
	}
	return false, err
}
