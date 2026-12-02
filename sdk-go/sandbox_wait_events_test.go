// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWait_whenEventTerminal_isConfirmedByOneRead(t *testing.T) {
	for _, status := range []string{"running", "booting", "failed", "lost", "deleting", "404", "500"} {
		t.Run(status, func(t *testing.T) {
			// Given: a live failed frame; the read that confirms it answers
			// status (booting keeps the wait on the socket, which then reports
			// running).
			var reads atomic.Int32
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				switch status {
				case "404":
					w.WriteHeader(http.StatusNotFound)
				case "500":
					w.WriteHeader(http.StatusInternalServerError)
				default:
					detail := sandboxFixture("sbx")
					detail["status"], detail["error"] = status, "fresh reason"
					writeJSON(t, w, detail)
				}
			}})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			source := &waitTestSource{events: make(chan stateObservation, 4)}
			source.events <- stateObservation{State: SandboxStateError, RawState: "failed"}
			if status == "booting" {
				source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
			}
			sandbox.client.stateSource = source
			// When
			err = sandbox.Wait(t.Context(), nil)
			// Then: one plain read, which decides.
			switch status {
			case "running", "booting":
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
			case "404":
				require.ErrorIs(t, err, ErrNotFound)
			case "500":
				// The read failed: the report itself is the outcome.
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, "failed", terminal.RawState)
			default:
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, status, terminal.RawState)
				require.Equal(t, "fresh reason", terminal.Reason)
			}
			require.Empty(t, fake.requests()[0].Query)
			require.EqualValues(t, 1, reads.Load())
			require.Empty(t, source.resubscribes())
			require.EqualValues(t, 1, source.released.Load())
		})
	}
}

func TestWait_whenTargetEventObserved_readsNothing(t *testing.T) {
	// Given: an event carrying the target state and no error message, on a
	// handle that holds an earlier error message.
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.info.Region = " Local "
	sandbox.info.Error = "an earlier failure"
	source := &waitTestSource{events: make(chan stateObservation, 1)}
	source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
	sandbox.client.stateSource = source
	// When
	err = sandbox.Wait(t.Context(), nil)
	// Then: no read follows, and the event clears the error message.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	require.Empty(t, sandbox.Info().Error)
	require.Empty(t, source.region)
	require.Empty(t, fake.requests())
}

func TestWait_whenTargetEventHasNoReason_clearsAReadReason(t *testing.T) {
	for _, status := range []string{"running", "stopped"} {
		t.Run(status, func(t *testing.T) {
			// Given: a full read that showed an error message, with the target
			// state or another one.
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
				detail := sandboxFixture("sbx")
				detail["status"] = status
				detail["error"] = "an earlier failure"
				writeJSON(t, w, detail)
			}})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			require.NoError(t, sandbox.Refresh(t.Context()))
			require.Equal(t, "an earlier failure", sandbox.Info().Error)
			sandbox.client.stateSource = eventSource(stateObservation{State: SandboxStateStarted, RawState: "running"})
			// When: a started event without a message decides the wait.
			err = sandbox.Wait(t.Context(), nil)
			// Then: the event's absent message clears the read's, with no read.
			require.NoError(t, err)
			require.Empty(t, sandbox.Info().Error)
			require.Len(t, reads(fake), 1)
		})
	}
}

func TestDelete_whenGone_keepsOnlyAReasonReadWithDestroyed(t *testing.T) {
	for _, test := range []struct {
		status string
		kept   string
	}{{"deleted", "an earlier failure"}, {"running", ""}} {
		t.Run(test.status, func(t *testing.T) {
			// Given: a read that showed a message, then a delete whose events
			// report the sandbox no longer present.
			var served atomic.Int32
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"DELETE /sandboxes/sbx": jsonHandler(t, map[string]string{}),
				"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
					served.Add(1)
					detail := sandboxFixture("sbx")
					detail["status"] = test.status
					detail["error"] = "an earlier failure"
					writeJSON(t, w, detail)
				},
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			require.NoError(t, sandbox.Refresh(t.Context()))
			sandbox.client.stateSource = eventSource(stateObservation{NotFound: true})
			// When
			err = sandbox.Delete(t.Context(), nil)
			// Then: a 404 carries no message; only one read with destroyed stays.
			require.NoError(t, err)
			require.Equal(t, SandboxStateDestroyed, sandbox.State())
			require.Equal(t, test.kept, sandbox.Info().Error)
			require.EqualValues(t, 1, served.Load())
		})
	}
}

func TestResume_whenMacOSTargetEventObserved_refreshIsBestEffort(t *testing.T) {
	for _, status := range []string{"stopping", "500"} {
		t.Run(status, func(t *testing.T) {
			// Given: the read after a macOS resume's event fails, or shows a
			// state that is not the target before a later read does.
			var served atomic.Int32
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/resume": jsonHandler(t, map[string]string{}),
				"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
					if status == "500" {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					detail := sandboxFixture("sbx")
					detail["class"] = "macos"
					detail["mac_boot_mode"] = "warm"
					if served.Add(1) == 1 {
						detail["status"] = status
					}
					writeJSON(t, w, detail)
				},
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.Class = SandboxClassMacOS
			source := &waitTestSource{events: make(chan stateObservation, 1)}
			source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
			sandbox.client.stateSource = source
			// When
			err = sandbox.Resume(t.Context(), nil)
			// Then
			require.NoError(t, err)
			require.Equal(t, SandboxStateStarted, sandbox.State())
			if status == "500" {
				require.Len(t, reads(fake), 1)
			} else {
				require.Len(t, reads(fake), 2)
				require.Equal(t, MacBootMode("warm"), sandbox.Info().MacBootMode)
			}
		})
	}
}

func TestWait_whenEventsSilent_reSubscribesOnceAtTheFinalCheck(t *testing.T) {
	for _, test := range []struct {
		budget, at time.Duration
	}{
		{time.Second, 750 * time.Millisecond},
		{time.Minute, 45 * time.Second},
	} {
		t.Run(test.budget.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a socket that stays open and silent.
				began := time.Now()
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads++
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				source := &waitTestSource{events: make(chan stateObservation), lastFrame: time.Now}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: test.budget})
				// Then: one re-subscribe when min(15 s, budget/4) is left, and no
				// read: the socket decides while it is open.
				require.ErrorIs(t, err, ErrRequestTimeout)
				require.Equal(t, test.budget, time.Since(began))
				resubscribes := source.resubscribes()
				require.Len(t, resubscribes, 1)
				require.Equal(t, test.at, resubscribes[0].Sub(began))
				require.Zero(t, reads)
			})
		})
	}
}

func TestWait_whenTheFinalCheckIsAnswered_decides(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the socket missed the transition; the final check's snapshot
		// carries it.
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &waitTestSource{events: make(chan stateObservation, 1)}
		source.answer = func() []stateObservation {
			return []stateObservation{{State: SandboxStateStarted, RawState: "running"}}
		}
		sandbox.client.stateSource = source
		began := time.Now()
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 8 * time.Second})
		// Then
		require.NoError(t, err)
		require.Equal(t, 6*time.Second, time.Since(began))
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Zero(t, reads)
	})
}

func TestWait_whenEventSourceCloses_fallsBackImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &waitTestSource{events: make(chan stateObservation)}
		close(source.events)
		sandbox.client.stateSource = source
		began := time.Now()
		// When
		err := sandbox.Wait(t.Context(), nil)
		// Then
		require.NoError(t, err)
		require.Zero(t, time.Since(began))
	})
}

func TestWait_whenTheSocketStaysSilentAfterTheFinalCheck_readsOnceInsideTheBudget(t *testing.T) {
	for _, test := range []struct {
		budget, resubscribe, read time.Duration
	}{
		{time.Minute, 45 * time.Second, 52500 * time.Millisecond},
		{10 * time.Second, 7500 * time.Millisecond, 8750 * time.Millisecond},
	} {
		t.Run(test.budget.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: an open socket that sends nothing after the wait registers.
				began := time.Now()
				var reads []time.Duration
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads = append(reads, time.Since(began))
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				source := &waitTestSource{events: make(chan stateObservation), lastFrame: func() time.Time { return began }}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: test.budget})
				// Then: the final check re-subscribes, then reads once, both
				// inside the budget, and the read decides.
				require.NoError(t, err)
				resubscribes := source.resubscribes()
				require.Len(t, resubscribes, 1)
				require.Equal(t, test.resubscribe, resubscribes[0].Sub(began))
				require.Equal(t, []time.Duration{test.read}, reads)
			})
		})
	}
}

func TestWait_whenTheFinalChecksReadFails_keepsTheTimeoutCause(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 408, 429, 500, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a silent socket, and a final check whose one read fails.
				began := time.Now()
				reads := 0
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads++
					w.WriteHeader(status)
				})
				sandbox.client.stateSource = &waitTestSource{
					events: make(chan stateObservation), lastFrame: func() time.Time { return began },
				}
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
				// Then: refused credentials decide; any other failure (a 404 of
				// the batch request included) leaves the wait to run out, with
				// the read's error as the cause. The read is not retried.
				var sdkError *Error
				require.ErrorAs(t, err, &sdkError)
				require.Equal(t, 1, reads)
				if status == 401 || status == 403 {
					require.Equal(t, status, sdkError.StatusCode)
					return
				}
				require.Equal(t, CodeRequestTimeout, sdkError.Code)
				require.Equal(t, "SDK", sdkError.Source)
				var cause *Error
				require.ErrorAs(t, sdkError.Err, &cause)
				require.Equal(t, status, cause.StatusCode)
			})
		})
	}
}
