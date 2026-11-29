// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restartServer answers POST /restart and then each read with the next of
// statuses, repeating the last one.
func restartServer(t *testing.T, statuses ...string) *fakeServer {
	t.Helper()
	var mu sync.Mutex
	reads := 0
	return newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			status := statuses[min(reads, len(statuses)-1)]
			reads++
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = status
			writeJSON(t, w, detail)
		},
	})
}

func TestRestart_whenTheFirstReadStillShowsRunning_waitsForTheRestart(t *testing.T) {
	// Given: the first read shows the state before the restart.
	fake := restartServer(t, "running", "stopping", "stopped", "booting", "running")
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	requests := fake.requests()
	require.Len(t, requests, 6)
	require.Equal(t, "/sandboxes/sbx/restart", requests[0].Path)
	// Until the start has begun the reads hold nothing: a long poll for
	// running could be answered by the running the restart begins in.
	for _, request := range requests[1:5] {
		require.Empty(t, request.Query.Get("wait"))
	}
	require.Equal(t, "running", requests[5].Query.Get("wait"))
}

func TestRestart_whenTheStartIsSeenWithoutTheStop_completes(t *testing.T) {
	fake := restartServer(t, "assigned", "running")
	client := newTestClient(t, fake.Server)
	require.NoError(t, client.Restart(t.Context(), "sbx", nil))
	require.Len(t, fake.requests(), 3)
}

func TestRestart_whenTheStartEndsStopped_returnsTerminalState(t *testing.T) {
	fake := restartServer(t, "stopping", "booting", "stopped")
	client := newTestClient(t, fake.Server)
	err := client.Restart(t.Context(), "sbx", nil)
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, SandboxStateStopped, terminal.State)
}

func TestRestart_whenTheSandboxNeverLeavesRunning_timesOut(t *testing.T) {
	fake := restartServer(t, "running")
	client := newTestClient(t, fake.Server)
	err := client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: 500 * time.Millisecond})
	require.ErrorIs(t, err, ErrRequestTimeout)
}

func TestRestart_whenNoWait_sendsOnlyTheRequest(t *testing.T) {
	fake := restartServer(t, "stopping")
	client := newTestClient(t, fake.Server)
	require.NoError(t, client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: NoWait}))
	require.Len(t, fake.requests(), 1)
}

func TestRestart_whenRefused_returnsTypedError(t *testing.T) {
	for _, test := range []struct {
		status   int
		code     string
		sentinel error
	}{
		{409, "NOT_SUPPORTED_FOR_CLASS", ErrNotSupportedForClass},
		{409, "CONFLICT", ErrConflict},
		{402, "ORG_SUSPENDED", ErrOrgSuspended},
	} {
		t.Run(test.code, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/restart": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(test.status)
					_, err := w.Write([]byte(`{"code":"` + test.code + `","message":"refused","source":"DAYTONA_API"}`))
					assert.NoError(t, err)
				},
			})
			client := newTestClient(t, fake.Server)
			err := client.Restart(t.Context(), "sbx", nil)
			require.ErrorIs(t, err, test.sentinel)
			var sdkError *Error
			require.ErrorAs(t, err, &sdkError)
			require.Equal(t, test.code, sdkError.Code)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestRestart_whenInvalid_rejectsBeforeRequests(t *testing.T) {
	fake := newFakeServer(t, nil)
	client := newTestClient(t, fake.Server)
	require.ErrorIs(t, client.Restart(t.Context(), "..", nil), ErrBadRequest)
	require.ErrorIs(t, client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: -2 * time.Hour}), ErrBadRequest)
	require.Empty(t, fake.requests())
}
