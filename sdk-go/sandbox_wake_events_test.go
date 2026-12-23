// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	return wakeEventsSandboxReading(t, action, accepted,
		wakeDetail("stopped", 5, map[string]any{"start_pending": true}), frames...)
}

// wakeEventsSandboxReading is wakeEventsSandbox whose reads answer read.
func wakeEventsSandboxReading(
	t *testing.T, action string, accepted, read map[string]any, frames ...stateObservation,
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
			writeJSON(t, w, read)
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
			// a pending frame, then the timeout event, which a read confirms.
			stale := wakeFrame(wake.rest, 4, &settled)
			stale.Wake.lastError, stale.Wake.lastErrorSent = "QUEUE_TIMEOUT", true
			timedOut := wakeFrame(wake.rest, 6, &settled)
			timedOut.Wake.cause = "start_timed_out"
			timedOut.Wake.lastError, timedOut.Wake.lastErrorSent = "QUEUE_TIMEOUT", true
			sandbox, reads := wakeEventsSandboxReading(t, wake.action, fencedAccept(wake.rest),
				wakeDetail(wake.rest, 6, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}),
				stale, wakeFrame(wake.rest, 5, &pending), timedOut)
			// When
			err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then
			var queued *QueueTimeoutError
			require.ErrorAs(t, err, &queued)
			require.Equal(t, wake.action, queued.Operation)
			require.Equal(t, SandboxLastErrorQueueTimeout, sandbox.Info().LastError)
			require.False(t, sandbox.Info().StartPending)
			require.Equal(t, int32(1), reads.Load())
		})
	}
}

func TestWakeEvents_whenAnotherCallerStartsTheSandboxAfterTheTimeoutFrame_succeeds(t *testing.T) {
	settled := false
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			// Given the queue's timeout frame, and a confirming read that finds
			// the sandbox running: another caller started it meanwhile.
			timedOut := wakeFrame(wake.rest, 6, &settled)
			timedOut.Wake.cause = "start_timed_out"
			timedOut.Wake.lastError, timedOut.Wake.lastErrorSent = "QUEUE_TIMEOUT", true
			sandbox, reads := wakeEventsSandboxReading(t, wake.action, fencedAccept(wake.rest),
				wakeDetail("running", 8, map[string]any{"start_pending": false}), timedOut)
			// When
			err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then the read, not the frame, decided.
			require.NoError(t, err)
			require.Equal(t, int32(1), reads.Load())
			require.Equal(t, SandboxStateStarted, sandbox.State())
			require.False(t, sandbox.Info().StartPending)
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
	// before it, then reports the start failed, which a read confirms.
	failed := wakeFrame("stopped", 6, &settled)
	failed.Reason = "boot failed"
	sandbox, reads := wakeEventsSandboxReading(t, "restart", fencedAccept("stopping"),
		wakeDetail("stopped", 6, map[string]any{"start_pending": false, "error": "boot failed"}),
		wakeFrame("running", 4, &settled), failed)
	// When
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
	// Then the old running did not end the wait.
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, "boot failed", terminal.Reason)
	var queued *QueueTimeoutError
	require.NotErrorAs(t, err, &queued)
	require.Equal(t, int32(1), reads.Load())
}

func TestWakeEvents_whenTheConfirmingReadFails_theTimeoutFrameStillRaises(t *testing.T) {
	for _, wake := range wakeActions() {
		for name, budget := range map[string]time.Duration{"budget": time.Minute, "wait forever": WaitForever} {
			t.Run(wake.action+"/"+name, func(t *testing.T) {
				// Given a wake accepted at version 5, the queue's timeout
				// frame, and a confirming read the server refuses with 503.
				accepted := fencedAccept(wake.rest)
				if wake.action == "restart" {
					accepted["status"] = "stopping"
				}
				reads := new(atomic.Int32)
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes/sbx/" + wake.action: func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(accepted))
					},
					"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
						reads.Add(1)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"code":"SERVICE_UNAVAILABLE","message":"busy"}`))
					},
				})
				sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
				require.NoError(t, err)
				timedOut := timedOutFrame(6)
				timedOut.State, timedOut.RawState = sandboxState(wake.rest), wake.rest
				sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{{timedOut}}}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				// When
				err = wake.call(sandbox, ctx, &LifecycleWaitOptions{Timeout: budget})
				// Then the frame itself decides, for restart's first step too
				// (which waits for stopped).
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
				require.Equal(t, int32(1), reads.Load())
				require.Equal(t, SandboxLastErrorQueueTimeout, sandbox.Info().LastError)
				require.False(t, sandbox.Info().StartPending)
			})
		}
	}
}

func TestRestart_whenATimeoutFrameQueuesBehindAnotherReport_itIsNotTheLeavingStepsTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a restart's first step (leaving started, whose targets
		// include stopped) fenced at version 5, whose events report failed at
		// 6 and, behind it, the queue's timeout at 7; every read fails with
		// 503, so the failed report's read decides nothing.
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"SERVICE_UNAVAILABLE","message":"busy"}`))
		})
		sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
			{wakeFrame("failed", 6, nil), timedOutFrame(7)},
		}}
		w, err := sandbox.newWait("restart", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		w.states = []SandboxState{
			SandboxStateStopping, SandboxStateStopped, SandboxStateQueued, SandboxStateCreating,
			SandboxStateStarting, SandboxStateStarted,
		}
		accepted, err := json.Marshal(fencedAccept("stopping"))
		require.NoError(t, err)
		w.fenceWake(accepted)
		w.deadline = time.Now().Add(time.Minute)
		w.confirmHeld = true

		// When
		err = w.run(t.Context())

		// Then the settled stopped is the wake's outcome, not the step's
		// target: the step raises the queue timeout.
		var queued *QueueTimeoutError
		require.ErrorAs(t, err, &queued)
		require.Equal(t, SandboxLastErrorQueueTimeout, sandbox.Info().LastError)
	})
}
