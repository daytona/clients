// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"maps"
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
		// Given a fenced start no socket decides, whose reads (batch-wait
		// items with the wake fields) predate it.
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
			case r.URL.Path == "/sandboxes/batch-wait":
				writeJSON(t, w, map[string]any{"sandboxes": []any{wakeDetail("stopped", 4, map[string]any{
					"start_pending": false, "last_error": "QUEUE_TIMEOUT", "error": "no capacity",
				})}})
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

func TestWake_whenANewerPendingWakeNamesNoDeadline_clearsThePreviousOne(t *testing.T) {
	// Given a handle that shows an earlier wake's deadline, and a newer
	// pending start whose 202 names none.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"id": "sbx", "status": "stopped", "version": 6, "start_pending": true,
			}))
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, time.Now().Add(time.Hour)
	sandbox.wakeVersion, sandbox.wakeVersionKnown = 5, true
	// When
	err = sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: NoWait})
	// Then the new wake is pending with no deadline, as in Python and
	// TypeScript.
	require.NoError(t, err)
	require.True(t, sandbox.Info().StartPending)
	require.True(t, sandbox.Info().StartTimeoutAt.IsZero())
}

func TestRestart_whenFencedAndTheFirstReadsAreUnversionedRunning_waitsForAVersionedOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a fenced restart whose first reads show running with no
		// version (which may be the sandbox before the restart), then
		// running at a version above the fence.
		unversioned := sandboxFixture("sbx")
		unversioned["status"] = "running"
		delete(unversioned, "version")
		sandbox, reads := wakeServer(t, fencedAccept("stopped"),
			unversioned, unversioned, wakeDetail("running", 6, map[string]any{"start_pending": false}),
		)
		// When
		err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
		// Then the unversioned running ended nothing: the versioned one did.
		require.NoError(t, err)
		require.Equal(t, 3, *reads)
		require.Equal(t, SandboxStateStarted, sandbox.State())
	})
}

func TestParseSandbox_whenTheVersionIsNegative_returnsBadRequest(t *testing.T) {
	_, err := parseWakeDetail(t, map[string]any{"version": -1})
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "response field version must be a non-negative int64")
}

func TestWakeEvents_whenTwoFencedStartsTimeOutTogether_theBatchedReadConfirmsThem(t *testing.T) {
	for name, test := range map[string]struct {
		item  map[string]any
		plain map[string]int
	}{
		// An item with start_pending at a version above 0 decides the wake.
		"items with the wake fields": {
			item:  map[string]any{"version": 7, "start_pending": false, "last_error": "QUEUE_TIMEOUT"},
			plain: map[string]int{},
		},
		// An older server's item, or one at version 0, does not: each wait
		// reads its sandbox itself.
		"items without start_pending": {item: map[string]any{"version": 7}, plain: map[string]int{"sbx": 1, "sbxtwo": 1}},
		"items at version 0": {
			item:  map[string]any{"version": 0, "start_pending": false, "last_error": "QUEUE_TIMEOUT"},
			plain: map[string]int{"sbx": 1, "sbxtwo": 1},
		},
		"omitted ids": {plain: map[string]int{"sbx": 1, "sbxtwo": 1}},
	} {
		t.Run(name, func(t *testing.T) { twoFencedStartsTimeOutTogether(t, test.item, test.plain) })
	}
}

// twoFencedStartsTimeOutTogether times two fenced starts out together: their
// confirming reads go out in one batch-wait, whose item for each sandbox is
// item (nil: the answer omits it); a plain read shows the queue's timeout.
func twoFencedStartsTimeOutTogether(t *testing.T, item map[string]any, wantPlain map[string]int) {
	synctest.Test(t, func(t *testing.T) {
		// Given two fenced starts whose rows have moved on to a newer version
		// than the timeout frames.
		var mu sync.Mutex
		batches := 0
		plain := map[string]int{}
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
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/sandboxes/batch-wait" {
				batches++
				assert.Empty(t, r.URL.Query().Get("wait"))
				items := []any{}
				for id := range strings.SplitSeq(r.URL.Query().Get("ids"), ",") {
					if item != nil {
						detail := sandboxFixture(id)
						detail["status"] = "stopped"
						maps.Copy(detail, item)
						items = append(items, detail)
					}
				}
				writeJSON(t, w, map[string]any{"sandboxes": items})
				return
			}
			id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
			plain[id]++
			detail := sandboxFixture(id)
			detail["status"], detail["version"] = "stopped", 7
			detail["start_pending"], detail["last_error"] = false, "QUEUE_TIMEOUT"
			writeJSON(t, w, detail)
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
			go func() { done <- handle.Start(t.Context(), &LifecycleWaitOptions{Timeout: WaitForever}) }()
		}
		synctest.Wait()
		started := time.Now()
		// When both time out in the queue together.
		for _, id := range ids {
			source.send(id, timedOutFrame(6))
		}
		// Then each returns the queue timeout at once, from the one batched
		// read, or from its own plain read when the item could not decide it.
		for range ids {
			var queued *QueueTimeoutError
			require.ErrorAs(t, <-done, &queued)
		}
		require.Less(t, time.Since(started), time.Second)
		require.Equal(t, 1, batches)
		require.Equal(t, wantPlain, plain)
		for _, handle := range handles {
			info := handle.Info()
			require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
			require.False(t, info.StartPending)
			require.True(t, info.StartTimeoutAt.IsZero())
		}
	})
}

func TestWakeEvents_whenTheConfirmingReadOmitsTheWakeFields_InfoTakesTheReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a fenced start whose timeout arrives as a held frame (the
		// handle does not take it before its read), and a read at the same
		// status and version that leaves start_pending and last_error out.
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
				return
			}
			detail := sandboxFixture("sbx")
			detail["status"], detail["version"] = "stopped", 7
			writeJSON(t, w, detail)
		})
		held := timedOutFrame(7)
		held.Held = true
		sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{{held}}}

		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})

		// Then the read confirms the report, and Info shows the wake as ended.
		var queued *QueueTimeoutError
		require.ErrorAs(t, err, &queued)
		info := sandbox.Info()
		require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
		require.False(t, info.StartPending)
		require.True(t, info.StartTimeoutAt.IsZero())
	})
}

func TestWakeEvents_whenAFencedWaitReachesABatchRead_itTakesOnlyAnItemWithTheWakeFields(t *testing.T) {
	for name, answered := range map[string]bool{"on the wire": false, "answered": true} {
		for budgetName, budget := range map[string]time.Duration{"budget": time.Minute, "wait forever": WaitForever} {
			for itemName, wakeFields := range map[string]bool{"wake fields": true, "older server": false} {
				t.Run(name+"/"+budgetName+"/"+itemName, func(t *testing.T) {
					fencedWaitReachesABatchRead(t, answered, budget, wakeFields)
				})
			}
		}
	}
}

// fencedWaitReachesABatchRead has a fenced start's report reach a batch-wait
// read of the same report, on the wire or already answered, with a budget
// or none; its items carry the wake fields, or (an older server's) omit them.
func fencedWaitReachesABatchRead(t *testing.T, answered bool, budget time.Duration, wakeFields bool) {
	synctest.Test(t, func(t *testing.T) {
		// Given two unfenced resumes (an older server's answers) whose
		// stopped reports went out together in one batch-wait the server is
		// still holding, and a fenced start of the first sandbox. The rows
		// have moved on to version 8, where the queue gave the start up.
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseBatch := func() { releaseOnce.Do(func() { close(release) }) }
		var mu sync.Mutex
		batches := 0
		plain := map[string]int{}
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				id := strings.Split(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/")[0]
				accepted := map[string]any{"id": id, "status": "resuming"}
				if strings.HasSuffix(r.URL.Path, "/start") {
					accepted = fencedAccept("stopped")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(accepted))
				return
			}
			if r.URL.Path == "/sandboxes/batch-wait" {
				mu.Lock()
				batches++
				mu.Unlock()
				<-release
				items := []any{}
				for _, id := range []string{"sbx", "sbxtwo"} {
					item := sandboxFixture(id)
					item["status"], item["version"] = "stopped", 8
					if wakeFields {
						item["start_pending"], item["last_error"] = false, "QUEUE_TIMEOUT"
					}
					items = append(items, item)
				}
				writeJSON(t, w, map[string]any{"sandboxes": items})
				return
			}
			id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
			mu.Lock()
			plain[id]++
			mu.Unlock()
			detail := sandboxFixture(id)
			detail["status"], detail["version"] = "stopped", 8
			detail["start_pending"], detail["last_error"] = false, "QUEUE_TIMEOUT"
			writeJSON(t, w, detail)
		})
		defer releaseBatch()
		source := &idSource{}
		sandbox.client.stateSource = source
		resumes := make(chan error, 2)
		for _, id := range []string{"sbx", "sbxtwo"} {
			handle, err := sandbox.client.lifecycleSandbox(id)
			require.NoError(t, err)
			go func() { resumes <- handle.Resume(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
		}
		synctest.Wait()
		starting, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		started := make(chan error, 1)
		go func() { started <- starting.Start(t.Context(), &LifecycleWaitOptions{Timeout: budget}) }()
		synctest.Wait()
		source.mu.Lock()
		watches := source.watches["sbx"]
		source.mu.Unlock()
		require.Len(t, watches, 2)
		stopped := stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 7}
		watches[0] <- stopped
		source.send("sbxtwo", stopped)
		time.Sleep(2 * confirmWindow)
		synctest.Wait()
		require.Equal(t, 1, batches)

		if answered {
			releaseBatch()
			synctest.Wait()
			for range 2 {
				<-resumes
			}
		}

		// When the start's timeout frame reports the state the batch-wait
		// reads.
		watches[1] <- timedOutFrame(7)
		time.Sleep(time.Second)
		if !answered {
			// The start joins the batch-wait on the wire.
			select {
			case <-started:
				t.Fatal("the start did not wait for the batch-wait read on the wire")
			default:
			}
			releaseBatch()
			time.Sleep(2 * confirmWindow)
			synctest.Wait()
		}

		// Then the start took the batch-wait item when it carried the wake
		// fields; else one plain read of its sandbox decided it.
		select {
		case startErr := <-started:
			var queued *QueueTimeoutError
			require.ErrorAs(t, startErr, &queued)
		default:
			t.Fatal("the start waited for a re-read")
		}
		want := map[string]int{"sbx": 1}
		if wakeFields {
			want = map[string]int{}
		}
		mu.Lock()
		require.Equal(t, want, plain)
		mu.Unlock()
		require.Equal(t, SandboxLastErrorQueueTimeout, starting.Info().LastError)
	})
}

func TestConfirmingRead_appliesTheReportsWakeFieldsOnlyWhileTheHandleHoldsIt(t *testing.T) {
	for name, meanwhile := range map[string]func(sandbox *Sandbox){
		"nothing":     nil,
		"a new frame": func(sandbox *Sandbox) { sandbox.observeWait(wakeFrame("running", 9, nil)) },
		"an accepted wake": func(sandbox *Sandbox) {
			w, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			accepted, err := json.Marshal(map[string]any{
				"id": "sbx", "status": "stopped", "version": 9, "start_pending": true, "start_timeout_at": wakeDeadline,
			})
			require.NoError(t, err)
			w.fenceWake(accepted)
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a fenced wait's own confirming read of a timeout report,
			// at its status and version but without the wake fields, taken
			// by the handle.
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
			w, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			accepted, err := json.Marshal(fencedAccept("stopped"))
			require.NoError(t, err)
			w.fenceWake(accepted)
			detail := sandboxFixture("sbx")
			detail["status"], detail["version"] = "stopped", 7
			raw, err := json.Marshal(detail)
			require.NoError(t, err)
			item, err := parseSandbox(raw)
			require.NoError(t, err)
			fresh, err := w.accept(waitReadResult{detail: item})
			require.NoError(t, err)
			o := &waitObserver{w: w, report: timedOutFrame(7)}
			// When the handle moves on before the read is judged.
			if meanwhile != nil {
				meanwhile(sandbox)
			}
			before := sandbox.Info()
			merged := o.withReportWake(fresh, true)
			// Then the merged fields decide the read, and reach the handle
			// only while it still holds the read.
			require.False(t, *merged.Wake.startPending)
			info := sandbox.Info()
			if meanwhile == nil {
				require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
				require.False(t, info.StartPending)
				return
			}
			require.Equal(t, before, info)
		})
	}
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
	cleared := sparse("stopped", 12, true)
	cleared.Wake.lastErrorSent = true
	require.Empty(t, withReportWake(cleared, report).Wake.lastError)
}

func TestWakeEvents_whenAFencedWaitReadsItself_aWaitThatJudgedTheBatchReadTakesItsAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a timeout report whose stored batch-wait read (stopped at 7)
		// refuted it for a plain wait for started, and a fenced start on the
		// same report; the sandbox now reads running at 9.
		gets := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			gets++
			detail := sandboxFixture("sbx")
			detail["status"], detail["version"] = "running", 9
			writeJSON(t, w, detail)
		})
		book := sandbox.client.confirmations()
		book.acquire(sandbox.id)
		t.Cleanup(func() { book.release(sandbox.id) })
		report := timedOutFrame(7)
		stopped := stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 7}
		r := &confirmReport{
			key: reportKey(report), version: 7, has: true, refuted: true, reads: 1,
			lastAt: time.Now(), fresh: stopped, read: &confirmFetch{batched: true},
		}
		book.ids[sandboxIdentity("sbx")].report = r
		observer := func(w *sandboxWait) *waitObserver {
			w.deadline = time.Now().Add(time.Minute)
			source := newTrickleSource()
			ch, release, live := source.watch(t.Context(), sandbox.id, "")
			t.Cleanup(release)
			o := &waitObserver{
				w: w, retry: &waitReadRetry{}, report: report, reportKey: reportKey(report),
				watch: sandboxWatch{events: ch, activity: live},
			}
			t.Cleanup(o.stopReading)
			return o
		}
		plain, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		judged := observer(plain)
		judged.judged, judged.judgedReads = r, 1
		judged.rereadAt = time.Now().Add(2 * time.Second)
		start, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		accepted, err := json.Marshal(fencedAccept("stopped"))
		require.NoError(t, err)
		start.fenceWake(accepted)
		fenced := observer(start)

		// When the fenced start reads the sandbox itself.
		decided, err := fenced.confirmRead(t.Context(), false)
		require.NoError(t, err)
		require.True(t, decided)
		require.Equal(t, 1, gets)

		// Then the plain wait judges that answer without another read.
		book.mu.Lock()
		step := judged.next(book.ids[sandboxIdentity("sbx")], false)
		book.mu.Unlock()
		require.Equal(t, stepShared, step)
		decided, err = judged.confirmRead(t.Context(), false)
		require.NoError(t, err)
		require.True(t, decided)
		require.Equal(t, 1, gets)
		require.Equal(t, 2, r.reads)
	})
}

// noVersion asks timedOutObservers for an observation that carries no version.
const noVersion = -1

// timedOutObservers has the handle observe a queue timeout at a version (or
// none, noVersion) through each path that takes the wake fields: a frame, a
// read, a batch item and a refresh (which reads served).
func timedOutObservers() map[string]func(t *testing.T, sandbox *Sandbox, served *map[string]any, version int) {
	timedOut := func(version int) map[string]any {
		fields := sandboxFixture("sbx")
		fields["status"], fields["version"] = "stopped", version
		if version == noVersion {
			delete(fields, "version")
		}
		fields["start_pending"], fields["last_error"] = false, "QUEUE_TIMEOUT"
		return fields
	}
	detail := func(t *testing.T, version int) sandboxObservation {
		raw, err := json.Marshal(timedOut(version))
		require.NoError(t, err)
		observation, err := parseSandbox(raw)
		require.NoError(t, err)
		return observation
	}
	stopWait := func(t *testing.T, sandbox *Sandbox) *sandboxWait {
		stop, err := sandbox.newWait("stop", []SandboxState{SandboxStateStopped})
		require.NoError(t, err)
		return stop
	}
	return map[string]func(t *testing.T, sandbox *Sandbox, served *map[string]any, version int){
		"a frame": func(t *testing.T, sandbox *Sandbox, _ *map[string]any, version int) {
			frame := timedOutFrame(int64(version))
			if version == noVersion {
				frame.Version, frame.Wake.version, frame.Wake.versionKnown = 0, 0, false
			}
			stopWait(t, sandbox).observeWait(frame)
		},
		"a read": func(t *testing.T, sandbox *Sandbox, _ *map[string]any, version int) {
			_, err := stopWait(t, sandbox).accept(waitReadResult{detail: detail(t, version)})
			require.NoError(t, err)
		},
		"a batch item": func(t *testing.T, sandbox *Sandbox, _ *map[string]any, version int) {
			_, err := stopWait(t, sandbox).acceptBatchItem(detail(t, version))
			require.NoError(t, err)
		},
		"a refresh": func(t *testing.T, sandbox *Sandbox, served *map[string]any, version int) {
			*served = timedOut(version)
			require.NoError(t, sandbox.Refresh(t.Context()))
		},
	}
}

// acceptedStartSandbox is a handle whose start was accepted with body (a
// fenced one at version 5, or an older server's without a version), and
// whose refresh reads served.
func acceptedStartSandbox(t *testing.T, body map[string]any) (*Sandbox, *map[string]any) {
	t.Helper()
	served := &map[string]any{}
	sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, *served) })
	start, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	accepted, err := json.Marshal(body)
	require.NoError(t, err)
	start.fenceWake(accepted)
	return sandbox, served
}

func TestWake_whenAnObservationCarriesNoVersionAfterAVersionedWake_itKeepsTheWakeFields(t *testing.T) {
	for name, observe := range timedOutObservers() {
		t.Run(name, func(t *testing.T) {
			// Given a handle whose start was accepted at version 5, still pending.
			sandbox, served := acceptedStartSandbox(t, fencedAccept("stopped"))

			// When it observes a queue timeout that carries no version.
			observe(t, sandbox, served, noVersion)

			// Then the accepted wake's fields stand: the observation cannot be
			// placed after it.
			info := sandbox.Info()
			require.True(t, info.StartPending)
			require.False(t, info.StartTimeoutAt.IsZero())
			require.Empty(t, info.LastError)
			require.Equal(t, SandboxStateStopped, info.State)
		})
	}
}

func TestWake_whenTheServerSendsNoVersions_anObservationTakesTheWakeFields(t *testing.T) {
	for name, observe := range timedOutObservers() {
		t.Run(name, func(t *testing.T) {
			// Given an older server's accepted start: no version.
			sandbox, served := acceptedStartSandbox(t, map[string]any{"id": "sbx", "status": "stopped", "start_pending": true})
			require.True(t, sandbox.Info().StartPending)

			// When it observes a queue timeout that carries no version either.
			observe(t, sandbox, served, noVersion)

			// Then the observation's fields are taken, as before versions.
			info := sandbox.Info()
			require.False(t, info.StartPending)
			require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
		})
	}
}

func TestUnfencedWait_whenAnObservationPredatesTheAcceptedWake_itKeepsTheWakeFields(t *testing.T) {
	for name, observe := range timedOutObservers() {
		t.Run(name, func(t *testing.T) {
			// Given a handle whose start was accepted at version 5, still
			// pending, and a stop's wait, which has no fence.
			sandbox, served := acceptedStartSandbox(t, fencedAccept("stopped"))

			// When the handle observes the previous wake's queue timeout at
			// version 4.
			observe(t, sandbox, served, 4)

			// Then the accepted wake's fields stand.
			info := sandbox.Info()
			require.True(t, info.StartPending)
			require.False(t, info.StartTimeoutAt.IsZero())
			require.Empty(t, info.LastError)
			require.Equal(t, SandboxStateStopped, info.State)

			// And one at a newer version is taken.
			observe(t, sandbox, served, 6)
			info = sandbox.Info()
			require.False(t, info.StartPending)
			require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
		})
	}
}

func TestStop_whenAWakes202ArrivesDuringItsWait_clearsThePendingStartOnlyForAnOlderWake(t *testing.T) {
	for name, test := range map[string]struct {
		stop, wake map[string]any
		pending    bool
	}{
		"a wake accepted before the stop": {
			stop: map[string]any{"id": "sbx", "status": "stopping", "version": 6}, wake: fencedAccept("stopped"),
		},
		"a wake accepted after the stop": {
			stop: map[string]any{"id": "sbx", "status": "stopping", "version": 6},
			wake: map[string]any{
				"id": "sbx", "status": "stopped", "version": 7, "start_pending": true, "start_timeout_at": wakeDeadline,
			},
			pending: true,
		},
		"a stop without a version": {
			stop: map[string]any{"id": "sbx", "status": "stopping"}, wake: fencedAccept("stopped"), pending: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a stop whose wait first adopts a start's 202 (as when
				// it arrives while the stop waits), then reads the sandbox
				// stopped at the stop's version with start_pending still true
				// (a newer one would be a start after the stop).
				var start *sandboxWait
				var once sync.Once
				accepted, err := json.Marshal(test.wake)
				require.NoError(t, err)
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(test.stop))
						return
					}
					once.Do(func() { start.fenceWake(accepted) })
					writeJSON(t, w, wakeDetail("stopped", 6, map[string]any{"start_pending": true, "start_timeout_at": wakeDeadline}))
				})
				start, err = sandbox.newWait("start", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				// When
				err = sandbox.Stop(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then a wake the stop cancelled is cleared, and one accepted
				// after it (or one the versions cannot place) stands.
				require.NoError(t, err)
				require.Equal(t, test.pending, sandbox.Info().StartPending)
				require.Equal(t, !test.pending, sandbox.Info().StartTimeoutAt.IsZero())
			})
		})
	}
}

func TestOlderObservation_afterAStopNewerThanTheWake_keepsTheStopsClear(t *testing.T) {
	// Given a handle whose start was accepted at 5, then stopped at 6.
	sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
	start, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	accepted, err := json.Marshal(fencedAccept("stopped"))
	require.NoError(t, err)
	start.fenceWake(accepted)
	stop, err := json.Marshal(map[string]any{"id": "sbx", "status": "stopping", "version": 6})
	require.NoError(t, err)
	sandbox.stopAccepted(stop, sandbox.noteSubmission())
	pending := true
	// When a frame of the cancelled start, at 5, still says pending.
	sandbox.observeWait(wakeFrame("stopped", 5, &pending))
	// Then the stop's clear stands; a newer frame is taken.
	require.False(t, sandbox.Info().StartPending)
	sandbox.observeWait(wakeFrame("stopped", 7, &pending))
	require.True(t, sandbox.Info().StartPending)
}

func TestFenceWake_whenAnOlderWakes202ArrivesLate_keepsTheNewerWake(t *testing.T) {
	for name, stopVersion := range map[string]int{"no stop": 0, "a stop older than both": 4, "a stop between them": 6} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given (after the stop, if any) a wake accepted at 7, deadline
				// in an hour, whose 202 the handle adopted first.
				sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
				newer := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
				adopt := func(fields map[string]any) {
					body, err := json.Marshal(fields)
					require.NoError(t, err)
					w, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
					require.NoError(t, err)
					w.fenceWake(body)
				}
				var stop stopMark
				if stopVersion != 0 {
					body, err := json.Marshal(map[string]any{"id": "sbx", "status": "stopping", "version": stopVersion})
					require.NoError(t, err)
					_, stop = sandbox.stopAccepted(body, sandbox.noteSubmission())
				}
				adopt(map[string]any{
					"id": "sbx", "status": "stopped", "version": 7, "start_pending": true,
					"start_timeout_at": newer.Format(time.RFC3339),
				})

				// When the late 202 of a wake accepted at 5 arrives, saying it
				// timed out, and then the stop's wait (if any) ends.
				adopt(map[string]any{
					"id": "sbx", "status": "stopped", "version": 5, "start_pending": false, "start_timeout_at": wakeDeadline,
				})
				if stopVersion != 0 {
					sandbox.clearPendingStart(stop)
				}

				// Then the newer wake's fields stand, its version stays the
				// accepted one, and no stop older than it cleared it.
				info := sandbox.Info()
				require.True(t, info.StartPending)
				require.True(t, newer.Equal(info.StartTimeoutAt))
				sandbox.mu.RLock()
				defer sandbox.mu.RUnlock()
				require.Equal(t, int64(7), sandbox.wakeVersion)
			})
		})
	}
}

func TestStopAccepted_whenAnOlderStops202ArrivesLate_keepsTheNewerWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a wake accepted at 7, deadline in an hour, that the handle
		// adopted before the 202 of a stop the server accepted at 6.
		sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
		newer := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		accepted, err := json.Marshal(map[string]any{
			"id": "sbx", "status": "stopped", "version": 7, "start_pending": true,
			"start_timeout_at": newer.Format(time.RFC3339),
		})
		require.NoError(t, err)
		start, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		start.fenceWake(accepted)
		stopped, err := json.Marshal(map[string]any{"id": "sbx", "status": "stopping", "version": 6})
		require.NoError(t, err)

		// When the stop's 202 arrives, and then its wait ends.
		_, mark := sandbox.stopAccepted(stopped, sandbox.noteSubmission())
		afterAccept := sandbox.Info()
		sandbox.clearPendingStart(mark)

		// Then neither clears the newer wake.
		for _, info := range []SandboxInfo{afterAccept, sandbox.Info()} {
			require.True(t, info.StartPending)
			require.True(t, newer.Equal(info.StartTimeoutAt))
		}
	})
}

func TestWakeEvents_whenAFencedWaitReachesAFailedBatchRead_itReadsTheSandboxItself(t *testing.T) {
	failures := map[string]func(t *testing.T, w http.ResponseWriter){
		"503": func(t *testing.T, w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
			writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "message": "busy"})
		},
		"403": func(t *testing.T, w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			writeJSON(t, w, map[string]string{"code": "FORBIDDEN", "message": "no"})
		},
		"empty 200": func(t *testing.T, w http.ResponseWriter) { writeJSON(t, w, map[string]any{"sandboxes": []any{}}) },
	}
	for name, fail := range failures {
		for budgetName, budget := range map[string]time.Duration{"budget": time.Minute, "wait forever": WaitForever} {
			t.Run(name+"/"+budgetName, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { fencedWaitReachesAFailedBatchRead(t, fail, budget) })
			})
		}
	}
}

// fencedWaitReachesAFailedBatchRead has a fenced start's report reach the
// stored failure of a batch-wait read of the same report.
func fencedWaitReachesAFailedBatchRead(t *testing.T, fail func(*testing.T, http.ResponseWriter), budget time.Duration) {
	// Given two unfenced resumes whose stopped reports went out together in
	// one batch-wait that failed, and a fenced start of the first sandbox,
	// which a plain read finds running at 8.
	var mu sync.Mutex
	batches := 0
	plain := map[string]int{}
	sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			id := strings.Split(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/")[0]
			accepted := map[string]any{"id": id, "status": "resuming"}
			if strings.HasSuffix(r.URL.Path, "/start") {
				accepted = fencedAccept("stopped")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(accepted))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/sandboxes/batch-wait" {
			mu.Lock()
			batches++
			mu.Unlock()
			fail(t, w)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
		mu.Lock()
		plain[id]++
		mu.Unlock()
		writeJSON(t, w, wakeDetail("running", 8, map[string]any{"id": id, "start_pending": false}))
	})
	source := &idSource{}
	sandbox.client.stateSource = source
	resumes := make(chan error, 2)
	for _, id := range []string{"sbx", "sbxtwo"} {
		handle, err := sandbox.client.lifecycleSandbox(id)
		require.NoError(t, err)
		go func() { resumes <- handle.Resume(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
	}
	synctest.Wait()
	starting, err := sandbox.client.lifecycleSandbox("sbx")
	require.NoError(t, err)
	started := make(chan error, 1)
	go func() { started <- starting.Start(t.Context(), &LifecycleWaitOptions{Timeout: budget}) }()
	synctest.Wait()
	source.mu.Lock()
	watches := source.watches["sbx"]
	source.mu.Unlock()
	require.Len(t, watches, 2)
	stopped := stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 7}
	watches[0] <- stopped
	source.send("sbxtwo", stopped)
	time.Sleep(2 * confirmWindow)
	synctest.Wait()
	mu.Lock()
	require.Equal(t, 1, batches)
	mu.Unlock()

	// When the start's timeout frame reports the state the failed
	// batch-wait was reading.
	watches[1] <- timedOutFrame(7)
	time.Sleep(time.Second)

	// Then the start read its sandbox itself, and that read decided it.
	select {
	case startErr := <-started:
		require.NoError(t, startErr)
	default:
		t.Fatal("the start is still waiting")
	}
	mu.Lock()
	require.Equal(t, 1, plain["sbx"])
	mu.Unlock()
	require.Equal(t, SandboxStateStarted, starting.State())
}

func TestWake_whenABatchItemSendsANullDeadline_clearsTheHandlesDeadline(t *testing.T) {
	// Given a handle whose start was accepted at version 5 with a deadline.
	sandbox, _ := acceptedStartSandbox(t, fencedAccept("stopped"))
	require.False(t, sandbox.Info().StartTimeoutAt.IsZero())
	wait, err := sandbox.newWait("stop", []SandboxState{SandboxStateStopped})
	require.NoError(t, err)
	raw, err := json.Marshal(wakeDetail("stopped", 6, map[string]any{"start_pending": true, "start_timeout_at": nil}))
	require.NoError(t, err)
	item, err := parseSandbox(raw)
	require.NoError(t, err)

	// When a newer batch item says the start has no deadline.
	_, err = wait.acceptBatchItem(item)
	require.NoError(t, err)

	// Then the deadline is cleared; the start is still pending.
	info := sandbox.Info()
	require.True(t, info.StartPending)
	require.True(t, info.StartTimeoutAt.IsZero())
}
