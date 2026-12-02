// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// execResetReader ends a follow body the way a reset connection does.
type execResetReader struct{}

func (execResetReader) Read([]byte) (int, error) { return 0, syscall.ECONNRESET }

// execResetSandbox answers the run's follow requests with the given bodies; a
// body without eof ends with a connection reset. It records each follow
// request's Last-Event-ID.
func execResetSandbox(t *testing.T, mux *http.ServeMux, bodies ...string) (*Sandbox, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var resumes []string
	sandbox := dockerTimingSandbox(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("follow") != "true" {
			return (waitTestTransport{handler: mux.ServeHTTP}).RoundTrip(r)
		}
		mu.Lock()
		index := len(resumes)
		resumes = append(resumes, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		require.Less(t, index, len(bodies), "unexpected follow request")
		var body io.Reader = strings.NewReader(bodies[index])
		if !strings.Contains(bodies[index], "event: eof") {
			body = io.MultiReader(body, execResetReader{})
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(body), Request: r,
		}, nil
	})
	return sandbox, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), resumes...)
	}
}

func TestExec_whenTheOutputStreamResets_resumesAndReportsTheResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a stream that resets after its first frame while the process runs on.
		mux := http.NewServeMux()
		mux.HandleFunc("POST /processes", jsonHandler(t, processFixture("p")))
		mux.HandleFunc("GET /processes/p/wait", jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 7}))
		sandbox, resumes := execResetSandbox(t, mux,
			"event: log\nid: 1\ndata: {\"timestamp\":1,\"channel\":\"stdout\",\"data\":\"first\"}\n\n",
			"event: log\nid: 2\ndata: {\"timestamp\":2,\"channel\":\"stdout\",\"data\":\"second\"}\n\n"+
				"event: eof\nid: 3\ndata: {}\n\n")
		var stdout bytes.Buffer
		// When running with an output writer.
		result, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Timeout: 10 * time.Minute, Stdout: &stdout})
		// Then the stream resumes after the delivered frame and the run reports the exit.
		require.NoError(t, err)
		require.Equal(t, ProcessReasonExited, result.Reason)
		require.NotNil(t, result.ExitCode)
		require.Equal(t, 7, *result.ExitCode)
		require.Equal(t, "firstsecond", result.Stdout)
		require.Equal(t, "firstsecond", stdout.String())
		require.Equal(t, []string{"", "1"}, resumes())
	})
}

func TestExec_whenEveryResumeResets_returnsTheProcessIDWithTheError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a stream that resets on every request without an event.
		mux := http.NewServeMux()
		mux.HandleFunc("POST /processes", jsonHandler(t, processFixture("p")))
		bodies := make([]string, processFollowResumes+1)
		sandbox, resumes := execResetSandbox(t, mux, bodies...)
		var stdout bytes.Buffer
		// When running with an output writer.
		result, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Stdout: &stdout})
		// Then the run gives up after the bounded resumes and keeps the process identity.
		require.ErrorIs(t, err, ErrConnection)
		require.ErrorIs(t, err, syscall.ECONNRESET)
		require.Equal(t, "p", result.ProcessID)
		require.Equal(t, ProcessReasonUnknown, result.Reason)
		require.Len(t, resumes(), processFollowResumes+1)
	})
}

func TestExec_whenResumesKeepDeliveringEvents_neverGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given more resets in a row than the resume bound, each after one frame.
		mux := http.NewServeMux()
		mux.HandleFunc("POST /processes", jsonHandler(t, processFixture("p")))
		mux.HandleFunc("GET /processes/p/wait", jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}))
		var bodies []string
		for cursor := 1; cursor <= processFollowResumes+2; cursor++ {
			bodies = append(bodies, "event: log\nid: "+string(rune('0'+cursor))+
				"\ndata: {\"timestamp\":1,\"channel\":\"stdout\",\"data\":\"x\"}\n\n")
		}
		bodies = append(bodies, "event: eof\nid: 9\ndata: {}\n\n")
		sandbox, resumes := execResetSandbox(t, mux, bodies...)
		var stdout bytes.Buffer
		// When running with an output writer.
		result, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Stdout: &stdout})
		// Then progress between resets keeps the stream alive to its end.
		require.NoError(t, err)
		require.Equal(t, ProcessReasonExited, result.Reason)
		require.Equal(t, strings.Repeat("x", processFollowResumes+2), stdout.String())
		require.Len(t, resumes(), len(bodies))
	})
}

func TestExec_whenProgressEndsInAnIdleStream_resetsTheResumeBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given resets up to the bound, then a request that delivers a frame and
		// goes quiet, then resets up to the bound again.
		mux := http.NewServeMux()
		mux.HandleFunc("POST /processes", jsonHandler(t, processFixture("p")))
		mux.HandleFunc("GET /processes/p/wait", jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}))
		bodies := make([]string, 0, 2*processFollowResumes+2)
		for range processFollowResumes {
			bodies = append(bodies, "")
		}
		bodies = append(bodies, "event: log\nid: 1\ndata: {\"timestamp\":1,\"channel\":\"stdout\",\"data\":\"x\"}\n\n")
		for range processFollowResumes {
			bodies = append(bodies, "")
		}
		bodies = append(bodies, "event: eof\nid: 2\ndata: {}\n\n")
		var mu sync.Mutex
		var resumes []string
		sandbox := dockerTimingSandbox(t, func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("follow") != "true" {
				return (waitTestTransport{handler: mux.ServeHTTP}).RoundTrip(r)
			}
			mu.Lock()
			index := len(resumes)
			resumes = append(resumes, r.Header.Get("Last-Event-ID"))
			mu.Unlock()
			require.Less(t, index, len(bodies), "unexpected follow request")
			body := io.Reader(strings.NewReader(bodies[index]))
			switch {
			case strings.Contains(bodies[index], "event: eof"):
			case strings.Contains(bodies[index], "event: log"):
				body = io.MultiReader(body, execR3CanceledReader{ctx: r.Context()})
			default:
				body = io.MultiReader(body, execResetReader{})
			}
			return &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(body), Request: r,
			}, nil
		})
		var stdout bytes.Buffer
		// When running with an output writer.
		result, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Stdout: &stdout})
		// Then the progress before the idle bound starts a fresh count.
		require.NoError(t, err)
		require.Equal(t, ProcessReasonExited, result.Reason)
		require.Equal(t, "x", stdout.String())
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, resumes, len(bodies))
	})
}

func TestExec_whenTheFollowRequestIsRefused_doesNotResume(t *testing.T) {
	// Given a follow request the toolbox answers 404.
	var follows atomic.Int32
	routes := map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, processFixture("p")),
		"GET /processes/p/logs": func(w http.ResponseWriter, _ *http.Request) {
			follows.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, err := io.WriteString(w, `{"code":"PROCESS_NOT_FOUND","message":"gone"}`)
			assert.NoError(t, err)
		},
	}
	sandbox := interpreterTestSandbox(t, newFakeServer(t, routes))
	// When running with an output writer.
	result, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Stdout: io.Discard})
	// Then the answer is returned at once.
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, "p", result.ProcessID)
	require.Equal(t, int32(1), follows.Load())
}

func TestRunCode_whenTheOutputStreamResets_resumesFromTheLastCursor(t *testing.T) {
	// Given an interpreter stream whose first connection is reset after one frame.
	var follows atomic.Int32
	var mu sync.Mutex
	var resumes []string
	routes := interpreterRunRoutes(t)
	routes["GET /processes/p/logs"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("follow") != "true" {
			writeJSON(t, w, interpreterEmptyLogs())
			return
		}
		mu.Lock()
		resumes = append(resumes, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		if follows.Add(1) == 1 {
			interpreterSSE(t, w, "event: log\nid: 1\ndata: "+`{"timestamp":1,"channel":"stdout","data":"first"}`+"\n\n")
			assert.NoError(t, http.NewResponseController(w).Flush())
			panic(http.ErrAbortHandler)
		}
		interpreterSSE(t, w, "event: log\nid: 2\ndata: "+`{"timestamp":2,"channel":"stdout","data":"second"}`+"\n\n"+
			"event: eof\nid: 3\ndata: {}\n\n")
	}
	sandbox := interpreterTestSandbox(t, newFakeServer(t, routes))
	var stdout bytes.Buffer
	// When running code with an output writer.
	result, err := sandbox.RunCode(t.Context(), "1", &RunCodeOptions{Stdout: &stdout})
	// Then the output is complete and the run reports the exit.
	require.NoError(t, err)
	require.Equal(t, ProcessReasonExited, result.Process.Reason)
	require.Equal(t, "firstsecond", result.Logs.Stdout)
	require.Equal(t, "firstsecond", stdout.String())
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"", "1"}, resumes)
}

// execStatusSandbox answers the first follow request with status (and
// headers), and later ones with a complete stream.
func execStatusSandbox(t *testing.T, status int, code string, header http.Header) (*Sandbox, func() []time.Duration) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /processes", jsonHandler(t, processFixture("p")))
	mux.HandleFunc("GET /processes/p/wait", jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}))
	var mu sync.Mutex
	var at []time.Duration
	started := time.Now()
	sandbox := dockerTimingSandbox(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("follow") != "true" {
			return (waitTestTransport{handler: mux.ServeHTTP}).RoundTrip(r)
		}
		mu.Lock()
		first := len(at) == 0
		at = append(at, time.Since(started))
		mu.Unlock()
		if !first {
			return &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("event: eof\nid: 1\ndata: {}\n\n")), Request: r,
			}, nil
		}
		headers := http.Header{"Content-Type": {"application/json"}}
		for name, values := range header {
			headers[name] = values
		}
		return &http.Response{
			StatusCode: status, Header: headers, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"code":"` + code + `","message":"m"}`)),
		}, nil
	})
	return sandbox, func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Duration(nil), at...)
	}
}

func TestExec_whenTheFollowRequestAnswersAStatus_resumesOnlyRetryableOnes(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  int
		code    string
		resumed bool
	}{
		{"429", http.StatusTooManyRequests, "TOO_MANY_REQUESTS", true},
		{"429 limit exceeded", http.StatusTooManyRequests, CodeLimitExceeded, false},
		{"502", http.StatusBadGateway, "BAD_GATEWAY", true},
		{"503", http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", true},
		{"501", http.StatusNotImplemented, "NOT_IMPLEMENTED", false},
		{"404", http.StatusNotFound, "PROCESS_NOT_FOUND", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a follow request answered with the status.
				sandbox, follows := execStatusSandbox(t, test.status, test.code, nil)
				// When running with an output writer.
				result, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Stdout: io.Discard})
				// Then only a retryable status is resumed.
				if test.resumed {
					require.NoError(t, err)
					require.Equal(t, ProcessReasonExited, result.Reason)
					require.Len(t, follows(), 2)
					return
				}
				require.Error(t, err)
				require.Equal(t, "p", result.ProcessID)
				require.Len(t, follows(), 1)
			})
		})
	}
}

func TestExec_whenTheFollowRequestGivesARetryHint_waitsForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a 503 with a three-second retry hint.
		sandbox, follows := execStatusSandbox(t, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE",
			http.Header{"Retry-After": {"3"}})
		// When running with an output writer.
		_, err := sandbox.Exec(t.Context(), "command", &ExecOptions{Stdout: io.Discard})
		// Then the resume waits for the hint.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{0, 3 * time.Second}, follows())
	})
}

func TestExec_whenTheCallerCancelsDuringAResumePause_returnsTheCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a 503 with a long retry hint.
		sandbox, follows := execStatusSandbox(t, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE",
			http.Header{"Retry-After": {"30"}})
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		started := time.Now()
		// When the caller cancels during the pause.
		result, err := sandbox.Exec(ctx, "command", &ExecOptions{Stdout: io.Discard})
		// Then the cancellation returns at once with the process identity.
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, "p", result.ProcessID)
		require.Equal(t, time.Second, time.Since(started))
		require.Len(t, follows(), 1)
	})
}
