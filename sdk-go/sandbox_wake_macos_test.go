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

func TestWake_whenTheMacOSReadAfterTheTargetIsFenced_judgesItByTheWakeRule(t *testing.T) {
	for name, test := range map[string]struct {
		reads []map[string]any
		check func(t *testing.T, err error)
		want  int
	}{
		"stale, polls on": {
			reads: []map[string]any{wakeDetail("running", 4, nil), wakeDetail("running", 7, nil)},
			check: func(t *testing.T, err error) { require.NoError(t, err) },
			want:  2,
		},
		"pending, polls on": {
			reads: []map[string]any{
				wakeDetail("stopped", 6, map[string]any{"start_pending": true}), wakeDetail("running", 7, nil),
			},
			check: func(t *testing.T, err error) { require.NoError(t, err) },
			want:  2,
		},
		"settled, raises it": {
			reads: []map[string]any{wakeDetail("stopped", 7, map[string]any{
				"start_pending": false, "last_error": "QUEUE_TIMEOUT",
			})},
			check: func(t *testing.T, err error) {
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
			},
			want: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced macOS start whose events report it started, and
				// the read that follows the target.
				var mu sync.Mutex
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
						return
					}
					mu.Lock()
					read := test.reads[min(reads, len(test.reads)-1)]
					reads++
					mu.Unlock()
					writeJSON(t, w, read)
				})
				sandbox.info.Class = SandboxClassMacOS
				sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
					{wakeFrame("running", 6, new(bool))},
				}}
				// When
				err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then
				test.check(t, err)
				require.Equal(t, test.want, reads)
			})
		})
	}
}

func TestStop_whenItCancelsAPendingResume_waitsForPaused(t *testing.T) {
	for name, wait := range map[string]time.Duration{"wait": time.Minute, "no wait": NoWait} {
		t.Run(name, func(t *testing.T) {
			// Given a handle with a pending resume, a stop the API answers
			// with the sandbox paused again, and reads that show it paused.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusAccepted)
					assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "sbx", "status": "paused"}))
				},
				"GET /sandboxes/sbx": jsonHandler(t, wakeDetail("paused", 7, map[string]any{"start_pending": false})),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
			// When
			err = sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: wait})
			// Then it waited for paused, not stopped (NoWait reads nothing).
			require.NoError(t, err)
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.True(t, info.StartTimeoutAt.IsZero())
			if wait == NoWait {
				require.Len(t, fake.requests(), 1)
				return
			}
			require.Len(t, fake.requests(), 2)
			require.Equal(t, SandboxStatePaused, sandbox.State())
			require.Equal(t, "paused", info.RawState)
		})
	}
}

func TestStop_whenItCancelsAPendingStart_waitsForStopped(t *testing.T) {
	// Given a handle with a pending start, and an ordinary stop.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "sbx", "status": "stopping"}))
		},
		"GET /sandboxes/sbx": jsonHandler(t, wakeDetail("stopped", 7, map[string]any{"start_pending": false})),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
	// When
	err = sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxStateStopped, sandbox.State())
	require.Len(t, fake.requests(), 2)
	require.False(t, sandbox.Info().StartPending)
	require.True(t, sandbox.Info().StartTimeoutAt.IsZero())
}

func TestStop_whenTheWaitEndsOnTheCancelledStartsPendingStopped_clearsThePendingStart(t *testing.T) {
	pending := true
	held := wakeFrame("stopped", 6, &pending)
	held.Held = true
	for name, frames := range map[string][]stateObservation{
		"held frame": {held},
		"live frame": {wakeFrame("stopped", 6, &pending)},
		"read":       nil,
	} {
		t.Run(name, func(t *testing.T) {
			// Given a handle with a pending start, and a stop whose wait ends
			// on the cancelled start's own stopped, still saying start_pending.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusAccepted)
					assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "sbx", "status": "stopping"}))
				},
				"GET /sandboxes/sbx": jsonHandler(t, wakeDetail("stopped", 6, map[string]any{
					"start_pending": true, "start_timeout_at": wakeDeadline,
				})),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			if frames != nil {
				sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{frames}}
			}
			sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
			// When
			err = sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then
			require.NoError(t, err)
			require.Equal(t, SandboxStateStopped, sandbox.State())
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.True(t, info.StartTimeoutAt.IsZero())
		})
	}
}

func TestStop_whenItsWaitSeesANewerPendingStart_keepsThatStartPending(t *testing.T) {
	pending := true
	for name, test := range map[string]struct {
		version int
		frames  []stateObservation
		kept    bool
	}{
		"a read newer than the stop":         {version: 7, kept: true},
		"a live frame newer than the stop":   {version: 7, frames: []stateObservation{wakeFrame("stopped", 7, &pending)}, kept: true},
		"a lagging read older than the stop": {version: 5},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a handle with a pending start, and a stop accepted at
			// version 6 whose wait ends on a stopped saying start_pending.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusAccepted)
					assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "sbx", "status": "stopping", "version": 6}))
				},
				"GET /sandboxes/sbx": jsonHandler(t, wakeDetail("stopped", test.version, map[string]any{
					"start_pending": true, "start_timeout_at": wakeDeadline,
				})),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			if test.frames != nil {
				sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{test.frames}}
			}
			sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
			// When
			err = sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
			// Then a start newer than the stop stays pending; the stop's own
			// cancelled start does not.
			require.NoError(t, err)
			require.Equal(t, test.kept, sandbox.Info().StartPending)
		})
	}
}

func TestStop_whenTheWaitFails_clearsThePendingStart(t *testing.T) {
	// Given a handle with a pending start, and a stop whose wait runs out on
	// reads that still say start_pending.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/stop": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "sbx", "status": "stopping"}))
		},
		"GET /sandboxes/sbx": jsonHandler(t, wakeDetail("stopping", 6, map[string]any{
			"start_pending": true, "start_timeout_at": wakeDeadline,
		})),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
	// When
	err = sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: 50 * time.Millisecond})
	// Then
	require.ErrorIs(t, err, ErrRequestTimeout)
	info := sandbox.Info()
	require.False(t, info.StartPending)
	require.True(t, info.StartTimeoutAt.IsZero())
}

func TestStop_whenAStartIsAcceptedDuringItsWait_keepsThatStartPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a stop whose wait is still waiting for stopped.
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "sbx", "status": "stopping"}))
			case r.Method == http.MethodPost:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
			default:
				writeJSON(t, w, wakeDetail("stopping", 4, nil))
			}
		})
		source := &idSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		// When a start is accepted on the handle before the stop's wait ends.
		require.NoError(t, sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: NoWait}))
		source.send("sbx", stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 4})
		require.NoError(t, <-done)
		// Then the stop leaves the newer start pending.
		info := sandbox.Info()
		require.True(t, info.StartPending)
		require.False(t, info.StartTimeoutAt.IsZero())
	})
}

func TestWake_whenFenced_readsUnheldSoTheQueueTimeoutIsSeenAtOnce(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake with the events off, and a server that holds
				// a read for running until its timeout_ms, as it may while the
				// sandbox stays at rest.
				var mu sync.Mutex
				var queries []string
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
						return
					}
					mu.Lock()
					queries = append(queries, r.URL.RawQuery)
					reads++
					settled := reads > 2
					mu.Unlock()
					if hold, err := time.ParseDuration(r.URL.Query().Get("timeout_ms") + "ms"); err == nil {
						time.Sleep(hold)
					}
					fields := map[string]any{"start_pending": true}
					if settled {
						fields = map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}
					}
					writeJSON(t, w, wakeDetail(wake.rest, 6, fields))
				})
				started := time.Now()
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: 5 * time.Minute})
				// Then the settlement is seen within seconds, by reads never held.
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
				require.Less(t, time.Since(started), 5*time.Second)
				for _, query := range queries {
					require.NotContains(t, query, "wait=")
					require.NotContains(t, query, "timeout_ms")
				}
			})
		})
	}
}

func TestWake_whenFencedWithoutADecidingSocket_readsUnheldBatchesJudgedByTheirWakeFields(t *testing.T) {
	sources := map[string]sandboxStateSource{"events off": nil, "socket reading": readingSource{}}
	for sourceName, source := range sources {
		for _, wake := range wakeActions() {
			t.Run(sourceName+"/"+wake.action, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given a fenced wake no socket decides, whose sandbox the
					// queue sends back to rest from the third read.
					var mu sync.Mutex
					var reads []*http.Request
					sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
						if r.Method == http.MethodPost {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusAccepted)
							assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
							return
						}
						mu.Lock()
						reads = append(reads, r)
						settled := len(reads) > 2
						mu.Unlock()
						fields := map[string]any{"start_pending": true}
						if settled {
							fields = map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}
						}
						writeJSON(t, w, map[string]any{"sandboxes": []any{wakeDetail(wake.rest, 6, fields)}})
					})
					if source != nil {
						sandbox.client.stateSource = source
					}
					// When
					err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: 5 * time.Minute})
					// Then the queue timeout was seen on unheld batch-wait
					// rounds, from their items' wake fields, with no plain read.
					var queued *QueueTimeoutError
					require.ErrorAs(t, err, &queued)
					require.Len(t, reads, 3)
					for _, read := range reads {
						require.Equal(t, "/sandboxes/batch-wait", read.URL.Path)
						require.Empty(t, read.URL.Query().Get("wait"))
						require.NotContains(t, read.URL.RawQuery, "timeout_ms")
					}
					require.Equal(t, SandboxLastErrorQueueTimeout, sandbox.Info().LastError)
				})
			})
		}
	}
}

func TestWake_whenAPlainReadFindsAMacOSWakeStarted_itDoesNotReadAgain(t *testing.T) {
	for _, wake := range wakeActions()[:2] {
		for name, frames := range map[string]func() [][]stateObservation{
			"events off": func() [][]stateObservation { return nil },
			"confirming read": func() [][]stateObservation {
				timedOut := timedOutFrame(6)
				timedOut.State, timedOut.RawState = sandboxState(wake.rest), wake.rest
				return [][]stateObservation{{timedOut}}
			},
		} {
			t.Run(wake.action+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given a fenced macOS wake whose plain read finds it
					// running at 8 with its boot mode and reservation, and a
					// lagging read behind it that says it timed out at 7. An
					// older server's batch-wait items omit start_pending, so
					// they have the wait read the sandbox itself.
					plainReads := []map[string]any{
						wakeDetail("running", 8, map[string]any{
							"class": "macos", "start_pending": false, "mac_boot_mode": "warm", "reservation_id": "new-reservation",
						}),
						wakeDetail(wake.rest, 7, map[string]any{
							"class": "macos", "start_pending": false, "last_error": "QUEUE_TIMEOUT",
						}),
					}
					var mu sync.Mutex
					count := 0
					reads := &count
					sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
						switch {
						case r.Method == http.MethodPost:
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusAccepted)
							assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
						case r.URL.Path == "/sandboxes/batch-wait":
							item := wakeDetail(wake.rest, 6, map[string]any{"class": "macos"})
							writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
						default:
							mu.Lock()
							read := plainReads[min(count, len(plainReads)-1)]
							count++
							mu.Unlock()
							writeJSON(t, w, read)
						}
					})
					sandbox.info.Class = SandboxClassMacOS
					if watches := frames(); watches != nil {
						sandbox.client.stateSource = &heldStateSource{watches: watches}
					}
					// When
					err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
					// Then the plain read decided it, with what it carried.
					require.NoError(t, err)
					require.Equal(t, 1, *reads)
					info := sandbox.Info()
					require.Equal(t, SandboxStateStarted, info.State)
					require.Equal(t, MacBootMode("warm"), info.MacBootMode)
					require.Equal(t, "new-reservation", info.ReservationID)
				})
			})
		}
	}
}
