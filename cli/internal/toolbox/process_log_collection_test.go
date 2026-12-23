// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

// Reading a finished process's log by pages ends on a cursor the walk already
// read from, and fails with ErrProcessLogTooLong past its page or byte ceiling
// instead of reading without end. The SDKs' twins are
// sdk-python/tests/test_process_log_collection.py,
// sdk-typescript/tests/process-log-collection.test.ts and
// sdk-go/process_log_collection_test.go.

func cycleCursors(cursors ...string) func(string) string {
	return func(cursor string) string {
		for i, known := range cursors {
			if known == cursor {
				return cursors[(i+1)%len(cursors)]
			}
		}
		return cursors[0]
	}
}

func newCursorEveryPage(cursor string) string {
	if cursor == "" {
		return "c1"
	}
	n, err := strconv.Atoi(cursor[1:])
	if err != nil {
		panic(err)
	}
	return "c" + strconv.Itoa(n+1)
}

type pagedLog struct {
	t     *testing.T
	next  func(string) string
	data  string
	mu    sync.Mutex
	reads []string
}

func (p *pagedLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cursor := r.URL.Query().Get("cursor")
	p.mu.Lock()
	p.reads = append(p.reads, cursor)
	count := len(p.reads)
	p.mu.Unlock()
	if count > processLogMaxPages+1 {
		// A walk that does not stop fails the test instead of hanging it.
		p.t.Errorf("still reading after %d pages", count-1)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	next := p.next(cursor)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"frames":     []any{map[string]any{"cursor": "f" + strconv.Itoa(count), "channel": "stdout", "data": p.data, "timestamp": 1}},
		"nextCursor": next, "truncatedHead": false, "eof": false,
	}); err != nil {
		p.t.Error(err)
	}
}

func (p *pagedLog) cursors() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.reads...)
}

func finishPagedLog(t *testing.T, log *pagedLog) (string, error) {
	t.Helper()
	srv := httptest.NewServer(log)
	t.Cleanup(srv.Close)
	reason := tbgen.ReasonExited
	stdout := &bytes.Buffer{}
	_, err := newToolboxClient(srv).finishProcessLogs(t.Context(), "proc", "", "text", stdout, &bytes.Buffer{}, tbgen.ExitResult{Reason: &reason}, 0)
	return stdout.String(), err
}

func setProcessLogCeiling(t *testing.T, pages, bytes int) {
	t.Helper()
	oldPages, oldBytes := processLogMaxPages, processLogMaxBytes
	processLogMaxPages, processLogMaxBytes = pages, bytes
	t.Cleanup(func() { processLogMaxPages, processLogMaxBytes = oldPages, oldBytes })
}

func TestFinishProcessLogs_whenCursorsCycle(t *testing.T) {
	for _, entry := range []struct {
		name  string
		next  func(string) string
		reads []string
	}{
		{"self-loop", cycleCursors("c1"), []string{"", "c1"}},
		{"two-cursor cycle", cycleCursors("c1", "c2"), []string{"", "c1", "c2"}},
		{"three-cursor cycle", cycleCursors("c1", "c2", "c3"), []string{"", "c1", "c2", "c3"}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			// Given
			log := &pagedLog{t: t, next: entry.next, data: "x"}
			// When
			stdout, err := finishPagedLog(t, log)
			// Then
			require.NoError(t, err)
			require.Equal(t, entry.reads, log.cursors())
			require.Len(t, stdout, len(entry.reads))
		})
	}
}

func TestFinishProcessLogs_whenEveryPageHasANewCursor(t *testing.T) {
	// Given: the shipped ceiling.
	log := &pagedLog{t: t, next: newCursorEveryPage, data: "x"}
	// When
	stdout, err := finishPagedLog(t, log)
	// Then: every page read was written, and the error names where it stopped.
	require.ErrorIs(t, err, ErrProcessLogTooLong)
	require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
	require.Contains(t, err.Error(), "the output stopped before cursor c4096")
	require.Contains(t, cerr.DetailsOf(err).Hint, "--cursor c4096")
	require.Len(t, log.cursors(), 4096)
	require.Len(t, stdout, 4096)
}

func TestFinishProcessLogs_whenFrameDataPassesTheByteCeiling(t *testing.T) {
	// Given: "é" is two bytes, so three pages are six bytes.
	setProcessLogCeiling(t, 4096, 5)
	over := &pagedLog{t: t, next: newCursorEveryPage, data: "é"}
	at := &pagedLog{t: t, next: cycleCursors("c1", "c2"), data: "é"}
	// When
	overStdout, overErr := finishPagedLog(t, over)
	processLogMaxBytes = 6
	atStdout, atErr := finishPagedLog(t, at)
	// Then: the page that passes the ceiling is not written.
	require.ErrorIs(t, overErr, ErrProcessLogTooLong)
	require.Contains(t, overErr.Error(), "stopped before cursor c2")
	require.Equal(t, "éé", overStdout)
	require.Len(t, over.cursors(), 3)
	require.NoError(t, atErr)
	require.Equal(t, "ééé", atStdout)
}
