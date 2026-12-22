// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWakeEvents_whenARunningFrameCarriesNoWakeFields_theHandleEndsTheWake(t *testing.T) {
	pending := true
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			// Given a pending frame, then a running one without wake fields,
			// as the server sends it.
			running := stateObservation{
				State: SandboxStateStarted, RawState: "running", Version: 6,
				Wake: wakeObservation{version: 6, versionKnown: true},
			}
			sandbox, _ := wakeEventsSandbox(t, wake.action, fencedAccept(wake.rest),
				wakeFrame(wake.rest, 5, &pending), running)
			// When
			err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then
			require.NoError(t, err)
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.True(t, info.StartTimeoutAt.IsZero())
		})
	}
}

func TestWake_whenNoWait_recordsTheAcceptedWakeOnTheHandle(t *testing.T) {
	deadline, parseErr := time.Parse(time.RFC3339, wakeDeadline)
	require.NoError(t, parseErr)
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			// Given a handle that still shows the previous attempt's queue
			// timeout, and a wake the API accepts as pending.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/" + wake.action: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusAccepted)
					assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
				},
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.LastError, sandbox.info.RawLastError = SandboxLastErrorQueueTimeout, "QUEUE_TIMEOUT"
			// When
			err = wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: NoWait})
			// Then
			require.NoError(t, err)
			require.Len(t, fake.requests(), 1)
			info := sandbox.Info()
			require.True(t, info.StartPending)
			require.True(t, deadline.Equal(info.StartTimeoutAt))
			require.Empty(t, info.LastError)
			require.Empty(t, info.RawLastError)
		})
	}
}

func TestWake_whenAPlainReadDecides_noFurtherReadIsSent(t *testing.T) {
	want := map[string]int32{"start": 1, "resume": 1, "restart": 1}
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake read with plain reads (events off), each
				// answered after a second with the sandbox running.
				reads := new(atomic.Int32)
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
						return
					}
					reads.Add(1)
					time.Sleep(time.Second)
					writeJSON(t, w, wakeDetail("running", 6, nil))
				})
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				synctest.Wait()
				// Then each step read once.
				require.NoError(t, err)
				require.Equal(t, want[wake.action], reads.Load())
			})
		})
	}
}
