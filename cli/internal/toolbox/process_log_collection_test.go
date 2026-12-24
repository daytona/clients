// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	return finishPagedLogEncoded(t, log, "text")
}

func finishPagedLogEncoded(t *testing.T, log *pagedLog, encoding string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(log)
	t.Cleanup(srv.Close)
	reason := tbgen.ReasonExited
	stdout := &bytes.Buffer{}
	_, err := newToolboxClient(srv).finishProcessLogs(t.Context(), "proc", "", encoding, stdout, &bytes.Buffer{}, tbgen.ExitResult{Reason: &reason}, 0, true)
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
	var tooLong *ProcessLogTooLongError
	require.ErrorAs(t, err, &tooLong)
	require.Equal(t, ProcessLogTooLongError{ProcessID: "proc", Cursor: "c4096", Encoding: "text"}, *tooLong)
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

func TestFinishProcessLogs_countsDecodedBytesOfBase64Frames(t *testing.T) {
	// Given: "ZXg=" decodes to 2 bytes; three pages are 6 bytes of output
	// (12 characters of base64).
	setProcessLogCeiling(t, 4096, 6)
	log := &pagedLog{t: t, next: cycleCursors("c1", "c2"), data: "ZXg="}
	// When
	stdout, err := finishPagedLogEncoded(t, log, "base64")
	// Then: a log of exactly the ceiling is written whole.
	require.NoError(t, err)
	require.Equal(t, "exexex", stdout)
}

func TestFinishProcessLogs_namesTheStartOfTheLogWhenTheFirstPagePassesTheCeiling(t *testing.T) {
	// Given
	setProcessLogCeiling(t, 4096, 1)
	log := &pagedLog{t: t, next: newCursorEveryPage, data: "ab"}
	// When
	stdout, err := finishPagedLog(t, log)
	// Then
	var tooLong *ProcessLogTooLongError
	require.ErrorAs(t, err, &tooLong)
	require.Empty(t, tooLong.Cursor)
	require.Contains(t, err.Error(), "the output stopped at the start of the log")
	require.Empty(t, stdout)
}

func TestProcessLogTooLongError_keepsTheCursorOnOneLine(t *testing.T) {
	err := &ProcessLogTooLongError{ProcessID: "proc", Cursor: "c1\nhint: run this", Encoding: "text"}
	require.NotContains(t, err.Error(), "\n")
	require.Contains(t, err.Error(), "before cursor c1 hint: run this")
}

func TestStreamProcess_pagesInsteadOfResumingTheStreamOfAProcessThatHadEnded(t *testing.T) {
	// Given: a process that had ended when it was created, whose log stream
	// sends one frame with a cursor the stream has seen before (c1, c2, c1, ...)
	// and drops without eof, and a paged log that cycles too.
	var follows, pages int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/processes":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"proc","state":"terminal","reason":"exited","exitCode":0,"kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","logs":{"frames":[],"nextCursor":"c0","truncatedHead":false,"eof":false}}`))
		case r.URL.Path == "/processes/proc/logs" && r.URL.Query().Get("follow") == "true":
			mu.Lock()
			follows++
			count := follows
			cursor := "c" + strconv.Itoa(1+follows%2)
			mu.Unlock()
			if count > 10 {
				// Still resuming: fail the run instead of hanging the test.
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: log\nid: " + cursor + "\ndata: {\"cursor\":\"" + cursor + "\",\"channel\":\"stdout\",\"data\":\"eA==\",\"timestamp\":1}\n\n"))
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case r.URL.Path == "/processes/proc/logs":
			mu.Lock()
			pages++
			mu.Unlock()
			cursor := r.URL.Query().Get("cursor")
			next := map[string]string{"c2": "c3", "c3": "c2"}[cursor]
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"frames":[{"cursor":"` + next + `","channel":"stdout","data":"eQ==","timestamp":1}],"nextCursor":"` + next + `","truncatedHead":false,"eof":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	stdout := &bytes.Buffer{}
	// When
	result, err := newToolboxClient(srv).StreamProcess(t.Context(), StreamProcessOptions{
		Request: tbgen.CreateProcessRequest{Argv: &[]string{"true"}}, Stdout: stdout, Stderr: &bytes.Buffer{}, LogEncoding: "base64",
	})
	// Then: one follow, then the paged read, which ends where its cursors repeat.
	require.NoError(t, err)
	require.Equal(t, tbgen.ReasonExited, *result.Exit.Reason)
	require.Equal(t, 1, follows)
	require.Equal(t, 2, pages)
	require.Equal(t, "xyy", stdout.String())
}

// streamProcessServer answers the create with a process still running, every
// follow with follow, and page reads with pages, and counts the follows.
func streamProcessServer(t *testing.T, follow func(w http.ResponseWriter, r *http.Request, cursor string), pages *pagedLog) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var follows atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/processes":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"proc","state":"running","kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","logs":{"frames":[],"nextCursor":"c0","truncatedHead":false,"eof":false}}`))
		case r.URL.Path == "/processes/proc/logs" && r.URL.Query().Get("follow") == "true":
			if follows.Add(1) > 50 {
				// Still resuming: fail the run instead of hanging the test.
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			follow(w, r, r.URL.Query().Get("cursor"))
		case r.URL.Path == "/processes/proc/logs":
			pages.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &follows
}

const sseExited = "event: state\ndata: {\"cursor\":\"s\",\"state\":\"terminal\",\"reason\":\"exited\",\"exitCode\":0}\n\n"

func sseFrame(cursor, base64Data string) string {
	return "event: log\nid: " + cursor + "\ndata: {\"cursor\":\"" + cursor + "\",\"channel\":\"stdout\",\"data\":\"" + base64Data + "\",\"timestamp\":1}\n\n"
}

func TestStreamProcess_pagesInsteadOfResumingAStreamThatReportedTheEnd(t *testing.T) {
	for _, entry := range []struct {
		name string
		next func(string) string
	}{{"new cursor on every resume", newCursorEveryPage}, {"resumes cycle", cycleCursors("c1", "c2")}} {
		t.Run(entry.name, func(t *testing.T) {
			// Given: a process still running at create; its stream reports the
			// end, sends one frame and drops without eof; the pages after it cycle.
			pages := &pagedLog{t: t, next: cycleCursors("p1", "p2"), data: "eQ=="}
			srv, follows := streamProcessServer(t, func(w http.ResponseWriter, _ *http.Request, cursor string) {
				_, _ = w.Write([]byte(sseExited + sseFrame(entry.next(cursor), "eA==")))
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}, pages)
			stdout := &bytes.Buffer{}
			// When
			result, err := newToolboxClient(srv).StreamProcess(t.Context(), StreamProcessOptions{
				Request: tbgen.CreateProcessRequest{Argv: &[]string{"true"}}, Stdout: stdout, Stderr: &bytes.Buffer{}, LogEncoding: "base64",
			})
			// Then: one follow, then the paged read, which ends where its cursors repeat.
			require.NoError(t, err)
			require.Equal(t, tbgen.ReasonExited, *result.Exit.Reason)
			require.Equal(t, int32(1), follows.Load())
			require.Len(t, pages.cursors(), 3)
			require.Equal(t, "xyyy", stdout.String())
		})
	}
}

func TestStreamProcess_closesAStreamStillOpenAfterTheEnd(t *testing.T) {
	for name, beat := range map[string]string{"heartbeats": ": heartbeat\n\n", "frames": sseFrame("c9", "eg==")} {
		t.Run(name, func(t *testing.T) {
			// Given: a stream that reports the end and stays open, sending beat
			// every 10 ms, and a grace of 100 ms.
			oldGrace := processFollowAfterEndGrace
			processFollowAfterEndGrace = 100 * time.Millisecond
			t.Cleanup(func() { processFollowAfterEndGrace = oldGrace })
			pages := &pagedLog{t: t, next: cycleCursors("p1"), data: "eQ=="}
			srv, follows := streamProcessServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				_, _ = w.Write([]byte(sseExited + sseFrame("c1", "eA==")))
				w.(http.Flusher).Flush()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-r.Context().Done():
						return
					case <-ticker.C:
					}
					if _, err := w.Write([]byte(beat)); err != nil {
						return
					}
					w.(http.Flusher).Flush()
				}
			}, pages)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			// When
			result, err := newToolboxClient(srv).StreamProcess(ctx, StreamProcessOptions{
				Request: tbgen.CreateProcessRequest{Argv: &[]string{"true"}}, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, LogEncoding: "base64",
			})
			// Then: the stream is closed after the grace and the rest is read by pages.
			require.NoError(t, err)
			require.Equal(t, tbgen.ReasonExited, *result.Exit.Reason)
			require.Equal(t, int32(1), follows.Load())
			require.NotEmpty(t, pages.cursors())
		})
	}
}

func TestStreamProcess_aTransferHasNoByteCeiling(t *testing.T) {
	for _, transfer := range []bool{true, false} {
		t.Run("transfer="+strconv.FormatBool(transfer), func(t *testing.T) {
			// Given: a 4-byte ceiling; the stream reports the end and drops; the
			// pages after it carry 2 decoded bytes each, 6 in all.
			setProcessLogCeiling(t, 4096, 4)
			pages := &pagedLog{t: t, next: cycleCursors("p1", "p2"), data: "ZXg="}
			srv, _ := streamProcessServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				_, _ = w.Write([]byte(sseExited))
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}, pages)
			stdout := &bytes.Buffer{}
			// When
			_, err := newToolboxClient(srv).StreamProcess(t.Context(), StreamProcessOptions{
				Request: tbgen.CreateProcessRequest{Argv: &[]string{"tar", "-cf", "-", "."}}, Stdout: stdout, Stderr: &bytes.Buffer{},
				LogEncoding: "base64", Transfer: transfer,
			})
			// Then: a transfer is written whole; a log stops at the ceiling.
			if transfer {
				require.NoError(t, err)
				require.Equal(t, "exexex", stdout.String())
				return
			}
			require.ErrorIs(t, err, ErrProcessLogTooLong)
			require.Equal(t, "exex", stdout.String())
		})
	}
}

// blockedWriter holds its first write until release is closed, then fails it
// with an error of its own that wraps context.Canceled.
type blockedWriter struct{ release <-chan struct{} }

func (w blockedWriter) Write([]byte) (int, error) {
	<-w.release
	return 0, fmt.Errorf("writer gave up: %w", context.Canceled)
}

func TestStreamProcess_returnsTheWritersOwnErrorWhenTheGraceRunsOutMeanwhile(t *testing.T) {
	// Given: the stream reports the end and sends a frame; writing it lasts
	// until the grace has closed the stream, then fails.
	oldGrace := processFollowAfterEndGrace
	processFollowAfterEndGrace = 50 * time.Millisecond
	t.Cleanup(func() { processFollowAfterEndGrace = oldGrace })
	closed := make(chan struct{})
	var closeOnce sync.Once
	pages := &pagedLog{t: t, next: cycleCursors("p1"), data: "eQ=="}
	srv, _ := streamProcessServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		_, _ = w.Write([]byte(sseExited + sseFrame("c1", "eA==")))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		closeOnce.Do(func() { close(closed) })
	}, pages)
	// When
	_, err := newToolboxClient(srv).StreamProcess(t.Context(), StreamProcessOptions{
		Request: tbgen.CreateProcessRequest{Argv: &[]string{"true"}}, Stdout: blockedWriter{release: closed}, Stderr: &bytes.Buffer{},
		LogEncoding: "base64",
	})
	// Then: the writer's error is returned, not replaced by the paged read.
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "writer gave up")
	require.Empty(t, pages.cursors())
}
