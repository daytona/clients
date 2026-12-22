// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wakeFrame is an events frame of the sandbox at a version.
func wakeFrame(raw string, version int64, pending *bool) stateObservation {
	return stateObservation{
		State: sandboxState(raw), RawState: raw, Version: float64(version),
		Wake: wakeObservation{version: version, versionKnown: true, startPending: pending},
	}
}

// wakeEventsSandbox is a sandbox whose wake the server accepts with accepted
// and whose events source sends frames. A read finds the wake still pending;
// reads counts them.
func wakeEventsSandbox(
	t *testing.T, action string, accepted map[string]any, frames ...stateObservation,
) (*Sandbox, *atomic.Int32) {
	t.Helper()
	reads := new(atomic.Int32)
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/" + action: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(accepted))
		},
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			writeJSON(t, w, wakeDetail("stopped", 5, map[string]any{"start_pending": true}))
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{frames}}
	return sandbox, reads
}

func TestWakeEvents_whenAStartTimedOutFrameArrives_returnsQueueTimeoutError(t *testing.T) {
	pending, settled := true, false
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			// Given a stale snapshot with the previous attempt's queue timeout,
			// a pending frame, then the timeout event.
			stale := wakeFrame(wake.rest, 4, &settled)
			stale.Wake.lastError, stale.Wake.lastErrorSent = "QUEUE_TIMEOUT", true
			timedOut := wakeFrame(wake.rest, 6, &settled)
			timedOut.Wake.cause = "start_timed_out"
			timedOut.Wake.lastError, timedOut.Wake.lastErrorSent = "QUEUE_TIMEOUT", true
			sandbox, reads := wakeEventsSandbox(t, wake.action, fencedAccept(wake.rest),
				stale, wakeFrame(wake.rest, 5, &pending), timedOut)
			// When
			err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then
			var queued *QueueTimeoutError
			require.ErrorAs(t, err, &queued)
			require.Equal(t, wake.action, queued.Operation)
			require.Equal(t, SandboxLastErrorQueueTimeout, sandbox.Info().LastError)
			require.False(t, sandbox.Info().StartPending)
			require.Zero(t, reads.Load())
		})
	}
}

func TestWakeEvents_whenPendingThenRunning_succeeds(t *testing.T) {
	pending, settled := true, false
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			// Given
			sandbox, reads := wakeEventsSandbox(t, wake.action, fencedAccept(wake.rest),
				wakeFrame(wake.rest, 5, &pending), wakeFrame("running", 6, &settled))
			// When
			err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then
			require.NoError(t, err)
			require.Equal(t, SandboxStateStarted, sandbox.State())
			require.False(t, sandbox.Info().StartPending)
			require.Zero(t, reads.Load())
		})
	}
}

func TestWakeEvents_whenAPendingFrameArrives_recordsItOnTheHandle(t *testing.T) {
	pending := true
	// Given a pending frame and nothing after it.
	sandbox, _ := wakeEventsSandbox(t, "start", fencedAccept("stopped"), wakeFrame("stopped", 5, &pending))
	// When the wait runs out.
	err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: 50 * time.Millisecond})
	// Then the handle says the start is pending, and so does the timeout.
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.Contains(t, err.Error(), wakeStillWaiting)
	require.True(t, sandbox.Info().StartPending)
}

func TestWakeEvents_whenRestartSeesTheRunningFromBeforeIt_ignoresIt(t *testing.T) {
	settled := false
	// Given a restart whose events source still holds the running from
	// before it, then reports the start failed.
	failed := wakeFrame("stopped", 6, &settled)
	failed.Reason = "boot failed"
	sandbox, reads := wakeEventsSandbox(t, "restart", fencedAccept("stopping"),
		wakeFrame("running", 4, &settled), failed)
	// When
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
	// Then the old running did not end the wait.
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, "boot failed", terminal.Reason)
	var queued *QueueTimeoutError
	require.NotErrorAs(t, err, &queued)
	require.Zero(t, reads.Load())
}
