// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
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
