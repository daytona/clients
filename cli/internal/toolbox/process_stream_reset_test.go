// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const resetCreated = `{"id":"proc","state":"running","kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","logs":{"frames":[],"nextCursor":"c0","truncatedHead":false,"eof":false}}`

// resetFixture answers a running process's follow requests: each request
// takes the next behavior; a reset flushes its events, then aborts the stream.
type resetFixture struct {
	t        *testing.T
	mu       sync.Mutex
	follows  []string
	streams  []func(w http.ResponseWriter)
	waits    int
	pages    int
	finished bool
}

func (f *resetFixture) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/processes":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, resetCreated)
	case r.URL.Path == "/processes/proc/logs" && r.URL.Query().Get("follow") == "true":
		f.mu.Lock()
		index := len(f.follows)
		f.follows = append(f.follows, r.URL.Query().Get("cursor"))
		f.mu.Unlock()
		if index >= len(f.streams) {
			f.t.Errorf("unexpected follow request %d", index+1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.streams[index](w)
	case r.URL.Path == "/processes/proc/logs":
		f.mu.Lock()
		f.pages++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"frames":[{"channel":"stdout","cursor":"c9","data":"paged","timestamp":1}],"nextCursor":"c9","truncatedHead":false,"eof":true}`)
	case r.URL.Path == "/processes/proc/wait":
		f.mu.Lock()
		f.waits++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"reason":"exited","exitCode":7}`)
	default:
		http.NotFound(w, r)
	}
}

func resetStream(events string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, events)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
}

func completeStream(events string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, events)
	}
}

func resetClient(t *testing.T, fixture *resetFixture, http2 bool) *Client {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(fixture.serve))
	if http2 {
		server.EnableHTTP2 = true
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	inner := api.New(server.URL, "tok", "test")
	inner.HTTP = server.Client()
	return New(inner)
}

func fastFollowBackoff(t *testing.T) {
	previous := processFollowBackoff
	processFollowBackoff = time.Millisecond
	t.Cleanup(func() { processFollowBackoff = previous })
}

func TestStreamProcess_whenTheLogStreamResets_resumesFromItsCursor(t *testing.T) {
	fastFollowBackoff(t)
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%v", http2), func(t *testing.T) {
			// Given a log stream that resets after a running event while the process continues.
			fixture := &resetFixture{t: t, streams: []func(http.ResponseWriter){
				resetStream("id: c1\nevent: state\ndata: {\"state\":\"running\",\"cursor\":\"c1\"}\n\n"),
				completeStream("id: c2\nevent: log\ndata: {\"channel\":\"stdout\",\"cursor\":\"c2\",\"data\":\"finished\\n\",\"timestamp\":1}\n\n" +
					"id: c3\nevent: state\ndata: {\"state\":\"terminal\",\"reason\":\"exited\",\"exitCode\":7,\"cursor\":\"c3\"}\n\n" +
					"id: c3\nevent: eof\ndata: {\"cursor\":\"c3\"}\n\n"),
			}}
			client := resetClient(t, fixture, http2)
			var stdout bytes.Buffer
			// When the command is streamed.
			result, err := client.StreamProcess(context.Background(), StreamProcessOptions{
				Request: tbgen.CreateProcessRequest{}, Timeout: time.Minute, Stdout: &stdout, Stderr: io.Discard,
			})
			// Then the stream resumes from the last cursor and the exit is reported.
			require.NoError(t, err)
			require.Equal(t, "proc", result.Process.Id)
			require.NotNil(t, result.Exit.ExitCode)
			require.EqualValues(t, 7, *result.Exit.ExitCode)
			require.Equal(t, "finished\n", stdout.String())
			require.Equal(t, []string{"c0", "c1"}, fixture.follows)
			require.Zero(t, fixture.waits)
		})
	}
}

func TestStreamProcess_whenEveryResumeResets_waitsAndReadsTheRestByPages(t *testing.T) {
	fastFollowBackoff(t)
	// Given a log stream that resets on every request before any event.
	streams := make([]func(http.ResponseWriter), processFollowResumes+1)
	for i := range streams {
		streams[i] = resetStream("")
	}
	fixture := &resetFixture{t: t, streams: streams}
	client := resetClient(t, fixture, false)
	var stdout bytes.Buffer
	// When the command is streamed.
	result, err := client.StreamProcess(context.Background(), StreamProcessOptions{
		Request: tbgen.CreateProcessRequest{}, Timeout: time.Minute, Stdout: &stdout, Stderr: io.Discard,
	})
	// Then the bounded resumes give way to a wait and a paged read of the rest.
	require.NoError(t, err)
	require.NotNil(t, result.Exit.ExitCode)
	require.EqualValues(t, 7, *result.Exit.ExitCode)
	require.Equal(t, "paged", stdout.String())
	require.Len(t, fixture.follows, processFollowResumes+1)
	require.Equal(t, 1, fixture.waits)
	require.Equal(t, 1, fixture.pages)
}

func TestStreamProcess_whenTheStreamReportsAnError_doesNotResume(t *testing.T) {
	fastFollowBackoff(t)
	// Given a log stream that ends with an error event.
	fixture := &resetFixture{t: t, streams: []func(http.ResponseWriter){
		completeStream("event: error\ndata: {\"message\":\"log unavailable\"}\n\n"),
	}}
	client := resetClient(t, fixture, false)
	// When the command is streamed.
	result, err := client.StreamProcess(context.Background(), StreamProcessOptions{
		Request: tbgen.CreateProcessRequest{}, Timeout: time.Minute, Stdout: io.Discard, Stderr: io.Discard,
	})
	// Then the answer is returned with the process identity and nothing is retried.
	require.ErrorContains(t, err, "log unavailable")
	require.Equal(t, "proc", result.Process.Id)
	require.Len(t, fixture.follows, 1)
	require.Zero(t, fixture.waits)
}

func TestFollowDropped(t *testing.T) {
	t.Parallel()
	require.True(t, followDropped(ErrProcessLogsStreamEndedEarly))
	require.True(t, followDropped(&sseReadError{err: io.ErrUnexpectedEOF}))
	require.True(t, followDropped(fmt.Errorf("wrapped: %w", &DaemonError{Status: http.StatusBadGateway})))
	require.True(t, followDropped(&DaemonError{Status: http.StatusTooManyRequests}))
	require.False(t, followDropped(&DaemonError{Status: http.StatusTooManyRequests, Code: api.CodeLimitExceeded}))
	require.False(t, followDropped(&DaemonError{Status: http.StatusNotImplemented}))
	require.False(t, followDropped(&DaemonError{Status: http.StatusNotFound}))
	require.False(t, followDropped(fmt.Errorf("write process output: %w", io.ErrClosedPipe)))
}

func statusStream(status int, retryAfter string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"code":"UNAVAILABLE","message":"try later"}`)
	}
}

func TestStreamProcess_whenTheFollowRequestAnswersARetryableStatus_resumesAfterItsHint(t *testing.T) {
	fastFollowBackoff(t)
	// Given a follow request answered 503 with a one-second retry hint.
	fixture := &resetFixture{t: t, streams: []func(http.ResponseWriter){
		statusStream(http.StatusServiceUnavailable, "1"),
		completeStream("id: c3\nevent: state\ndata: {\"state\":\"terminal\",\"reason\":\"exited\",\"exitCode\":7,\"cursor\":\"c3\"}\n\n" +
			"id: c3\nevent: eof\ndata: {\"cursor\":\"c3\"}\n\n"),
	}}
	client := resetClient(t, fixture, false)
	started := time.Now()
	// When the command is streamed.
	result, err := client.StreamProcess(context.Background(), StreamProcessOptions{
		Request: tbgen.CreateProcessRequest{}, Timeout: time.Minute, Stdout: io.Discard, Stderr: io.Discard,
	})
	// Then the follow is resumed once the hint has passed.
	require.NoError(t, err)
	require.EqualValues(t, 7, *result.Exit.ExitCode)
	require.Equal(t, []string{"c0", "c0"}, fixture.follows)
	require.GreaterOrEqual(t, time.Since(started), time.Second)
}

func TestStreamProcess_whenTheFollowRequestAnswersNotImplemented_doesNotResume(t *testing.T) {
	fastFollowBackoff(t)
	// Given a follow request answered 501.
	fixture := &resetFixture{t: t, streams: []func(http.ResponseWriter){statusStream(http.StatusNotImplemented, "")}}
	client := resetClient(t, fixture, false)
	// When the command is streamed.
	_, err := client.StreamProcess(context.Background(), StreamProcessOptions{
		Request: tbgen.CreateProcessRequest{}, Timeout: time.Minute, Stdout: io.Discard, Stderr: io.Discard,
	})
	// Then the answer is returned at once.
	var daemon *DaemonError
	require.ErrorAs(t, err, &daemon)
	require.Equal(t, http.StatusNotImplemented, daemon.Status)
	require.Len(t, fixture.follows, 1)
	require.Zero(t, fixture.waits)
}

func TestStreamProcess_whenTheContextEndsDuringAResumePause_reportsItsEnd(t *testing.T) {
	for _, test := range []struct {
		name     string
		deadline bool
		exit     int
	}{
		{"cancelled", false, cerr.ExitInterrupted},
		{"deadline", true, cerr.ExitTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given a follow request answered 503 with a 60-second retry hint, and
			// a context that ends during that pause: cancelled once the answer was
			// sent, or a deadline far longer than the setup and far shorter than the hint.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if test.deadline {
				var expire context.CancelFunc
				ctx, expire = context.WithTimeout(ctx, 3*time.Second)
				defer expire()
			}
			answer := statusStream(http.StatusServiceUnavailable, "60")
			fixture := &resetFixture{t: t, streams: []func(http.ResponseWriter){func(w http.ResponseWriter) {
				answer(w)
				if !test.deadline {
					time.AfterFunc(100*time.Millisecond, cancel)
				}
			}}}
			client := resetClient(t, fixture, false)
			started := time.Now()
			// When the context ends during the pause.
			result, err := client.StreamProcess(ctx, StreamProcessOptions{
				Request: tbgen.CreateProcessRequest{}, Stdout: io.Discard, Stderr: io.Discard,
			})
			// Then the run reports the context's end, not the stream failure, without waiting out the hint.
			require.Error(t, err)
			require.Equal(t, test.exit, cerr.ExitCode(err))
			require.Equal(t, "proc", result.Process.Id)
			require.Less(t, time.Since(started), 10*time.Second)
			require.Len(t, fixture.follows, 1)
			require.Zero(t, fixture.waits)
		})
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	ms, seconds := int64(250), int64(3)
	require.Equal(t, 250*time.Millisecond, retryAfter("9", daemonErrorEnvelope{RetryAfterMs: &ms, RetryAfterSeconds: &seconds}))
	require.Equal(t, 3*time.Second, retryAfter("9", daemonErrorEnvelope{RetryAfterSeconds: &seconds}))
	require.Equal(t, 9*time.Second, retryAfter(" 9 ", daemonErrorEnvelope{}))
	require.Zero(t, retryAfter("soon", daemonErrorEnvelope{}))
	require.Zero(t, retryAfter("-1", daemonErrorEnvelope{}))
}
