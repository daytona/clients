// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// An HTTP/2 server (or a proxy in front of it) may reset one stream of a
// shared connection, before or after sending the response headers, with
// INTERNAL_ERROR or REFUSED_STREAM. An ordinary read is then sent again: a GET
// with no body, under the client's request timeout (no call-specific
// Timeout), with no OnSend and not a Transfer. Holds and waits set their own
// Timeout and batched rounds set OnSend, so their callers keep their own retry
// policies; a lone confirming read of a sandbox wait and a sandbox refresh are
// ordinary reads. The attempts and pauses are the page reads' (page.go: at
// most three reads, pausing 500 ms then 1 s, each 80-100 % of it), and a page
// read leaves them to its walk (pageReadContext), so a page still gets at most
// three reads. Every attempt shares the one request deadline, and the caller's
// context deadline: a pause that would not fit returns the reset instead.
// Caller cancellation and Client.Close end a pause at once. Python, and
// TypeScript on Node.js, Bun and Deno, speak HTTP/1.1, where no stream reset
// exists; in browsers fetch hides the protocol and the cause of a failure.

// http2StreamReset receives the standard library's HTTP/2 stream error
// through its As method (net/http/h2_error.go), which fills any struct with
// these field names and convertible types (the shape of
// golang.org/x/net/http2.StreamError). The stream-reset tests drive the real
// net/http HTTP/2 server and transport, so they fail if that ever changes.
type http2StreamReset struct {
	StreamID uint32
	Code     uint32
	Cause    error
}

func (e http2StreamReset) Error() string { return "HTTP/2 stream reset" }

// HTTP/2 error codes (RFC 9113, section 7) a read is sent again after.
const (
	http2InternalError  = 0x2
	http2RefusedStream  = 0x7
	streamResetAttempts = pageReadAttempts
)

// streamResetPause is a seam for tests.
var streamResetPause = artifactPause

type pageReadKey struct{}

// pageReadContext marks ctx as a page read, whose walk retries a reset itself.
func pageReadContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, pageReadKey{}, true)
}

// streamReset reports whether err is a stream reset a read may be sent again
// after.
func streamReset(err error) bool {
	var reset http2StreamReset
	return errors.As(err, &reset) && (reset.Code == http2InternalError || reset.Code == http2RefusedStream)
}

// resendsAfterStreamReset reports whether spec is an ordinary read.
func resendsAfterStreamReset(spec apiRequest) bool {
	return (spec.Method == "" || spec.Method == http.MethodGet) && spec.Body == nil && spec.BodyReader == nil &&
		spec.BodyFactory == nil && !spec.Transfer && spec.Timeout == 0 && spec.OnSend == nil
}

// do sends spec and reads its whole response, sending an ordinary read again
// after a stream reset (above).
func (t *transport) do(ctx context.Context, spec apiRequest) error {
	if !resendsAfterStreamReset(spec) || ctx.Value(pageReadKey{}) != nil {
		return t.doOnce(ctx, spec)
	}
	var deadline time.Time
	if budget := t.owner.config.timeout; budget > 0 {
		deadline = time.Now().Add(budget)
	}
	if callerDeadline, ok := ctx.Deadline(); ok && (deadline.IsZero() || callerDeadline.Before(deadline)) {
		deadline = callerDeadline
	}
	attempt := spec
	for retry := 0; ; retry++ {
		err := t.doOnce(ctx, attempt)
		if err == nil || retry+1 >= streamResetAttempts || !streamReset(err) {
			return err
		}
		pause := pageReadPause(retry)
		if !deadline.IsZero() {
			remaining := time.Until(deadline) - pause
			if remaining <= 0 {
				return err
			}
			attempt.Timeout = remaining
		}
		if pauseErr := streamResetPause(ctx, t.owner, pause); pauseErr != nil {
			return pauseErr
		}
	}
}
