// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type killTest struct {
	t         *testing.T
	daemon    *sandboxtest.Daemon
	transport sandboxtools.Daemon
	state     *sandboxtools.State
}

type killTestInput struct {
	ProcessID string `json:"process_id"`
	Force     bool   `json:"force"`
}

type killTestOutput struct {
	ProcessID string `json:"process_id"`
	Status    string `json:"status"`
	ExitCode  *int   `json:"exit_code"`
	SessionID string `json:"session_id"`
	Note      string `json:"note"`
}

type killTestSignal struct {
	Signal          string `json:"signal"`
	EscalateTo      string `json:"escalateTo"`
	EscalateAfterMS *int   `json:"escalateAfterMs"`
}

func newKillTest(t *testing.T) *killTest {
	t.Helper()
	daemon := sandboxtest.New(t)
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	return &killTest{t: t, daemon: daemon, transport: daemon, state: state}
}

func (h *killTest) run(ctx context.Context, input killTestInput) sandboxtools.Result {
	h.t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(h.t, err)
	result := sandboxtools.Run(ctx, h.state, sandboxtools.Env{
		SandboxID: "sandbox", Daemon: h.transport, OS: sandboxtools.OSLinux, Grant: sandboxtools.Grant{Exec: true},
	}, "sandbox_process_kill", raw, nil)
	h.t.Cleanup(result.Release)
	return result
}

func (h *killTest) output(result sandboxtools.Result) killTestOutput {
	h.t.Helper()
	require.False(h.t, result.Tool.IsError, "%+v", result.Tool)
	raw, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(h.t, err)
	var output killTestOutput
	require.NoError(h.t, json.Unmarshal(raw, &output))
	return output
}

func (h *killTest) signals() *[]killTestSignal {
	signals := new([]killTestSignal)
	h.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		if req.Method == http.MethodPost {
			body, err := io.ReadAll(req.Body)
			require.NoError(h.t, err)
			require.NoError(h.t, req.Body.Close())
			req.Body = io.NopCloser(bytes.NewReader(body))
			var signal killTestSignal
			require.NoError(h.t, json.Unmarshal(body, &signal))
			*signals = append(*signals, signal)
		}
		return nil
	})
	return signals
}

func TestProcessKill_whenKindAndForceSelectSignal(t *testing.T) {
	for _, tc := range []struct {
		name, kind, signal string
		force              bool
	}{
		{name: "graceful", kind: "exec", signal: "SIGTERM"},
		{name: "forced", kind: "exec", signal: "SIGKILL", force: true},
		{name: "code", kind: "code", signal: "SIGINT"},
		{name: "forced code", kind: "code", signal: "SIGINT", force: true},
		{name: "pty", kind: "pty", signal: "SIGTERM"},
		{name: "session", kind: "session", signal: "SIGTERM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			h := newKillTest(t)
			id := h.daemon.PutProcess(sandboxtest.Process{Kind: tc.kind, SessionID: "session-1"})
			signals := h.signals()
			// When
			result := h.run(t.Context(), killTestInput{ProcessID: id, Force: tc.force})
			// Then
			output := h.output(result)
			require.Equal(t, "signaled", output.Status)
			require.Nil(t, output.ExitCode)
			require.Equal(t, "session-1", output.SessionID)
			require.True(t, result.Delivered)
			require.Len(t, *signals, 1)
			signal := (*signals)[0]
			require.Equal(t, tc.signal, signal.Signal)
			if tc.signal == "SIGTERM" {
				require.Equal(t, "SIGKILL", signal.EscalateTo)
				require.NotNil(t, signal.EscalateAfterMS)
				require.Equal(t, 10000, *signal.EscalateAfterMS)
			} else {
				require.Empty(t, signal.EscalateTo)
				require.Nil(t, signal.EscalateAfterMS)
			}
			requests := h.daemon.Requests()
			require.Equal(t, http.MethodGet, requests[0].Method)
			require.Equal(t, "/processes/"+id, requests[0].Path)
			require.Equal(t, "/processes/"+id+"/wait", requests[2].Path)
			require.NotEqual(t, "0", requests[2].Query.Get("timeoutMs"))
			require.Equal(t, "/processes/"+id, requests[3].Path)
		})
	}
}

func TestProcessKill_whenProcessIsAlreadyTerminalDoesNotSignal(t *testing.T) {
	// Given
	h := newKillTest(t)
	code := int32(7)
	id := h.daemon.PutProcess(sandboxtest.Process{State: "terminal", ExitCode: &code})
	signals := h.signals()
	// When
	result := h.run(t.Context(), killTestInput{ProcessID: id})
	// Then
	output := h.output(result)
	require.Equal(t, "exited", output.Status)
	require.NotNil(t, output.ExitCode)
	require.Equal(t, 7, *output.ExitCode)
	require.Empty(t, *signals)
	require.False(t, result.Delivered)
}

func TestProcessKill_whenProcessExitsBeforeSignalTreatsConflictAsSuccess(t *testing.T) {
	// Given
	h := newKillTest(t)
	id := h.daemon.PutProcess(sandboxtest.Process{})
	h.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		if req.Method == http.MethodPost {
			h.daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
		}
		return nil
	})
	// When
	result := h.run(t.Context(), killTestInput{ProcessID: id})
	// Then
	require.Equal(t, "exited", h.output(result).Status)
	require.True(t, result.Delivered)
}

func TestProcessKill_whenCodeIsStartingOrQueuedPreservesGuestError(t *testing.T) {
	for _, session := range []string{"", "kernel-1"} {
		t.Run(session, func(t *testing.T) {
			// Given
			h := newKillTest(t)
			id := h.daemon.PutProcess(sandboxtest.Process{Kind: "code", State: "starting", SessionID: session})
			signals := h.signals()
			// When
			result := h.run(t.Context(), killTestInput{ProcessID: id, Force: true})
			// Then
			require.True(t, result.Tool.IsError)
			require.Empty(t, result.Code)
			require.Empty(t, result.Tool.Meta)
			require.Len(t, *signals, 1)
			require.Equal(t, "SIGINT", (*signals)[0].Signal)
		})
	}
}

func TestProcessKill_whenIdentifierIsInvalidMakesNoRequest(t *testing.T) {
	for _, id := range []string{".", "..", "a/b", "a?b", "a\nb"} {
		t.Run(id, func(t *testing.T) {
			// Given
			h := newKillTest(t)
			// When
			result := h.run(t.Context(), killTestInput{ProcessID: id})
			// Then
			require.Equal(t, "BAD_REQUEST", result.Code)
			require.Empty(t, h.daemon.Requests())
		})
	}
}

func TestProcessKill_whenOnlyReserveRemainsSkipsWait(t *testing.T) {
	// Given
	h := newKillTest(t)
	id := h.daemon.PutProcess(sandboxtest.Process{})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	// When
	result := h.run(ctx, killTestInput{ProcessID: id})
	// Then
	require.Equal(t, "signaled", h.output(result).Status)
	for _, request := range h.daemon.Requests() {
		require.NotEqual(t, "/processes/"+id+"/wait", request.Path)
	}
}
