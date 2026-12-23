// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWake_sendsQueueTimeoutOnlyWhenSet(t *testing.T) {
	seconds := func(d time.Duration) *time.Duration { return &d }
	for name, test := range map[string]struct {
		timeout *time.Duration
		body    string
	}{
		"unset":   {nil, ""},
		"seconds": {seconds(30 * time.Second), `{"queue_timeout_seconds":30}`},
		"zero":    {seconds(0), `{"queue_timeout_seconds":0}`},
		"forever": {seconds(WaitForever), `{"queue_timeout_seconds":-1}`},
	} {
		for _, wake := range wakeActions() {
			t.Run(name+"/"+wake.action, func(t *testing.T) {
				// Given
				fake := newFakeServer(t, map[string]http.HandlerFunc{
					"POST /sandboxes/sbx/" + wake.action: jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
				})
				sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
				require.NoError(t, err)
				// When
				err = wake.call(sandbox, t.Context(), &LifecycleWaitOptions{Timeout: NoWait, QueueTimeout: test.timeout})
				// Then
				require.NoError(t, err)
				requests := fake.requests()
				require.Len(t, requests, 1)
				if test.body == "" {
					require.Empty(t, requests[0].Body)
				} else {
					require.JSONEq(t, test.body, string(requests[0].Body))
				}
			})
		}
	}
}

func TestWake_whenQueueTimeoutIsInvalidOrMisplaced_refusesWithoutARequest(t *testing.T) {
	fraction, whole := 1500*time.Millisecond, 30*time.Second
	calls := map[string]func(*Sandbox, *LifecycleWaitOptions) error{
		"start fraction": func(s *Sandbox, _ *LifecycleWaitOptions) error {
			return s.Start(t.Context(), &LifecycleWaitOptions{QueueTimeout: &fraction})
		},
		"resume negative": func(s *Sandbox, _ *LifecycleWaitOptions) error {
			negative := -2 * time.Second
			return s.Resume(t.Context(), &LifecycleWaitOptions{QueueTimeout: &negative})
		},
		"stop":   func(s *Sandbox, opts *LifecycleWaitOptions) error { return s.Stop(t.Context(), opts) },
		"pause":  func(s *Sandbox, opts *LifecycleWaitOptions) error { return s.Pause(t.Context(), opts) },
		"delete": func(s *Sandbox, opts *LifecycleWaitOptions) error { return s.Delete(t.Context(), opts) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			// When
			err = call(sandbox, &LifecycleWaitOptions{QueueTimeout: &whole})
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}

func TestRestart_whenRefusedForCapacity_returnsTheRefusalWithItsRetryHint(t *testing.T) {
	// Given a 503 with a retry hint.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			capacityRefusal(t, w, http.StatusServiceUnavailable, CodeServiceUnavailable)
		},
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})
	// Then it is not retried and keeps the hint.
	require.ErrorIs(t, err, ErrServiceUnavailable)
	var detail *Error
	require.ErrorAs(t, err, &detail)
	require.Equal(t, 7*time.Second, detail.RetryAfter)
	require.Len(t, fake.requests(), 1)
}

func TestWake_whenRefusedForCapacity_retriesWithTheSameBodyAndFencesTheAcceptedAttempt(t *testing.T) {
	queueTimeout := 30 * time.Second
	for _, wake := range wakeActions()[:2] {
		t.Run(wake.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a 503, then an accepted wake, then a read that predates
				// it and one that settles it.
				var mu sync.Mutex
				var bodies []string
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					if r.Method == http.MethodPost {
						data, err := io.ReadAll(r.Body)
						assert.NoError(t, err)
						bodies = append(bodies, string(data))
						if len(bodies) == 1 {
							w.Header().Set("Retry-After", "1")
							capacityRefusal(t, w, http.StatusServiceUnavailable, CodeServiceUnavailable)
							return
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusAccepted)
						assert.NoError(t, json.NewEncoder(w).Encode(fencedAccept(wake.rest)))
						return
					}
					reads++
					if reads == 1 {
						writeJSON(t, w, wakeDetail("running", 4, nil))
						return
					}
					writeJSON(t, w, wakeDetail(wake.rest, 6, map[string]any{
						"start_pending": false, "last_error": "QUEUE_TIMEOUT",
					}))
				})
				// When
				err := wake.call(sandbox, t.Context(), &LifecycleWaitOptions{
					Timeout: time.Minute, QueueTimeout: &queueTimeout,
				})
				// Then both attempts carried the queue timeout, and the fence
				// from the accepted one ignored the older running.
				var queued *QueueTimeoutError
				require.ErrorAs(t, err, &queued)
				require.Len(t, bodies, 2)
				for _, body := range bodies {
					require.JSONEq(t, `{"queue_timeout_seconds":30}`, body)
				}
				require.Equal(t, 2, reads)
			})
		})
	}
}

func TestParseWakeAccepted(t *testing.T) {
	deadline, err := time.Parse(time.RFC3339, wakeDeadline)
	require.NoError(t, err)
	pending := true
	for name, test := range map[string]struct {
		body string
		want wakeAccepted
	}{
		"empty":         {``, wakeAccepted{}},
		"not json":      {`nope`, wakeAccepted{}},
		"older server":  {`{"id":"sbx","status":"stopped"}`, wakeAccepted{status: "stopped"}},
		"null version":  {`{"version":null}`, wakeAccepted{}},
		"fraction":      {`{"version":1.5}`, wakeAccepted{}},
		"negative":      {`{"version":-1}`, wakeAccepted{}},
		"version 0":     {`{"version":0,"start_pending":true}`, wakeAccepted{startPending: &pending}},
		"too large":     {`{"version":1e300}`, wakeAccepted{}},
		"string fields": {`{"version":"5","start_pending":"yes","start_timeout_at":"soon"}`, wakeAccepted{}},
		"complete": {
			`{"status":"stopped","version":5,"start_pending":true,"start_timeout_at":"` + wakeDeadline + `"}`,
			wakeAccepted{
				status: "stopped", fence: wakeFence{version: 5, timeoutAt: deadline}, hasFence: true,
				startPending: &pending,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, test.want, parseWakeAccepted([]byte(test.body)))
		})
	}
}

func TestStart_whenThe202SaysVersion0_waitsAsForAnUnversionedWake(t *testing.T) {
	// Given a start accepted at version 0, then a sandbox that runs.
	running := sandboxFixture("sbx")
	running["status"], running["version"] = "running", 3
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/start": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			writeJSON(t, w, map[string]any{"id": "sbx", "status": "stopped", "version": 0, "start_pending": true})
		},
		"GET /sandboxes/sbx": jsonHandler(t, running),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)

	// When
	err = sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute})

	// Then no fence was armed: the read is held for running, as for an
	// older server's 202.
	require.NoError(t, err)
	var reads []url.Values
	for _, request := range fake.requests() {
		if request.Method == http.MethodGet {
			reads = append(reads, request.Query)
		}
	}
	require.Len(t, reads, 1)
	require.Equal(t, "running", reads[0].Get("wait"))
}

func TestFenceWake_whenThe202NamesNoVersion_takesItsWakeFieldsWithoutAFence(t *testing.T) {
	previous := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		body      map[string]any
		pending   bool
		deadline  string
		lastError string
	}{
		"version 0 with a deadline":    {map[string]any{"version": 0, "start_pending": true, "start_timeout_at": wakeDeadline}, true, wakeDeadline, ""},
		"no version with a deadline":   {map[string]any{"start_pending": true, "start_timeout_at": wakeDeadline}, true, wakeDeadline, ""},
		"version 0 without a deadline": {map[string]any{"version": 0, "start_pending": true}, true, "", ""},
		"version 0, nothing pending":   {map[string]any{"version": 0, "start_pending": false, "start_timeout_at": wakeDeadline}, false, "", ""},
		// An older server's bare 202 reports no wake: the handle keeps its own.
		"bare": {map[string]any{}, true, previous.Format(time.RFC3339), "QUEUE_TIMEOUT"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a handle whose last wake timed out in the queue.
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
			sandbox.mu.Lock()
			sandbox.info.LastError, sandbox.info.RawLastError = SandboxLastErrorQueueTimeout, "QUEUE_TIMEOUT"
			sandbox.info.StartPending, sandbox.info.StartTimeoutAt = true, previous
			sandbox.mu.Unlock()
			w, err := sandbox.newWait("start", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			test.body["id"], test.body["status"] = "sbx", "stopped"
			accepted, err := json.Marshal(test.body)
			require.NoError(t, err)

			// When a 202 without a usable version accepts the next one.
			w.fenceWake(accepted)

			// Then no fence is armed, but the handle takes the wake fields the
			// 202 carries and, with start_pending, drops the earlier error.
			require.Nil(t, w.wake)
			info := sandbox.Info()
			require.Equal(t, test.pending, info.StartPending)
			if test.deadline == "" {
				require.True(t, info.StartTimeoutAt.IsZero())
			} else {
				require.Equal(t, test.deadline, info.StartTimeoutAt.Format(time.RFC3339))
			}
			require.Equal(t, test.lastError, info.RawLastError)
			require.Equal(t, sandboxLastError(test.lastError), info.LastError)
		})
	}
}
