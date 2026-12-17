// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const interpreterContextEnded = `interpreter context "ctx" has ended: its kernel exited and its state is lost; ` +
	"delete it and create a new one"

func TestRunCode_whenQueuedInContextThatEnded(t *testing.T) {
	for _, reason := range []string{interpreterContextEnded, "session ctx was deleted"} {
		t.Run(reason, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, interpreterSetupFailedRoutes(t, []any{
				map[string]any{
					"cursor": "1", "timestamp": 1, "channel": "setup", "data": "code run failed: " + reason + "\n",
				},
			}))
			bound, err := interpreterTestSandbox(t, fake).Interpreter().ConnectContext("ctx", "python")
			require.NoError(t, err)
			// When
			result, err := bound.Run(t.Context(), "print(1)", nil)
			// Then
			require.ErrorIs(t, err, ErrSessionEnded)
			require.ErrorIs(t, err, ErrGone)
			require.NotErrorIs(t, err, ErrKernelUnavailable)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, SourceSDK, sdkErr.Source)
			require.Equal(t, http.StatusGone, sdkErr.StatusCode)
			require.Contains(t, sdkErr.Message, reason)
			require.Contains(t, sdkErr.Message, "process p")
			require.Equal(t, ProcessReasonFailed, result.Process.Reason)
		})
	}
}

func TestRunCode_whenOnlyAnEarlierSetupLineMentionsAnEndedContext(t *testing.T) {
	// Given
	fake := newFakeServer(t, interpreterSetupFailedRoutes(t, []any{
		map[string]any{"cursor": "1", "timestamp": 1, "channel": "setup", "data": "note: " + interpreterContextEnded + "\n"},
		map[string]any{
			"cursor": "2", "timestamp": 2, "channel": "setup", "data": "code run failed: " + interpreterInstallFailure + "\n",
		},
	}))
	sandbox := interpreterTestSandbox(t, fake)
	// When
	_, err := sandbox.RunCode(t.Context(), "print(1)", nil)
	// Then
	require.ErrorIs(t, err, ErrKernelUnavailable)
}

func TestRunCode_whenIsolatedSetsCwdOnItsContext(t *testing.T) {
	// Given
	routes := interpreterRunRoutes(t)
	routes["POST /sessions"] = jsonHandler(t, map[string]any{"id": "chosen", "kernel": "python"})
	routes["DELETE /sessions/chosen"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	fake := newFakeServer(t, routes)
	sandbox := interpreterTestSandbox(t, fake)
	// When
	_, err := sandbox.RunCode(t.Context(), "1", &RunCodeOptions{Isolated: true, Cwd: "/work"})
	// Then
	require.NoError(t, err)
	requests := fake.requests()
	require.Equal(t, "/sessions", requests[0].Path)
	var session map[string]any
	require.NoError(t, json.Unmarshal(requests[0].Body, &session))
	require.Equal(t, "/work", session["cwd"])
	require.Equal(t, "/processes", requests[1].Path)
	require.JSONEq(t,
		`{"code":"1","kind":"code","language":"python","sessionId":"chosen","keepLogs":"on_exit_ttl"}`,
		string(requests[1].Body))
}

func TestInterpreterContextRun_whenCwdDiffersFromTheContexts(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /processes": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(t, w, map[string]any{
				"code": "UNSUPPORTED_OPERATION", "source": "DAYTONA_DAEMON",
				"message": "cwd on code executions is fixed when the kernel session is created; " +
					"create an explicit session for a different cwd",
			})
		},
	})
	bound, err := interpreterTestSandbox(t, fake).Interpreter().ConnectContext("ctx", "python")
	require.NoError(t, err)
	// When
	result, err := bound.Run(t.Context(), "print(1)", &InterpreterContextRunOptions{Cwd: "/elsewhere"})
	// Then
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrUnsupportedOperation)
	require.ErrorContains(t, err, "cwd on code executions is fixed")
	require.Len(t, fake.requests(), 1)
	require.JSONEq(t,
		`{"code":"print(1)","kind":"code","language":"python","sessionId":"ctx","cwd":"/elsewhere","keepLogs":"on_exit_ttl"}`,
		string(fake.requests()[0].Body))
}

func TestRunCode_whenInterruptedWaitsPastTheKernelKillGrace(t *testing.T) {
	// Given
	var submitted atomic.Bool
	routes := interpreterRunRoutes(t)
	routes["POST /processes"] = func(w http.ResponseWriter, _ *http.Request) {
		submitted.Store(true)
		writeJSON(t, w, interpreterProcessFixture("p"))
	}
	routes["POST /processes/p/signals"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	routes["GET /processes/p/wait"] = jsonHandler(t, map[string]any{"reason": "signaled", "signal": "SIGINT"})
	fake := newFakeServer(t, routes)
	sandbox := interpreterTestSandbox(t, fake)
	now := time.Now()
	sandbox.Interpreter().now = func() time.Time {
		if submitted.Load() {
			return now.Add(2 * time.Second)
		}
		return now
	}
	// When
	result, err := sandbox.RunCode(t.Context(), "while True: pass", &RunCodeOptions{Timeout: time.Second})
	// Then
	require.NoError(t, err)
	require.Equal(t, ProcessReasonSignaled, result.Process.Reason)
	requests := fake.requests()
	require.Equal(t, "/processes/p/signals", requests[1].Path)
	require.Equal(t, "/processes/p/wait", requests[2].Path)
	require.Equal(t, "15000", requests[2].Query.Get("timeoutMs"))
}

func TestRunCode_whenRefusedForACwdOrEnvItsContextDoesNotHave(t *testing.T) {
	// The shared context was created by a concurrent first run after this run
	// was submitted: the sandbox refuses it with a setup line, not a 400.
	for _, reason := range []string{
		"cwd on code executions is fixed when the kernel session is created; " +
			"create an explicit session for a different cwd",
		"env on code executions is fixed when the implicit kernel session is created; " +
			"create an explicit session for a different env",
	} {
		t.Run(reason, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, interpreterSetupFailedRoutes(t, []any{
				map[string]any{
					"cursor": "1", "timestamp": 1, "channel": "setup", "data": "code run failed: " + reason + "\n",
				},
			}))
			sandbox := interpreterTestSandbox(t, fake)
			// When
			result, err := sandbox.RunCode(t.Context(), "print(1)", &RunCodeOptions{Cwd: "/elsewhere"})
			// Then
			require.ErrorIs(t, err, ErrUnsupportedOperation)
			require.NotErrorIs(t, err, ErrKernelUnavailable)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, SourceSDK, sdkErr.Source)
			require.Equal(t, http.StatusBadRequest, sdkErr.StatusCode)
			require.Contains(t, sdkErr.Message, reason)
			require.Contains(t, sdkErr.Message, "process p")
			require.Equal(t, ProcessReasonFailed, result.Process.Reason)
		})
	}
}
