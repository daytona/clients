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
			sandbox, reads := wakeEventsSandbox(t, wake.action, fencedAccept(wake.rest),
				wakeFrame(wake.rest, 5, &pending), running)
			// When
			err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then
			require.NoError(t, err)
			require.Zero(t, reads.Load())
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.True(t, info.StartTimeoutAt.IsZero())
		})
	}
}

func TestObserveWakeFrame_whenStartedSaysPending_endsTheWake(t *testing.T) {
	// Given a handle with a pending wake, and a started frame that still
	// carries start_pending true.
	pending := true
	info := SandboxInfo{StartPending: true, StartTimeoutAt: time.Unix(100, 0)}
	frame := wakeFrame("running", 6, &pending)
	// When
	observeWakeFrame(&info, frame)
	// Then
	require.False(t, info.StartPending)
	require.True(t, info.StartTimeoutAt.IsZero())
}

func TestRestart_whenTheAnswerHasNoStatus_leavesTheHandleAsItWas(t *testing.T) {
	// Given a handle with an earlier queue timeout, and a restart answer with
	// wake fields but no status.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"id": "sbx", "version": 5, "start_pending": true, "start_timeout_at": wakeDeadline,
			}))
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.info.LastError, sandbox.info.RawLastError = SandboxLastErrorQueueTimeout, "QUEUE_TIMEOUT"
	before := sandbox.Info()
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
	require.Len(t, fake.requests(), 1)
	require.Equal(t, before, sandbox.Info())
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

func TestWake_whenABatchedItemDecides_noFurtherReadIsSent(t *testing.T) {
	want := map[string]int32{"start": 1, "resume": 1, "restart": 1}
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake read in batches (events off), each read
				// answered after a second with the sandbox running, its item
				// carrying the wake fields.
				reads := new(atomic.Int32)
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
						return
					}
					reads.Add(1)
					assert.Equal(t, "/sandboxes/batch-wait", r.URL.Path)
					time.Sleep(time.Second)
					item := wakeDetail("running", 6, map[string]any{"start_pending": false})
					writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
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
