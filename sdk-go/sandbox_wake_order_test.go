// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lateWakeBody is an unversioned 202 that reports a pending start.
const lateWakeBody = `{"id":"sbx","status":"stopped","start_pending":true,"start_timeout_at":"` + wakeDeadline + `"}`

func queueTimedOutHandle(sandbox *Sandbox) {
	sandbox.mu.Lock()
	defer sandbox.mu.Unlock()
	sandbox.info.LastError, sandbox.info.RawLastError = SandboxLastErrorQueueTimeout, "QUEUE_TIMEOUT"
}

func TestStart_whenItsUnversioned202ArrivesAfterAStopSentLater_leavesTheStopsFields(t *testing.T) {
	// Given a start whose 202 is held back until a stop sent after it has
	// been accepted.
	arrived, release := make(chan struct{}), make(chan struct{})
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
			close(arrived)
			<-release
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, err := w.Write([]byte(lateWakeBody))
			assert.NoError(t, err)
		},
		"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, err := w.Write([]byte(`{"id":"sbx","status":"stopped"}`))
			assert.NoError(t, err)
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	queueTimedOutHandle(sandbox)
	started := make(chan error, 1)
	go func() { started <- sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}) }()
	<-arrived
	require.NoError(t, sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}))

	// When the start's 202 arrives.
	close(release)
	require.NoError(t, <-started)

	// Then the stop cancelled that start: nothing is pending, and the last
	// error is as it was.
	info := sandbox.Info()
	require.False(t, info.StartPending)
	require.True(t, info.StartTimeoutAt.IsZero())
	require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
	require.Equal(t, "QUEUE_TIMEOUT", info.RawLastError)
}

func TestStart_whenSentAfterAStop_itsUnversioned202Applies(t *testing.T) {
	// Given a stop, then a start whose 202 carries no version.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, err := w.Write([]byte(`{"id":"sbx","status":"stopped"}`))
			assert.NoError(t, err)
		},
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, err := w.Write([]byte(lateWakeBody))
			assert.NoError(t, err)
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	queueTimedOutHandle(sandbox)
	require.NoError(t, sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}))

	// When
	require.NoError(t, sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}))

	// Then the start's fields reach the handle.
	info := sandbox.Info()
	require.True(t, info.StartPending)
	require.Equal(t, wakeDeadline, info.StartTimeoutAt.Format(time.RFC3339))
	require.Empty(t, info.LastError)
	require.Empty(t, info.RawLastError)
}

func TestClearPendingStart_countsOnlyWakesSentAfterTheStop(t *testing.T) {
	for name, test := range map[string]struct {
		wakeFirst bool
		pending   bool
	}{
		// A wake sent before the stop was cancelled by it, however late its
		// unversioned 202 arrives.
		"wake sent before the stop": {wakeFirst: true, pending: false},
		// A wake sent after the stop stands.
		"wake sent after the stop": {wakeFirst: false, pending: true},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a wake and a stop, sent in either order.
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
			w, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			if test.wakeFirst {
				w.submitted = sandbox.noteSubmission(false)
				sandbox.noteSubmission(true)
			} else {
				sandbox.noteSubmission(true)
				w.submitted = sandbox.noteSubmission(false)
			}
			_, mark := sandbox.stopAccepted([]byte(`{"id":"sbx","status":"stopped"}`))

			// When the wake's unversioned 202 arrives during the stop's
			// wait, whose end clears the pending start.
			w.fenceWake([]byte(lateWakeBody))
			sandbox.clearPendingStart(mark)

			// Then
			require.Equal(t, test.pending, sandbox.Info().StartPending)
		})
	}
}
