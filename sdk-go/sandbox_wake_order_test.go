// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"sync/atomic"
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
			var stopSubmitted uint64
			if test.wakeFirst {
				w.submitted = sandbox.noteSubmission()
				stopSubmitted = sandbox.noteSubmission()
			} else {
				stopSubmitted = sandbox.noteSubmission()
				w.submitted = sandbox.noteSubmission()
			}
			_, mark := sandbox.stopAccepted([]byte(`{"id":"sbx","status":"stopped"}`), stopSubmitted)

			// When the wake's unversioned 202 arrives during the stop's
			// wait, whose end clears the pending start.
			w.fenceWake([]byte(lateWakeBody))
			sandbox.clearPendingStart(mark)

			// Then
			require.Equal(t, test.pending, sandbox.Info().StartPending)
		})
	}
}

func TestStart_whenAStopSentLaterIsRefused_itsUnversioned202Applies(t *testing.T) {
	// Given a start whose 202 is held back until a stop sent after it has
	// been refused.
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
			w.WriteHeader(http.StatusConflict)
			_, err := w.Write([]byte(`{"code":"CONFLICT","message":"sandbox is transitioning"}`))
			assert.NoError(t, err)
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	started := make(chan error, 1)
	go func() { started <- sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}) }()
	<-arrived
	require.ErrorIs(t, sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}), ErrConflict)

	// When the start's 202 arrives.
	close(release)
	require.NoError(t, <-started)

	// Then the refused stop cancelled nothing: the start is pending.
	info := sandbox.Info()
	require.True(t, info.StartPending)
	require.Equal(t, wakeDeadline, info.StartTimeoutAt.Format(time.RFC3339))
}

func TestStart_whenAStopIsAcceptedBetweenCapacityRetries_theRetrysUnversioned202Applies(t *testing.T) {
	// Given a start refused for capacity once, a stop accepted while that
	// refusal is answered, and the start's retry accepted without a version.
	var sandbox *Sandbox
	var attempts atomic.Int32
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if attempts.Add(1) == 1 {
				assert.NoError(t, sandbox.Stop(r.Context(), &LifecycleWaitOptions{Timeout: NoWait}))
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, err := w.Write([]byte(`{"code":"NO_CAPACITY","message":"no capacity"}`))
				assert.NoError(t, err)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, err := w.Write([]byte(`{"id":"sbx","status":"stopped","version":0,"start_pending":true,"start_timeout_at":"` + wakeDeadline + `"}`))
			assert.NoError(t, err)
		},
		"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, err := w.Write([]byte(`{"id":"sbx","status":"stopped"}`))
			assert.NoError(t, err)
		},
	})
	var err error
	sandbox, err = newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	w, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)

	// When the start is submitted, as Start submits it.
	accepted, _, err := sandbox.submitWake(t.Context(), w, apiRequest{Method: http.MethodPost, Path: w.path + "/start"}, nil, time.Minute)
	require.NoError(t, err)
	w.fenceWake(accepted)

	// Then the retry was sent after the stop, which did not cancel it.
	require.Equal(t, int32(2), attempts.Load())
	info := sandbox.Info()
	require.True(t, info.StartPending)
	require.Equal(t, wakeDeadline, info.StartTimeoutAt.Format(time.RFC3339))
}

func TestFenceWake_whenItsVersionIsBelowAnObservedOne_armsTheFenceButLeavesTheFields(t *testing.T) {
	// Given a start sent, then an unversioned stop accepted, whose wait read
	// the sandbox at rest at version 6 with nothing pending.
	served := sandboxFixture("sbx")
	served["status"], served["version"], served["start_pending"] = "stopped", 6, false
	sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, served) })
	start, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	start.submitted = sandbox.noteSubmission()
	sandbox.stopAccepted([]byte(`{"id":"sbx","status":"stopped"}`), sandbox.noteSubmission())
	require.NoError(t, sandbox.Refresh(t.Context()))

	// When the start's 202, accepted at version 5, arrives late.
	start.fenceWake([]byte(`{"id":"sbx","status":"stopped","version":5,"start_pending":true,"start_timeout_at":"` + wakeDeadline + `"}`))

	// Then the start's own wait is fenced at its version, and the handle
	// keeps what version 6 showed.
	require.NotNil(t, start.wake)
	require.Equal(t, int64(5), start.wake.version)
	info := sandbox.Info()
	require.False(t, info.StartPending)
	require.True(t, info.StartTimeoutAt.IsZero())
}
