// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plainWakeSandbox is a fenced start whose events are off, on a server whose
// batch-wait answers carry items (nil: one without start_pending), so
// each batched answer has the wait read its sandbox itself; the first plain
// read is answered by refuse, the later ones with the queue's timeout. It
// records when each plain read arrived.
func plainWakeSandbox(t *testing.T, items []any, refuse func(http.ResponseWriter)) (*Sandbox, *[]time.Time) {
	t.Helper()
	var mu sync.Mutex
	var reads []time.Time
	sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
			return
		}
		if r.URL.Path == "/sandboxes/batch-wait" {
			assert.Empty(t, r.URL.Query().Get("wait"), "a fenced wait's batch-wait round is unheld")
			if items == nil {
				items = []any{wakeDetail("stopped", 6, nil)}
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
			return
		}
		assert.Equal(t, "/sandboxes/sbx", r.URL.Path)
		mu.Lock()
		reads = append(reads, time.Now())
		first := len(reads) == 1
		mu.Unlock()
		if first {
			refuse(w)
			return
		}
		writeJSON(t, w, wakeDetail("stopped", 6, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}))
	})
	return sandbox, &reads
}

func TestWake_whenAPlainReadIsRefusedWithARetryHint_retriesAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a first read refused with a 503 and a three-second hint.
		sandbox, reads := plainWakeSandbox(t, nil, func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "3")
			capacityRefusal(t, w, http.StatusServiceUnavailable, CodeServiceUnavailable)
		})
		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
		// Then the next plain read came with the first batched answer after
		// the hint, and saw the queue's timeout.
		var queued *QueueTimeoutError
		require.ErrorAs(t, err, &queued)
		require.Len(t, *reads, 2)
		gap := (*reads)[1].Sub((*reads)[0])
		require.GreaterOrEqual(t, gap, 3*time.Second)
		require.Less(t, gap, 3*time.Second+batchMaxInterval)
	})
}

func TestWake_whenTheBatchOmitsTheSandboxAndAPlainReadHasARetryHint_retriesAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given batch-wait answers that omit the sandbox, and a first plain
		// read refused with a 503 and a three-second hint.
		sandbox, reads := plainWakeSandbox(t, []any{}, func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "3")
			capacityRefusal(t, w, http.StatusServiceUnavailable, CodeServiceUnavailable)
		})
		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
		// Then the omissions did not send the plain read again before the
		// hint passed.
		var queued *QueueTimeoutError
		require.ErrorAs(t, err, &queued)
		require.Len(t, *reads, 2)
		gap := (*reads)[1].Sub((*reads)[0])
		require.GreaterOrEqual(t, gap, 3*time.Second)
		require.Less(t, gap, 3*time.Second+batchMaxInterval)
	})
}

func TestWake_whenAPlainReadFailsForGood_endsTheWaitAtOnce(t *testing.T) {
	for name, test := range map[string]struct {
		status   int
		code     string
		sentinel error
	}{
		"limit exceeded": {http.StatusTooManyRequests, CodeLimitExceeded, ErrLimitExceeded},
		"bad request":    {http.StatusBadRequest, CodeBadRequest, ErrBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a first read refused for good.
				sandbox, reads := plainWakeSandbox(t, nil, func(w http.ResponseWriter) {
					capacityRefusal(t, w, test.status, test.code)
				})
				started := time.Now()
				// When
				err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then
				require.ErrorIs(t, err, test.sentinel)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, test.status, detail.StatusCode)
				require.Len(t, *reads, 1)
				require.Less(t, time.Since(started), time.Second)
			})
		})
	}
}

func TestWake_whenTheBatchDecidesDuringASlowPlainRead_takesThatAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a fenced start whose batch-wait rounds fail, except one that
		// shows it running while the wait's own slow plain read is in
		// flight, and whose plain read still shows the start pending.
		var mu sync.Mutex
		rounds := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept("stopped")))
				return
			}
			if r.URL.Path == "/sandboxes/batch-wait" {
				mu.Lock()
				rounds++
				round := rounds
				mu.Unlock()
				if round == 2 {
					writeJSON(t, w, map[string]any{"sandboxes": []any{wakeDetail("running", 7, map[string]any{"start_pending": false})}})
					return
				}
				capacityRefusal(t, w, http.StatusServiceUnavailable, CodeServiceUnavailable)
				return
			}
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
				return
			}
			writeJSON(t, w, wakeDetail("stopped", 5, map[string]any{"start_pending": true}))
		})
		started := time.Now()
		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: 2500 * time.Millisecond})
		// Then the batch's running answer, delivered during the plain read,
		// ends the wait when that read returns.
		require.NoError(t, err)
		require.Less(t, time.Since(started), 2500*time.Millisecond)
	})
}
