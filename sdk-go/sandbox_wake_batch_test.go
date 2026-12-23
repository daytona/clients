// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/events"
)

func TestWake_whenFiveFencedStartsWaitWithEventsOff_theyShareUnheldBatchWaitRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given five fenced starts with events off, whose batch-wait items
		// show each start pending, then given up by the queue.
		ids := []string{"sbx", "sbx1", "sbx2", "sbx3", "sbx4"}
		var mu sync.Mutex
		var batches []*http.Request
		rounds := map[string]int{}
		plain := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				accepted := fencedAccept("stopped")
				accepted["id"] = strings.Split(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/")[0]
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(accepted))
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path != "/sandboxes/batch-wait" {
				plain++
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			batches = append(batches, r)
			items := []any{}
			for id := range strings.SplitSeq(r.URL.Query().Get("ids"), ",") {
				rounds[id]++
				fields := map[string]any{"start_pending": true}
				version := 6
				if rounds[id] > 1 {
					fields = map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}
					version = 7
				}
				item := wakeDetail("stopped", version, fields)
				item["id"] = id
				items = append(items, item)
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
		})
		handles := make([]*Sandbox, len(ids))
		done := make(chan error, len(ids))
		for index, id := range ids {
			handle, err := sandbox.client.lifecycleSandbox(id)
			require.NoError(t, err)
			handles[index] = handle
			go func() { done <- handle.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
		}

		// When
		errs := make([]error, 0, len(ids))
		for range ids {
			errs = append(errs, <-done)
		}

		// Then each start returns the queue's timeout, judged from its items'
		// wake fields, in unheld rounds they share, with no plain read.
		for _, err := range errs {
			var queued *QueueTimeoutError
			require.ErrorAs(t, err, &queued)
		}
		for _, handle := range handles {
			require.Equal(t, SandboxLastErrorQueueTimeout, handle.Info().LastError)
			require.False(t, handle.Info().StartPending)
		}
		mu.Lock()
		defer mu.Unlock()
		require.Zero(t, plain)
		shared := false
		for _, batch := range batches {
			query := batch.URL.Query()
			require.Empty(t, query.Get("wait"))
			require.Empty(t, query.Get("timeout_ms"))
			shared = shared || strings.Contains(query.Get("ids"), ",")
		}
		require.True(t, shared)
		require.Less(t, len(batches), 2*len(ids))
		for _, id := range ids {
			require.Equal(t, 2, rounds[id], id)
		}
	})
}

func TestWake_whenABatchItemCannotDecideAFencedWake_readsTheSandboxItself(t *testing.T) {
	for name, item := range map[string]map[string]any{
		// An older server's item: no start_pending.
		"item without start_pending": {"version": 6},
		// A state overlay that does not match the sandbox: version 0.
		"item at version 0": {"version": 0, "start_pending": false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced start with events off whose batch-wait item
				// shows the sandbox running (which would end the wait), and
				// whose plain read shows the queue gave the start up.
				var mu sync.Mutex
				var paths []string
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
						return
					}
					mu.Lock()
					paths = append(paths, r.URL.Path)
					mu.Unlock()
					if r.URL.Path == "/sandboxes/batch-wait" {
						detail := sandboxFixture("sbx")
						detail["status"] = "running"
						maps.Copy(detail, item)
						writeJSON(t, w, map[string]any{"sandboxes": []any{detail}})
						return
					}
					writeJSON(t, w, wakeDetail("stopped", 7, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}))
				})

				// When
				err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})

				// Then the item decided nothing: one plain read of the sandbox,
				// unheld, ended the start with the queue's timeout.
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued, fmt.Sprint(paths))
				require.Equal(t, []string{"/sandboxes/batch-wait", "/sandboxes/sbx"}, paths)
				info := sandbox.Info()
				require.Equal(t, SandboxStateStopped, info.State)
				require.Equal(t, SandboxLastErrorQueueTimeout, info.LastError)
			})
		})
	}
}

func TestWakeEvents_whenAFencedWaitHasNoBudgetForItsOwnRead_theDeadlineRuleDecides(t *testing.T) {
	for name, test := range map[string]struct {
		item    map[string]any
		refuted bool
		check   func(t *testing.T, sandbox *Sandbox, err error)
	}{
		// The stored batch-wait item cannot decide the wake: the report does.
		"item without start_pending": {
			item: map[string]any{"version": 9},
			check: func(t *testing.T, _ *Sandbox, err error) {
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
			},
		},
		"item at version 0": {
			item: map[string]any{"version": 0, "start_pending": false},
			check: func(t *testing.T, _ *Sandbox, err error) {
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
			},
		},
		// A report this wait's own read already refuted times out.
		"item without start_pending, report refuted before": {
			item: map[string]any{"version": 9}, refuted: true,
			check: func(t *testing.T, _ *Sandbox, err error) {
				require.ErrorIs(t, err, ErrRequestTimeout)
				var queued *QueueTimeoutError
				require.NotErrorAs(t, err, &queued)
			},
		},
		// An item with the wake fields decides by what it shows.
		"item with the wake fields": {
			item: map[string]any{"version": 9, "start_pending": false},
			check: func(t *testing.T, sandbox *Sandbox, err error) {
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.Info().State)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a timeout report whose stored read is a batch-wait item
				// showing the sandbox running, and a fenced start on it whose
				// budget is spent.
				gets := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					gets++
					w.WriteHeader(http.StatusInternalServerError)
				})
				detail := sandboxFixture("sbx")
				detail["status"] = "running"
				maps.Copy(detail, test.item)
				raw, err := json.Marshal(detail)
				require.NoError(t, err)
				item, err := parseSandbox(raw)
				require.NoError(t, err)
				book := sandbox.client.confirmations()
				book.acquire(sandbox.id)
				t.Cleanup(func() { book.release(sandbox.id) })
				report := timedOutFrame(7)
				r := &confirmReport{
					key: reportKey(report), version: 7, has: true, reads: 2, lastAt: time.Now().Add(-time.Second),
					read: &confirmFetch{batched: true, found: true, item: item, factor: 1},
				}
				book.ids[sandboxIdentity("sbx")].report = r
				start, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				accepted, err := json.Marshal(fencedAccept("stopped"))
				require.NoError(t, err)
				start.fenceWake(accepted)
				start.deadline = time.Now()
				source := newTrickleSource()
				ch, release, live := source.watch(t.Context(), sandbox.id, "")
				t.Cleanup(release)
				o := &waitObserver{
					w: start, retry: &waitReadRetry{}, report: report, reportKey: reportKey(report),
					watch: sandboxWatch{events: ch, activity: live},
				}
				t.Cleanup(o.stopReading)
				if test.refuted {
					o.judged, o.judgedReads = r, 1
				}
				time.Sleep(time.Millisecond)

				// When
				decided, err := o.confirmRead(t.Context(), false)

				// Then no read was made, and the deadline rule (or the item)
				// decided.
				require.True(t, decided)
				require.Zero(t, gets)
				test.check(t, sandbox, err)
			})
		})
	}
}

// readingFramesSource is a source whose one watch reads in batches while it
// still delivers the frames sent on frames.
type readingFramesSource struct {
	frames chan stateObservation
}

func (s readingFramesSource) watch(context.Context, string, string) (<-chan stateObservation, func(), events.WatchLiveness) {
	return s.frames, func() {}, events.WatchLiveness{
		Jitter:  func(d time.Duration) time.Duration { return d },
		Reading: func() (bool, <-chan struct{}) { return true, make(chan struct{}) },
	}
}

func TestWake_whenATargetFrameArrivesDuringAFencedWaitsOwnRead_endsOnTheFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a fenced start read in batches whose item cannot decide it
		// (no start_pending), and a plain read of its own that hangs; while
		// that read is out, the socket delivers running at version 6.
		source := readingFramesSource{frames: make(chan stateObservation, 4)}
		release := make(chan struct{})
		defer close(release)
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
				return
			}
			if r.URL.Path == "/sandboxes/batch-wait" {
				writeJSON(t, w, map[string]any{"sandboxes": []any{wakeDetail("stopped", 5, nil)}})
				return
			}
			notPending := false
			source.frames <- wakeFrame("running", 6, &notPending)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		sandbox.client.stateSource = source
		started := time.Now()

		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})

		// Then the frame ended the wait at once; the read was abandoned.
		require.NoError(t, err)
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Less(t, time.Since(started), 10*time.Second)
	})
}
