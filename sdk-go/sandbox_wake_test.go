// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	wakeDeadline     = "2026-12-23T00:00:00Z"
	wakeStillWaiting = "sandbox sbx is still waiting to start; it will start when capacity frees up, or call Stop to cancel"
)

// wakeCall is a start, resume or restart: the action, its resting state and
// the call.
type wakeCall struct {
	action string
	rest   string
	call   func(*Sandbox, context.Context, *LifecycleWaitOptions) error
}

func wakeActions() []wakeCall {
	return []wakeCall{
		{"start", "stopped", (*Sandbox).Start},
		{"resume", "paused", (*Sandbox).Resume},
		{"restart", "stopped", (*Sandbox).Restart},
	}
}

// wakeDetail is a read of the sandbox at a version; fields override it.
func wakeDetail(status string, version int, fields map[string]any) map[string]any {
	detail := sandboxFixture("sbx")
	detail["status"], detail["version"] = status, version
	for key, value := range fields {
		detail[key] = value
	}
	return detail
}

// wakeServer answers the wake with accepted (HTTP 202) and each read with the
// next of reads, the last repeating. It counts the reads.
func wakeServer(t *testing.T, accepted map[string]any, reads ...map[string]any) (*Sandbox, *int) {
	t.Helper()
	var mu sync.Mutex
	count := 0
	sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(accepted))
			return
		}
		mu.Lock()
		read := reads[min(count, len(reads)-1)]
		count++
		mu.Unlock()
		writeJSON(t, w, read)
	})
	return sandbox, &count
}

func fencedAccept(status string) map[string]any {
	return map[string]any{
		"id": "sbx", "status": status, "version": 5, "start_pending": true, "start_timeout_at": wakeDeadline,
	}
}

func TestWake_whenReadsShowStaleThenPendingThenRunning_succeeds(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake whose first read predates it (carrying the
				// previous attempt's queue timeout), then a pending one, then running.
				sandbox, reads := wakeServer(t, fencedAccept(wake.rest),
					wakeDetail(wake.rest, 4, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}),
					wakeDetail(wake.rest, 5, map[string]any{"start_pending": true}),
					wakeDetail("running", 6, map[string]any{"start_pending": false}),
				)
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then the stale and the pending reads kept it waiting.
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
				require.Equal(t, 3, *reads)
				info := sandbox.Info()
				require.False(t, info.StartPending)
				require.Empty(t, info.LastError)
			})
		})
	}
}

func TestWake_whenAReadShowsTheQueueTimedOut_returnsQueueTimeoutError(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake the server sent back to rest.
				sandbox, _ := wakeServer(t, fencedAccept(wake.rest), wakeDetail(wake.rest, 6, map[string]any{
					"start_pending": false, "last_error": "QUEUE_TIMEOUT", "error": "no capacity",
				}))
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
				require.EqualError(t, err, "daytona: "+wake.action+" of sandbox sbx timed out in the queue; the sandbox is "+
					string(sandboxState(wake.rest))+" (CONFLICT, HTTP 409)")
				require.Equal(t, wake.action, queued.Operation)
				require.Equal(t, wake.rest, queued.RawState)
				deadline, parseErr := time.Parse(time.RFC3339, wakeDeadline)
				require.NoError(t, parseErr)
				require.True(t, deadline.Equal(queued.TimeoutAt))
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.ErrorIs(t, err, ErrTimeout)
				require.ErrorIs(t, err, ErrConflict)
				require.Equal(t, SandboxLastErrorQueueTimeout, sandbox.Info().LastError)
				require.Equal(t, "QUEUE_TIMEOUT", sandbox.Info().RawLastError)
			})
		})
	}
}

func TestWake_whenTheWakeSettlesWithoutAQueueTimeout_returnsTerminalStateError(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake that returned to rest for another reason.
				sandbox, _ := wakeServer(t, fencedAccept(wake.rest), wakeDetail(wake.rest, 6, map[string]any{
					"start_pending": false, "error": "boot failed",
				}))
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, "boot failed", terminal.Reason)
				var queued *QueueTimeoutError
				require.NotErrorAs(t, err, &queued)
				require.NotErrorIs(t, err, ErrTimeout)
			})
		})
	}
}

func TestWake_whenTheBudgetRunsOutWhilePending_saysItIsStillWaiting(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake that stays pending.
				sandbox, _ := wakeServer(t, fencedAccept(wake.rest),
					wakeDetail(wake.rest, 5, map[string]any{"start_pending": true}))
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: 3 * time.Second})
				// Then
				require.ErrorIs(t, err, ErrRequestTimeout)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, wakeStillWaiting, detail.Message)
				require.True(t, sandbox.Info().StartPending)
			})
		})
	}
}

func TestWake_whileTheWakeIsPending_readsItOneThenTwoSecondsApart(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake read pending four times, then running.
				var mu sync.Mutex
				var reads []time.Time
				pending := wakeDetail(wake.rest, 5, map[string]any{"start_pending": true})
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
						return
					}
					mu.Lock()
					reads = append(reads, time.Now())
					count := len(reads)
					mu.Unlock()
					if count > 4 {
						writeJSON(t, w, wakeDetail("running", 6, map[string]any{"start_pending": false}))
						return
					}
					writeJSON(t, w, pending)
				})
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
				// Then the pending reads are spaced 1 s, then 2 s.
				require.NoError(t, err)
				mu.Lock()
				defer mu.Unlock()
				require.Len(t, reads, 5)
				var gaps []time.Duration
				for i := 1; i < len(reads); i++ {
					gaps = append(gaps, reads[i].Sub(reads[i-1]))
				}
				require.Equal(t, []time.Duration{time.Second, 2 * time.Second, 2 * time.Second, 2 * time.Second}, gaps)
			})
		})
	}
}

// readTimeout is a read that timed out on the client.
type readTimeout struct{}

func (readTimeout) Error() string   { return "read timed out" }
func (readTimeout) Timeout() bool   { return true }
func (readTimeout) Temporary() bool { return true }

func TestWake_whenTheBudgetRunsOutAfterAReadTimedOut_saysItIsStillWaiting(t *testing.T) {
	for _, wake := range wakeActions() {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a fenced wake read pending once, whose later reads all
				// time out on the client.
				sandbox, _ := wakeServer(t, fencedAccept(wake.rest),
					wakeDetail(wake.rest, 5, map[string]any{"start_pending": true}))
				server, reads := sandbox.client.http.Transport, 0
				sandbox.client.http.Transport = waitRetryTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						if reads++; reads > 1 {
							return nil, readTimeout{}
						}
					}
					return server.RoundTrip(r)
				})
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: 10 * time.Second})
				// Then the budget's timeout says the sandbox may still start,
				// and keeps the read's timeout as its cause.
				require.ErrorIs(t, err, ErrRequestTimeout)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, wakeStillWaiting, detail.Message)
				require.ErrorIs(t, err, ErrClientTimeout)
				require.Greater(t, reads, 2)
			})
		})
	}
}

func TestWake_whenTheServerReportsNoVersion_keepsTodaysBehavior(t *testing.T) {
	for _, wake := range wakeActions()[:2] {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given an older server's answer and a stopped read carrying a
				// queue timeout.
				sandbox, _ := wakeServer(t, map[string]any{"id": "sbx", "status": wake.rest},
					wakeDetail("stopped", 6, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"}))
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: 3 * time.Second})
				// Then a start waits out its budget and a resume fails on stopped,
				// as before: neither is a queue timeout.
				var queued *QueueTimeoutError
				require.NotErrorAs(t, err, &queued)
				if wake.action == "start" {
					require.ErrorIs(t, err, ErrRequestTimeout)
					require.NotContains(t, err.Error(), "still waiting to start")
				} else {
					var terminal *SandboxTerminalStateError
					require.ErrorAs(t, err, &terminal)
					require.Equal(t, SandboxStateStopped, terminal.State)
				}
			})
		})
	}
}

func TestWake_whenTheAcceptedBodyIsMalformed_waitsWithoutAFence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given an answer whose wake fields are all malformed, and a read that
		// a fence would ignore as stale.
		sandbox, _ := wakeServer(t, map[string]any{
			"id": "sbx", "status": "stopped", "version": "five", "start_pending": "yes", "start_timeout_at": 5,
		}, wakeDetail("running", 1, nil))
		// When
		err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
		// Then the call does not fail and the read counts.
		require.NoError(t, err)
		require.False(t, sandbox.Info().StartPending)
		require.True(t, sandbox.Info().StartTimeoutAt.IsZero())
	})
}
