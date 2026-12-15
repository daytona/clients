// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapacity_whenBudgetOrBackoffVaries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wait   time.Duration
		posts  int
		spent  time.Duration
		accept bool
	}{
		{"default", 0, 9, 55 * time.Second, false},
		{"short", time.Second, 1, 0, false},
		{"finite", 7 * time.Second, 3, 3 * time.Second, false},
		{"forever", WaitForever, 12, 85 * time.Second, true},
		{"above timer maximum", 30 * 24 * time.Hour, 12, 85 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given repeated capacity refusals without a hint.
				posts := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					posts++
					if tc.accept && posts == tc.posts {
						writeJSON(t, w, map[string]string{"id": "sbx", "status": "running"})
						return
					}
					capacityRefusal(t, w, 503, CodeServiceUnavailable)
				})
				started := time.Now()
				// When bounded or unlimited retries run.
				_, err := sandbox.client.Create(t.Context(), "", &CreateOptions{Wait: tc.wait})
				// Then the fallback doubles from 1s to 10s and admits no late retry.
				if tc.accept {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, ErrServiceUnavailable)
					var failure *Error
					require.ErrorAs(t, err, &failure)
					require.Equal(t, "capacity-trace", failure.TraceID)
				}
				require.Equal(t, tc.posts, posts)
				require.Equal(t, tc.spent, time.Since(started))
			})
		})
	}
}

func TestCapacity_whenAcceptedSubmissionOutlastsBudget_stillWaits(t *testing.T) {
	for _, call := range capacityCalls() {
		t.Run(call.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given an admitted retry whose accepted response arrives after
				// the SDK budget (but within the ordinary request timeout).
				posts, reads := 0, 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if capacityBuildResponse(t, w, r) {
						return
					}
					if r.Method == http.MethodGet {
						reads++
						writeJSON(t, w, sandboxFixture("sbx"))
						return
					}
					posts++
					if posts == 1 {
						capacityRefusal(t, w, 503, CodeServiceUnavailable)
						return
					}
					<-time.After(3 * time.Second)
					writeJSON(t, w, map[string]string{"id": "sbx", "status": "pending"})
				})
				started := time.Now()
				// When the second POST outlasts a two-second admission window.
				err := call.call(t.Context(), sandbox, 2*time.Second)
				// Then its actual acceptance is never replaced by the old 503.
				require.NoError(t, err)
				require.Equal(t, 4*time.Second, time.Since(started))
				require.Equal(t, 2, posts)
				require.Equal(t, 1, reads)
			})
		})
	}
}

func TestCapacity_whenReadinessUsesRemainingBudget(t *testing.T) {
	for _, call := range capacityCalls() {
		t.Run(call.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a refused POST, a successful retry, and a held readiness
				// read that lasts until its context ends.
				posts := 0
				var readHold string
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if capacityBuildResponse(t, w, r) {
						return
					}
					if r.Method == http.MethodGet {
						readHold = r.URL.Query().Get("timeout_ms")
						<-r.Context().Done()
						return
					}
					posts++
					if posts == 1 {
						<-time.After(time.Second)
						capacityRefusal(t, w, 503, CodeServiceUnavailable)
						return
					}
					<-time.After(time.Second)
					writeJSON(t, w, map[string]any{"id": "sbx", "status": "pending", "wait_cap_seconds": 1})
				})
				started := time.Now()
				// When a five-second budget charges only the refusal and pause.
				err := call.call(t.Context(), sandbox, 5*time.Second)
				// Then acceptance takes no budget; creates also subtract the hold cap.
				readiness := 2 * time.Second
				if call.name == "start" || call.name == "resume" ||
					call.name == "start by id" || call.name == "resume by id" {
					require.ErrorIs(t, err, ErrRequestTimeout)
					readiness = 3 * time.Second
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, 3*time.Second+readiness, time.Since(started))
				require.Equal(t, strconv.FormatInt(readiness.Milliseconds(), 10), readHold)
				require.Equal(t, 2, posts)
			})
		})
	}
}

func TestCapacity_whenCallerOrClientEndsDuringPause(t *testing.T) {
	for _, end := range []string{"cancel", "deadline", "close"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a refused create whose retry pause is interrupted.
				posts := 0
				refused := make(chan struct{})
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					posts++
					capacityRefusal(t, w, 503, CodeServiceUnavailable)
					close(refused)
				})
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				go func() {
					<-refused
					synctest.Wait()
					switch end {
					case "cancel":
						cancel()
					case "close":
						assert.NoError(t, sandbox.client.Close())
					case "deadline":
					}
				}()
				// When submission waits to retry.
				_, err := sandbox.client.Create(ctx, "", nil)
				// Then cancellation/closure stays reachable, with no second POST.
				want := context.Canceled
				switch end {
				case "deadline":
					want = context.DeadlineExceeded
				case "close":
					want = ErrClientClosed
				case "cancel":
				}
				require.ErrorIs(t, err, want)
				require.Equal(t, 1, posts)
			})
		})
	}
}

func TestCapacity_whenFirstAttemptIsAccepted_readinessGetsFullBudget(t *testing.T) {
	for _, call := range capacityCalls() {
		t.Run(call.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a slow accepted POST with no capacity refusal or hold cap.
				var readHold string
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if capacityBuildResponse(t, w, r) {
						return
					}
					if r.Method == http.MethodGet {
						readHold = r.URL.Query().Get("timeout_ms")
						<-r.Context().Done()
						return
					}
					<-time.After(3 * time.Second)
					writeJSON(t, w, map[string]string{"id": "sbx", "status": "pending"})
				})
				started := time.Now()
				// When readiness has a five-second budget.
				err := call.call(t.Context(), sandbox, 5*time.Second)
				// Then all five seconds follow acceptance, including start/resume.
				if call.name == "start" || call.name == "resume" ||
					call.name == "start by id" || call.name == "resume by id" {
					require.ErrorIs(t, err, ErrRequestTimeout)
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, "5000", readHold)
				require.Equal(t, 8*time.Second, time.Since(started))
			})
		})
	}
}
