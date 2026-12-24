// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
)

const inlineWait = time.Second
const followLimit = 256
const stdinChunkSize = 32 * 1024

type StreamProcessOptions struct {
	Request     tbgen.CreateProcessRequest
	Timeout     time.Duration
	Stdout      io.Writer
	Stderr      io.Writer
	Stdin       io.Reader
	LogEncoding string
	// Transfer marks output that is a byte stream, such as an archive, not a
	// log: the paged read after the stream drops has no byte ceiling (its
	// page ceiling and its stop on a repeated cursor stay).
	Transfer bool
}

type ProcessResult struct {
	Process tbgen.ProcessDto
	Exit    tbgen.ExitResult
}

func (c *Client) StreamProcess(ctx context.Context, opts StreamProcessOptions) (_ ProcessResult, err error) {
	encoding := opts.LogEncoding
	if encoding == "" {
		encoding = "text"
	}
	inline := inlineWait
	if opts.Timeout > 0 && opts.Timeout < inline {
		inline = opts.Timeout
	}
	query := url.Values{}
	query.Set("waitMs", fmt.Sprintf("%d", inline.Milliseconds()))
	query.Set("logs", encoding)
	process, err := c.createStreamProcess(ctx, opts.Request, query)
	if err != nil {
		return ProcessResult{}, err
	}
	// Retain the identity even on a later stream failure so callers can
	// interrupt the process when their own invocation is cancelled.
	created := ProcessResult{Process: process}
	if ctx.Err() != nil {
		return created, ctx.Err()
	}
	var pump *stdinPump
	// Feed stdin only while the process can still read it. A command that
	// exited within the inline wait (most one-shot commands) needs no pump —
	// and a late write would answer 409 PROCESS_TERMINAL, which is not an
	// error of the command; pumpStdin treats that code as end-of-input too.
	if opts.Stdin != nil && process.State != tbgen.StateTerminal {
		pump = c.startStdinPump(ctx, process.Id, opts.Stdin)
		defer func() {
			// On failure stop feeding stdin first: the process's output is
			// no longer followed, and waiting for the upload could stall.
			if err != nil {
				pump.cancel()
			}
			err = errors.Join(err, pump.finish(err == nil))
			pump.cancel()
		}()
	}
	cursor := ""
	if process.Logs != nil {
		cursor = process.Logs.NextCursor
		if err := WriteLogFrames(process.Logs.Frames, encoding, opts.Stdout, opts.Stderr); err != nil {
			return created, err
		}
	}
	result := resultFromProcess(process)
	eof := process.Logs != nil && process.Logs.Eof
	if process.State != tbgen.StateTerminal || !eof {
		followResult, followCursor, followEOF, err := c.followResuming(ctx, process.Id, cursor, encoding, process.State == tbgen.StateTerminal, opts.Stdout, opts.Stderr)
		cursor = followCursor
		switch {
		case err == nil:
			eof = followEOF
			if followResult.Reason != nil {
				result = followResult
			}
		case ctx.Err() == nil && followDropped(err):
			// The stream kept dropping: wait for the process and read the
			// rest of its log by pages instead.
			eof = false
		default:
			return created, err
		}
	}
	if result.Reason == nil || !eof {
		pagedResult, err := c.finishProcessLogs(ctx, process.Id, cursor, encoding, opts.Stdout, opts.Stderr, result, opts.Timeout, !opts.Transfer)
		if err != nil {
			return created, err
		}
		result = pagedResult
	}
	return ProcessResult{Process: process, Exit: normalizeExit(result)}, nil
}

type stdinPump struct {
	cancel  context.CancelFunc
	closer  io.Closer
	done    chan error
	regular bool
}

func (c *Client) startStdinPump(ctx context.Context, processID string, reader io.Reader) *stdinPump {
	pumpCtx, cancel := context.WithCancel(ctx)
	p := &stdinPump{cancel: cancel, done: make(chan error, 1)}
	if closer, ok := reader.(io.Closer); ok {
		p.closer = closer
	}
	if file, ok := reader.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode().IsRegular() {
			p.regular = true
		}
	}
	go func() {
		p.done <- c.pumpStdin(pumpCtx, processID, reader)
	}()
	return p
}

func (p *stdinPump) finish(drain bool) error {
	select {
	case err := <-p.done:
		return ignoreExpectedPumpShutdown(err)
	default:
	}
	if drain && p.regular {
		return ignoreExpectedPumpShutdown(<-p.done)
	}
	if p.closer != nil {
		_ = p.closer.Close()
	}
	// io.Closer does not promise to unblock Read. Never join an arbitrary
	// reader after a stream failure (or after closing a non-regular reader).
	p.cancel()
	select {
	case err := <-p.done:
		return ignoreExpectedPumpShutdown(err)
	default:
		return nil
	}
}

func ignoreExpectedPumpShutdown(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

// processFollowResumes bounds the follow requests in a row that fail in
// transit without delivering an event.
const processFollowResumes = 3

// processFollowBackoff is the first pause before a follow is resumed; it
// doubles up to processFollowMaxBackoff. A longer server retry hint wins.
var (
	processFollowBackoff    = 200 * time.Millisecond
	processFollowMaxBackoff = 5 * time.Second
)

// followResuming follows the process log until eof, resuming from the last
// cursor when the stream drops (followDropped) after a backoff (or the
// server's retry hint when longer), at most processFollowResumes times in a
// row without progress. Every other error, a failed write of the output
// included, returns at once.
//
// Once the process is known to have ended (ended: the create said so; or a
// state event on the stream) a drop is not resumed, and a stream still open
// processFollowAfterEndGrace later is closed: either returns the result known
// so far with eof false and no error, so the caller reads the rest by pages,
// a walk that ends on a repeated cursor and has a ceiling.
func (c *Client) followResuming(ctx context.Context, processID, cursor, encoding string, ended bool, stdout, stderr io.Writer) (tbgen.ExitResult, string, bool, error) {
	followCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var ending atomic.Pointer[tbgen.ExitResult]
	var grace *time.Timer
	var graceOnce sync.Once
	markEnded := func(result tbgen.ExitResult) {
		ending.CompareAndSwap(nil, &result)
		graceOnce.Do(func() {
			grace = time.AfterFunc(processFollowAfterEndGrace, func() { cancel(errProcessFollowAfterEndGrace) })
		})
	}
	defer func() {
		if grace != nil {
			grace.Stop()
		}
	}()
	if ended {
		markEnded(tbgen.ExitResult{})
	}
	failures := 0
	pause := processFollowBackoff
	for {
		var writeErr error
		result, next, eof, err := c.followProcessLogs(followCtx, followProcessLogsOptions{
			processID: processID, cursor: cursor, encoding: encoding, onWarning: c.OnLogWarning,
			onFrame: func(frame api.Raw[tbgen.LogFrameDto]) error {
				writeErr = WriteLogFrames([]tbgen.LogFrameDto{frame.V}, encoding, stdout, stderr)
				return writeErr
			},
			onEnd: markEnded,
		})
		if writeErr != nil {
			// A failed write of the output is returned as it is, even when the
			// grace after the end ran out meanwhile.
			return result, next, eof, writeErr
		}
		known := ending.Load()
		graceEnded := errors.Is(context.Cause(followCtx), errProcessFollowAfterEndGrace) &&
			(err == nil || errors.Is(err, context.Canceled) || followDropped(err) || cerr.ExitCode(err) == cerr.ExitInterrupted)
		if ctx.Err() == nil && known != nil && (graceEnded || (err != nil && followDropped(err))) {
			return *known, next, false, nil
		}
		if err == nil || ctx.Err() != nil || !followDropped(err) {
			return result, next, eof, err
		}
		if next != cursor {
			failures, pause = 0, processFollowBackoff
		}
		cursor = next
		failures++
		if failures > processFollowResumes {
			return result, cursor, eof, err
		}
		wait := pause
		var daemon *DaemonError
		if errors.As(err, &daemon) {
			wait = max(wait, daemon.RetryAfter)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return tbgen.ExitResult{}, cursor, false, cerr.FromContext(ctx)
		case <-timer.C:
		}
		pause = min(pause*2, processFollowMaxBackoff)
	}
}

// processFollowAfterEndGrace is how long a follow may stay open once the
// process is known to have ended; a healthy stream sends its last frames and
// eof well within it. A variable so tests can shorten it.
var processFollowAfterEndGrace = 10 * time.Second

var errProcessFollowAfterEndGrace = errors.New("process log follow outlasted its grace after the process ended")

// followDropped reports whether a follow stream failed in transit rather
// than with an answer: no response, a body cut or reset before eof, HTTP 429
// (other than LIMIT_EXCEEDED) or a 5xx other than 501.
func followDropped(err error) bool {
	var read *sseReadError
	if errors.Is(err, ErrProcessLogsStreamEndedEarly) || errors.As(err, &read) {
		return true
	}
	var daemon *DaemonError
	if errors.As(err, &daemon) {
		if daemon.Status == http.StatusTooManyRequests {
			return daemon.Code != api.CodeLimitExceeded
		}
		return daemon.Status >= 500 && daemon.Status != http.StatusNotImplemented
	}
	var transport *url.Error
	return errors.As(err, &transport)
}

// The most of a log the CLI reads by pages after its process ended: pages,
// and bytes of output (frame data decoded from base64). Both sit far above
// what a sandbox keeps of one process's log, so only a log that never ends
// reaches them; the read then fails with a *ProcessLogTooLongError (exit 1)
// naming the cursor it stopped at. Same values as the SDKs'. Variables so
// tests can lower them.
var (
	processLogMaxPages = 4096
	processLogMaxBytes = 256 * 1024 * 1024
)

// ErrProcessLogTooLong matches a *ProcessLogTooLongError.
var ErrProcessLogTooLong = errors.New("process log is longer than the CLI reads after the process ends")

// ProcessLogTooLongError is a paged log read past its ceiling. Cursor is
// where the output stopped (empty: the start of the log); the command layer
// turns it into a resume hint.
type ProcessLogTooLongError struct {
	ProcessID string
	Cursor    string
	Encoding  string
}

func (e *ProcessLogTooLongError) Error() string {
	at := "at the start of the log"
	if e.Cursor != "" {
		at = "before cursor " + output.SanitizeLine(e.Cursor)
	}
	return fmt.Sprintf("process %s log is longer than the CLI reads after the process ends (%d pages or %d MiB); the output stopped %s",
		output.SanitizeLine(e.ProcessID), processLogMaxPages, processLogMaxBytes/(1024*1024), at)
}

func (e *ProcessLogTooLongError) Is(target error) bool { return target == ErrProcessLogTooLong }

// frameDataBytes is the length of a frame's output: its text, or the bytes
// its base64 decodes to (padded or not).
func frameDataBytes(data, encoding string) int {
	if encoding != "base64" {
		return len(data)
	}
	return len(strings.TrimRight(data, "=")) * 3 / 4
}

// finishProcessLogs writes the log after cursor a page at a time. It ends at
// the log's end, an empty page, or a next cursor it already read from, and
// stops at processLogMaxPages pages and (with byteCeiling) processLogMaxBytes
// of output.
func (c *Client) finishProcessLogs(ctx context.Context, processID, cursor, encoding string, stdout, stderr io.Writer, result tbgen.ExitResult, timeout time.Duration, byteCeiling bool) (tbgen.ExitResult, error) {
	if result.Reason == nil {
		waitResult, err := c.WaitProcess(ctx, processID, timeout)
		if err != nil {
			return tbgen.ExitResult{}, err
		}
		result = waitResult.V
	}
	seen := map[string]bool{cursor: true}
	dataBytes := 0
	for pages := 0; ; pages++ {
		if pages >= processLogMaxPages {
			return tbgen.ExitResult{}, &ProcessLogTooLongError{ProcessID: processID, Cursor: cursor, Encoding: encoding}
		}
		query := url.Values{}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		query.Set("encoding", encoding)
		page, err := c.ReadProcessLogs(ctx, processID, query)
		if err != nil {
			return tbgen.ExitResult{}, err
		}
		for _, frame := range page.V.Frames {
			dataBytes += frameDataBytes(frame.Data, encoding)
		}
		if byteCeiling && dataBytes > processLogMaxBytes {
			return tbgen.ExitResult{}, &ProcessLogTooLongError{ProcessID: processID, Cursor: cursor, Encoding: encoding}
		}
		if err := WriteLogFrames(page.V.Frames, encoding, stdout, stderr); err != nil {
			return tbgen.ExitResult{}, err
		}
		if page.V.Eof || page.V.NextCursor == "" || len(page.V.Frames) == 0 || seen[page.V.NextCursor] {
			return result, nil
		}
		seen[page.V.NextCursor] = true
		cursor = page.V.NextCursor
	}
}

func resolveFollowLimit(limit int) int {
	if limit > 0 {
		return limit
	}
	return followLimit
}

func (c *Client) pumpStdin(ctx context.Context, processID string, r io.Reader) error {
	buf := make([]byte, stdinChunkSize)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if writeErr := c.WriteStdin(ctx, processID, buf[:n], false); writeErr != nil {
				if IsDaemonCode(writeErr, api.CodeProcessTerminal) {
					return nil // the process finished without reading the rest
				}
				return writeErr
			}
		}
		if err == io.EOF {
			if closeErr := c.WriteStdin(ctx, processID, nil, true); closeErr != nil && !IsDaemonCode(closeErr, api.CodeProcessTerminal) {
				return closeErr
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
}

func WriteLogFrames(frames []tbgen.LogFrameDto, encoding string, stdout, stderr io.Writer) error {
	for _, frame := range frames {
		data, err := decodeFrameData(frame.Data, encoding)
		if err != nil {
			return err
		}
		target := stdout
		if frame.Channel == "stderr" || frame.Channel == "error" {
			target = stderr
		}
		if target == nil {
			continue
		}
		if _, err := target.Write(data); err != nil {
			return fmt.Errorf("write process output: %w", err)
		}
	}
	return nil
}

// decodeFrameData accepts log frames with either base64 alphabet, padded or
// unpadded, including base64url as defined in RFC 4648 section 5.
func decodeFrameData(raw, encoding string) ([]byte, error) {
	if encoding != "base64" {
		return []byte(raw), nil
	}
	trimmed := strings.TrimRight(raw, "=")
	enc := base64.RawURLEncoding
	if strings.ContainsAny(trimmed, "+/") {
		enc = base64.RawStdEncoding
	}
	data, err := enc.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("decode base64 log frame: %w", err)
	}
	return data, nil
}

func resultFromProcess(p tbgen.ProcessDto) tbgen.ExitResult {
	return normalizeExit(tbgen.ExitResult{ExitCode: p.ExitCode, Reason: p.Reason, Signal: p.Signal})
}
