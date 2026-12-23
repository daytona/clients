// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// timedOutFrame is a stopped frame saying the wake timed out in the queue.
func timedOutFrame(version int64) stateObservation {
	settled := false
	frame := wakeFrame("stopped", version, &settled)
	frame.Wake.cause = "start_timed_out"
	frame.Wake.lastError, frame.Wake.lastErrorSent = "QUEUE_TIMEOUT", true
	return frame
}

// requireWakeStillPending checks the handle kept the accepted wake.
func requireWakeStillPending(t *testing.T, sandbox *Sandbox, err error) {
	t.Helper()
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.Contains(t, err.Error(), wakeStillWaiting)
	info := sandbox.Info()
	require.True(t, info.StartPending)
	require.Empty(t, info.LastError)
	require.Empty(t, info.RawLastError)
}

func TestWakeEvents_whenAHeldFrameShowsTheWakeSettled_aReadConfirmsItFirst(t *testing.T) {
	for name, test := range map[string]struct {
		read  map[string]any
		check func(t *testing.T, sandbox *Sandbox, err error)
	}{
		"contradicted, succeeds": {
			read: wakeDetail("running", 7, map[string]any{"start_pending": false}),
			check: func(t *testing.T, sandbox *Sandbox, err error) {
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
			},
		},
		"confirmed, raises it": {
			read: wakeDetail("stopped", 7, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}),
			check: func(t *testing.T, _ *Sandbox, err error) {
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a start whose events source holds a queue timeout at or
			// above the fence.
			held := timedOutFrame(6)
			held.Held = true
			sandbox, reads := wakeEventsSandboxReading(t, "start", fencedAccept("stopped"), test.read, held)
			source, ok := sandbox.client.stateSource.(*heldStateSource)
			require.True(t, ok)
			// When
			err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then the held frame decided nothing; one read did.
			test.check(t, sandbox, err)
			require.Equal(t, int32(1), reads.Load())
			require.Zero(t, source.resubscribes)
		})
	}
}

func TestWakeEvents_whenAReadRefutesAHeldSettledFrame_timesOutStillWaiting(t *testing.T) {
	// Given a held queue timeout, and reads that find the start pending.
	held := timedOutFrame(6)
	held.Held = true
	sandbox, reads := wakeEventsSandbox(t, "start", fencedAccept("stopped"), held)
	// When
	err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: 50 * time.Millisecond})
	// Then the held frame never settled the start.
	var queued *QueueTimeoutError
	require.NotErrorAs(t, err, &queued)
	requireWakeStillPending(t, sandbox, err)
	require.Positive(t, reads.Load())
}

func TestWake_whenAStaleReadPrecedesTheTimeout_theHandleKeepsTheWake(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake whose every read predates it, carrying the
				// previous attempt's queue timeout.
				sandbox, reads := wakeServer(t, fencedAccept(wake.rest), wakeDetail(wake.rest, 4, map[string]any{
					"start_pending": false, "last_error": "QUEUE_TIMEOUT", "error": "no capacity",
				}))
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: 3 * time.Second})
				// Then
				require.Positive(t, *reads)
				requireWakeStillPending(t, sandbox, err)
				require.Empty(t, sandbox.Info().Error)
			})
		})
	}
}

func TestWakeEvents_whenAStaleFramePrecedesTheTimeout_theHandleKeepsTheWake(t *testing.T) {
	// Given a stale frame with the previous attempt's queue timeout.
	stale := timedOutFrame(4)
	stale.Reason = "no capacity"
	sandbox, _ := wakeEventsSandbox(t, "start", fencedAccept("stopped"), stale)
	// When
	err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: 50 * time.Millisecond})
	// Then
	requireWakeStillPending(t, sandbox, err)
	require.Empty(t, sandbox.Info().Error)
}

func TestWake_whenTheSocketReadsAndTheReadsPredateTheWake_theHandleKeepsTheWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a fenced start no socket decides, whose reads predate it.
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
			case r.URL.Path == "/sandboxes/sbx":
				writeJSON(t, w, wakeDetail("stopped", 4, map[string]any{
					"start_pending": false, "last_error": "QUEUE_TIMEOUT", "error": "no capacity",
				}))
			default:
				t.Errorf("unexpected request %s", r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		})
		sandbox.client.stateSource = readingSource{}
		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: 3 * time.Second})
		// Then
		requireWakeStillPending(t, sandbox, err)
		require.Empty(t, sandbox.Info().Error)
	})
}

func TestWake_whenTheBudgetIsSpentBeforeTheFirstCheck_saysItIsStillWaiting(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Nanosecond})
	// Then
	requireWakeStillPending(t, sandbox, err)
}

func TestWake_whenAcceptedWithNothingPending_clearsTheWakeDeadline(t *testing.T) {
	// Given a handle that still shows an earlier wake's deadline.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"id": "sbx", "status": "starting", "version": 5, "start_pending": false,
			}))
		},
		"GET /sandboxes/sbx": jsonHandler(t, wakeDetail("running", 6, nil)),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
	// When
	err = sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
	// Then
	require.NoError(t, err)
	require.False(t, sandbox.Info().StartPending)
	require.True(t, sandbox.Info().StartTimeoutAt.IsZero())
}

func TestParseSandbox_whenTheVersionIsNegative_returnsBadRequest(t *testing.T) {
	_, err := parseWakeDetail(t, map[string]any{"version": -1})
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "response field version must be a non-negative int64")
}

func TestWakeEvents_whenTwoFencedStartsTimeOutTogether_aSparseBatchedReadConfirmsThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given two fenced starts, and batch-wait items shaped as the server
		// sends them: the report's status at its version, no wake fields.
		var mu sync.Mutex
		batches := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				id := strings.Split(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/")[0]
				accepted := fencedAccept("stopped")
				accepted["id"] = id
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(accepted))
				return
			}
			item := func(id string) map[string]any {
				detail := sandboxFixture(id)
				detail["status"], detail["version"] = "stopped", 6
				return detail
			}
			if r.URL.Path != "/sandboxes/batch-wait" {
				writeJSON(t, w, item(strings.TrimPrefix(r.URL.Path, "/sandboxes/")))
				return
			}
			mu.Lock()
			batches++
			mu.Unlock()
			ids := strings.Split(r.URL.Query().Get("ids"), ",")
			items := make([]any, 0, len(ids))
			for _, id := range ids {
				items = append(items, item(id))
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
		})
		source := &idSource{}
		sandbox.client.stateSource = source
		ids := []string{"sbx", "sbxtwo"}
		handles := make([]*Sandbox, len(ids))
		done := make(chan error, len(ids))
		for index, id := range ids {
			handle, err := sandbox.client.lifecycleSandbox(id)
			require.NoError(t, err)
			handles[index] = handle
			go func() { done <- handle.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
		}
		synctest.Wait()
		// When both time out in the queue.
		for _, id := range ids {
			source.send(id, timedOutFrame(6))
		}
		// Then each returns the queue timeout, confirmed by one batched read.
		for range ids {
			var queued *QueueTimeoutError
			require.ErrorAs(t, <-done, &queued)
		}
		for _, handle := range handles {
			require.Equal(t, SandboxLastErrorQueueTimeout, handle.Info().LastError)
			require.False(t, handle.Info().StartPending)
		}
		require.Positive(t, batches)
	})
}

func TestWithReportWake_keepsTheReportsFieldsOnlyAtItsStatusAndVersion(t *testing.T) {
	report := timedOutFrame(12)
	sparse := func(raw string, version int64, known bool) stateObservation {
		return stateObservation{
			State: sandboxState(raw), RawState: raw, Wake: wakeObservation{version: version, versionKnown: known},
		}
	}
	for name, read := range map[string]stateObservation{
		"another status":   sparse("assigned", 12, true),
		"an older version": sparse("stopped", 11, true),
		"a later version":  sparse("stopped", 13, true),
		"no version":       sparse("stopped", 0, false),
	} {
		t.Run(name, func(t *testing.T) {
			require.Nil(t, withReportWake(read, report).Wake.startPending)
		})
	}
	merged := withReportWake(sparse("stopped", 12, true), report)
	require.NotNil(t, merged.Wake.startPending)
	require.False(t, *merged.Wake.startPending)
	require.Equal(t, "QUEUE_TIMEOUT", merged.Wake.lastError)
	require.Equal(t, "start_timed_out", merged.Wake.cause)
	pending := true
	own := sparse("stopped", 12, true)
	own.Wake.startPending = &pending
	require.True(t, *withReportWake(own, report).Wake.startPending)
}
