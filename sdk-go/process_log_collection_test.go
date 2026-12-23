// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Collecting a finished process's log ends on a cursor the walk already read
// from, and returns ErrPayloadTooLarge past its page or byte ceiling instead of
// reading without end. The Python twin is tests/test_process_log_collection.py,
// TypeScript's tests/process-log-collection.test.ts.

// nextCursorFunc names the next cursor after a read from cursor ("" is the first read).
type nextCursorFunc func(cursor string) string

func cursorCycle(cursors ...string) nextCursorFunc {
	return func(cursor string) string {
		for i, known := range cursors {
			if known == cursor {
				return cursors[(i+1)%len(cursors)]
			}
		}
		return cursors[0]
	}
}

func endlessCursors(cursor string) string {
	if cursor == "" {
		return "c1"
	}
	n, err := strconv.Atoi(cursor[1:])
	if err != nil {
		panic(err)
	}
	return "c" + strconv.Itoa(n+1)
}

// logReads answers log reads from next and records the cursors read.
type logReads struct {
	t      *testing.T
	next   nextCursorFunc
	data   string
	base64 bool
	mu     sync.Mutex
	reads  []string
}

func (l *logReads) handler(w http.ResponseWriter, r *http.Request) {
	cursor := r.URL.Query().Get("cursor")
	l.mu.Lock()
	l.reads = append(l.reads, cursor)
	count := len(l.reads)
	l.mu.Unlock()
	if count > logCollectionMaxPages+1 {
		// A collection that does not stop fails the test instead of hanging it.
		l.t.Errorf("still reading after %d pages", count-1)
		http.Error(w, "too many reads", http.StatusTeapot)
		return
	}
	next := l.next(cursor)
	data := l.data
	channel := "stdout"
	if l.base64 {
		data, channel = base64.StdEncoding.EncodeToString([]byte(data)), "pty"
	}
	frames := []any{}
	if l.data != "" {
		frames = append(frames, map[string]any{"cursor": "f" + strconv.Itoa(count), "channel": channel, "data": data, "timestamp": 1})
	}
	writeJSON(l.t, w, map[string]any{"frames": frames, "nextCursor": next, "truncatedHead": false, "eof": false})
}

func (l *logReads) cursors() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.reads...)
}

func setLogCollectionCeiling(t *testing.T, pages, bytes int) {
	t.Helper()
	oldPages, oldBytes := logCollectionMaxPages, logCollectionMaxBytes
	logCollectionMaxPages, logCollectionMaxBytes = pages, bytes
	t.Cleanup(func() { logCollectionMaxPages, logCollectionMaxBytes = oldPages, oldBytes })
}

func exitedExecFixture() map[string]any {
	fixture := processFixture("p")
	fixture["state"], fixture["reason"], fixture["exitCode"] = "terminal", "exited", 0
	return fixture
}

func TestExecLogCollection_whenCursorsCycle(t *testing.T) {
	for _, entry := range []struct {
		name  string
		next  nextCursorFunc
		reads []string
	}{
		{"self-loop", cursorCycle("c1"), []string{"", "c1"}},
		{"two-cursor cycle", cursorCycle("c1", "c2"), []string{"", "c1", "c2"}},
		{"three-cursor cycle", cursorCycle("c1", "c2", "c3"), []string{"", "c1", "c2", "c3"}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			// Given
			logs := &logReads{t: t, next: entry.next, data: "x"}
			sandbox, _ := processTestSandbox(t, map[string]http.HandlerFunc{
				"POST /processes":       jsonHandler(t, exitedExecFixture()),
				"GET /processes/p/logs": logs.handler,
			})
			// When
			result, err := sandbox.Exec(t.Context(), "true", nil)
			// Then
			require.NoError(t, err)
			require.Equal(t, entry.reads, logs.cursors())
			require.Len(t, result.Stdout, len(entry.reads))
		})
	}
}

func TestExecLogCollection_whenEveryPageHasANewCursor(t *testing.T) {
	// Given: the shipped ceiling, and a log whose every page names a new cursor.
	logs := &logReads{t: t, next: endlessCursors, data: "x"}
	sandbox, _ := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes":       jsonHandler(t, exitedExecFixture()),
		"GET /processes/p/logs": logs.handler,
	})
	// When
	result, err := sandbox.Exec(t.Context(), "true", nil)
	// Then
	require.ErrorIs(t, err, ErrPayloadTooLarge)
	var sdkErr *Error
	require.ErrorAs(t, err, &sdkErr)
	require.Equal(t, CodePayloadTooLarge, sdkErr.Code)
	require.Equal(t, SourceSDK, sdkErr.Source)
	require.Equal(t, http.StatusRequestEntityTooLarge, sdkErr.StatusCode)
	require.Contains(t, sdkErr.Message, "process p log is longer than the SDK reads")
	require.Len(t, logs.cursors(), 4096)
	require.Equal(t, "p", result.ProcessID)
}

func TestExecLogCollection_whenFrameDataPassesTheByteCeiling(t *testing.T) {
	// Given: "é" is two bytes of UTF-8, so three pages are six bytes.
	setLogCollectionCeiling(t, 4096, 5)
	over := &logReads{t: t, next: endlessCursors, data: "é"}
	at := &logReads{t: t, next: cursorCycle("c1", "c2"), data: "é"}
	overSandbox, _ := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, exitedExecFixture()), "GET /processes/p/logs": over.handler,
	})
	atSandbox, _ := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, exitedExecFixture()), "GET /processes/p/logs": at.handler,
	})
	// When
	_, overErr := overSandbox.Exec(t.Context(), "true", nil)
	logCollectionMaxBytes = 6
	result, atErr := atSandbox.Exec(t.Context(), "true", nil)
	// Then
	require.ErrorIs(t, overErr, ErrPayloadTooLarge)
	require.Len(t, over.cursors(), 3)
	require.NoError(t, atErr)
	require.Equal(t, "ééé", result.Stdout)
}

func TestRunCodeLogCollection_whenEveryPageHasANewCursor(t *testing.T) {
	// Given
	setLogCollectionCeiling(t, 5, 256*1024*1024)
	logs := &logReads{t: t, next: endlessCursors, data: "x"}
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/logs"] = logs.handler
	sandbox := interpreterTestSandbox(t, newFakeServer(t, routes))
	// When
	_, err := sandbox.RunCode(t.Context(), "print(1)", nil)
	// Then
	require.ErrorIs(t, err, ErrPayloadTooLarge)
	require.Len(t, logs.cursors(), 5)
}

func TestRunCodeLogCollection_whenCursorsCycle(t *testing.T) {
	// Given
	logs := &logReads{t: t, next: cursorCycle("c1", "c2", "c3"), data: "x"}
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/logs"] = logs.handler
	sandbox := interpreterTestSandbox(t, newFakeServer(t, routes))
	// When
	result, err := sandbox.RunCode(t.Context(), "print(1)", nil)
	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"", "c1", "c2", "c3"}, logs.cursors())
	require.Equal(t, "xxxx", result.Logs.Stdout)
}

func TestPTYCreate_whenTailCursorsCycleThroughThree(t *testing.T) {
	// Given: pages whose cursors cycle c1 -> c2 -> c3 -> c1 with no end of log.
	logs := &logReads{t: t, next: cursorCycle("c1", "c2", "c3"), data: "x", base64: true}
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes":         jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs":   logs.handler,
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then: the first page, then the tail from c1 until c1 comes back.
	require.NoError(t, err)
	require.Equal(t, "xxxx", string(output))
	require.Equal(t, []string{"", "c1", "c2", "c3"}, logs.cursors())
}

func TestPTYCreate_whenEveryTailPageHasANewCursor(t *testing.T) {
	for _, data := range []string{"x", ""} {
		t.Run("data="+strconv.Quote(data), func(t *testing.T) {
			// Given
			setLogCollectionCeiling(t, 5, 256*1024*1024)
			logs := &logReads{t: t, next: endlessCursors, data: data, base64: true}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /toolbox/sbx/processes":         jsonHandler(t, ptyFixture("pty")),
				"GET /toolbox/sbx/processes/p/logs":   logs.handler,
				"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
			})
			sandbox := newPTYTestSandbox(t, fake.Server)
			// When
			connection, err := sandbox.PTY().Create(t.Context(), "", nil)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, connection.Close()) })
			_, err = io.ReadAll(connection)
			// Then: the first page, then five tail pages.
			require.ErrorIs(t, err, ErrPayloadTooLarge)
			require.Len(t, logs.cursors(), 1+5)
		})
	}
}

func sseLogFrame(cursor, data string) string {
	return "event: log\nid: " + cursor + "\ndata: {\"cursor\":\"" + cursor +
		"\",\"channel\":\"stdout\",\"data\":\"" + data + "\",\"timestamp\":1}\n\n"
}

func sseTerminalState(t *testing.T, cursor string) string {
	t.Helper()
	state := processFixture("p")
	if cursor == "" {
		cursor = "c0"
	}
	state["state"], state["reason"], state["exitCode"], state["cursor"] = "terminal", "exited", 0, cursor
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Error(err)
	}
	return "event: state\ndata: " + string(encoded) + "\n\n"
}

// streamingRuns are the Go runs that follow their log on a stream.
var streamingRuns = []struct {
	name string
	run  func(context.Context, *Sandbox, io.Writer) error
}{
	{"Exec", func(ctx context.Context, s *Sandbox, w io.Writer) error {
		_, err := s.Exec(ctx, "command", &ExecOptions{Stdout: w})
		return err
	}},
	{"RunCode", func(ctx context.Context, s *Sandbox, w io.Writer) error {
		_, err := s.RunCode(ctx, "print(1)", &RunCodeOptions{Stdout: w, Timeout: time.Second})
		return err
	}},
}

func streamingRunRoutes(t *testing.T, follow func(w http.ResponseWriter, cursor string) bool) (http.HandlerFunc, *atomic.Int32) {
	t.Helper()
	var follows atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /processes", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["kind"] == "code" {
			writeJSON(t, w, interpreterProcessFixture("p"))
			return
		}
		writeJSON(t, w, processFixture("p"))
	})
	mux.HandleFunc("GET /processes/p/wait", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"reason": "exited", "exitCode": 0})
	})
	mux.HandleFunc("GET /processes/p/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("follow") != "true" {
			http.Error(w, "unexpected page read", http.StatusTeapot)
			return
		}
		if follows.Add(1) > 1000 {
			// Still following: fail the run instead of hanging the test.
			http.Error(w, "too many follows", http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if !follow(w, r.URL.Query().Get("cursor")) {
			http.Error(w, "unexpected follow", http.StatusTeapot)
		}
	})
	return mux.ServeHTTP, &follows
}

func TestStreamingRunLogCollection_whenEveryResumeHasANewCursorAfterTheEnd(t *testing.T) {
	for _, entry := range streamingRuns {
		t.Run(entry.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a process that ended, whose log stream reports the end
				// and then sends one frame with a new cursor per request and
				// drops without eof.
				setLogCollectionCeiling(t, 5, 256*1024*1024)
				handler, follows := streamingRunRoutes(t, func(w http.ResponseWriter, cursor string) bool {
					next := endlessCursors(cursor)
					_, err := io.WriteString(w, sseTerminalState(t, cursor)+sseLogFrame(next, "x"))
					return err == nil
				})
				sandbox := dockerTimingSandbox(t, waitTestTransport{handler: handler}.RoundTrip)
				// When
				err := entry.run(t.Context(), sandbox, io.Discard)
				// Then: the follow stops at the request ceiling.
				require.ErrorIs(t, err, ErrPayloadTooLarge)
				require.LessOrEqual(t, follows.Load(), int32(5+1))
			})
		})
	}
}

func TestStreamingRunLogCollection_whenResumesCycleAfterTheEnd(t *testing.T) {
	for _, entry := range streamingRuns {
		t.Run(entry.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: after the end, the stream's cursors cycle c1 -> c2 -> c3 -> c1.
				next := cursorCycle("c1", "c2", "c3")
				handler, follows := streamingRunRoutes(t, func(w http.ResponseWriter, cursor string) bool {
					_, err := io.WriteString(w, sseTerminalState(t, cursor)+sseLogFrame(next(cursor), "x"))
					return err == nil
				})
				sandbox := dockerTimingSandbox(t, waitTestTransport{handler: handler}.RoundTrip)
				var output strings.Builder
				// When
				err := entry.run(t.Context(), sandbox, &output)
				// Then: the follow ends when it comes back to a position it opened from.
				require.NoError(t, err)
				require.Equal(t, int32(4), follows.Load())
				want := "xxxx"
				if entry.name == "RunCode" {
					want = "xxx" // RunCode delivers a frame cursor once; the fourth frame repeats c1.
				}
				require.Equal(t, want, output.String())
			})
		})
	}
}

func TestStreamingRunLogCollection_whenOneStreamNeverEndsAfterTheEnd(t *testing.T) {
	for _, entry := range streamingRuns {
		for _, data := range []string{"x", ""} {
			t.Run(entry.name+"/data="+strconv.Quote(data), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given: one stream that reports the end, then keeps sending frames.
					setLogCollectionCeiling(t, 4096, 5)
					oldFrames := logCollectionMaxFrames
					logCollectionMaxFrames = 8
					t.Cleanup(func() { logCollectionMaxFrames = oldFrames })
					handler, _ := streamingRunRoutes(t, func(w http.ResponseWriter, cursor string) bool {
						var body strings.Builder
						body.WriteString(sseTerminalState(t, "c0"))
						for i := 1; i <= 20; i++ {
							body.WriteString(sseLogFrame("c"+strconv.Itoa(i), data))
						}
						_, err := io.WriteString(w, body.String())
						return err == nil
					})
					sandbox := dockerTimingSandbox(t, waitTestTransport{handler: handler}.RoundTrip)
					var output strings.Builder
					// When
					err := entry.run(t.Context(), sandbox, &output)
					// Then: the frame that passes the ceiling is not delivered.
					require.ErrorIs(t, err, ErrPayloadTooLarge)
					if data == "x" {
						require.Equal(t, "xxxxx", output.String())
					} else {
						require.Empty(t, output.String())
					}
				})
			})
		}
	}
}

func TestExecLogCollection_countsTheInlinePage(t *testing.T) {
	// Given: a terminal create whose inline page holds 4 bytes and is not the
	// end of the log, and a ceiling of 5 bytes.
	setLogCollectionCeiling(t, 4096, 5)
	created := exitedExecFixture()
	created["logs"] = map[string]any{
		"frames":     []any{map[string]any{"cursor": "c0", "channel": "stdout", "data": "abcd", "timestamp": 1}},
		"nextCursor": "c0", "truncatedHead": false, "eof": false,
	}
	logs := &logReads{t: t, next: endlessCursors, data: "xy"}
	sandbox, _ := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, created), "GET /processes/p/logs": logs.handler,
	})
	// When
	_, err := sandbox.Exec(t.Context(), "true", nil)
	// Then: the first page read passes the ceiling.
	require.ErrorIs(t, err, ErrPayloadTooLarge)
	require.Len(t, logs.cursors(), 1)
}

func TestPTYCreate_whenTailPassesTheByteCeiling(t *testing.T) {
	// Given: tail pages of 2 decoded bytes each, past a ceiling of 5 bytes.
	setLogCollectionCeiling(t, 4096, 5)
	logs := &logReads{t: t, next: endlessCursors, data: "ab", base64: true}
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /toolbox/sbx/processes":         jsonHandler(t, ptyFixture("pty")),
		"GET /toolbox/sbx/processes/p/logs":   logs.handler,
		"GET /toolbox/sbx/processes/p/attach": rawWebSocket(t, closeWithoutStatus),
	})
	sandbox := newPTYTestSandbox(t, fake.Server)
	// When
	connection, err := sandbox.PTY().Create(t.Context(), "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	output, err := io.ReadAll(connection)
	// Then: after the first page, the tail stops before the page that passes.
	require.ErrorIs(t, err, ErrPayloadTooLarge)
	require.Equal(t, "ab"+"abab", string(output))
	require.Len(t, logs.cursors(), 1+3)
}

func TestRunCodeStreamingLogCollection_whenTheWaitReportsTheEndAndTheStreamNeverDoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the wait reports the run exited; the log stream never sends a
		// state event, and each request sends one frame with a new cursor and
		// drops without eof.
		setLogCollectionCeiling(t, 5, 256*1024*1024)
		handler, follows := streamingRunRoutes(t, func(w http.ResponseWriter, cursor string) bool {
			_, err := io.WriteString(w, sseLogFrame(endlessCursors(cursor), "x"))
			return err == nil
		})
		sandbox := dockerTimingSandbox(t, waitTestTransport{handler: handler}.RoundTrip)
		// When
		_, err := sandbox.RunCode(t.Context(), "print(1)", &RunCodeOptions{Stdout: io.Discard, Timeout: time.Second})
		// Then: once the wait has answered, the follow stops at the request ceiling.
		require.ErrorIs(t, err, ErrPayloadTooLarge)
		require.Less(t, follows.Load(), int32(20))
	})
}
