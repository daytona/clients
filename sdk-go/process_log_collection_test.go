// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"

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
