// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/events"
)

func TestWait_whenEventTerminal_isConfirmedByOneRead(t *testing.T) {
	for _, status := range []string{"running", "booting", "failed", "lost", "deleting", "404", "500"} {
		t.Run(status, func(t *testing.T) {
			// Given: a live failed frame; the read that confirms it answers
			// status (booting keeps the wait on the socket, which then reports
			// running).
			var reads atomic.Int32
			source := &waitTestSource{events: make(chan stateObservation, 4)}
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if status == "booting" {
					// The socket reports running once the read is out; booting
					// decides nothing, so either order ends on the frame.
					defer func() { source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"} }()
				}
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
			source.events <- stateObservation{State: SandboxStateError, RawState: "failed"}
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

func TestWait_whenATargetFrameArrivesDuringAConfirmingRead_endsAtOnce(t *testing.T) {
	// Given: a live failed frame whose confirming read hangs, and a running
	// frame the socket delivers once that read is on the wire.
	source := &waitTestSource{events: make(chan stateObservation, 4)}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": func(w http.ResponseWriter, r *http.Request) {
		source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	source.events <- stateObservation{State: SandboxStateError, RawState: "failed"}
	sandbox.client.stateSource = source
	// When
	started := time.Now()
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 480 * time.Millisecond})
	// Then: the running frame decides as soon as it arrives, without waiting
	// out the read or the budget.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	require.Less(t, time.Since(started), 240*time.Millisecond)
	require.Len(t, fake.requests(), 1)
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

func TestWait_whenEventsSilent_reSubscribesOnceAtTheFinalCheckThenReadsOnce(t *testing.T) {
	for _, test := range []struct {
		budget, at, read time.Duration
	}{
		{time.Second, 750 * time.Millisecond, 875 * time.Millisecond},
		{time.Minute, 45 * time.Second, 52500 * time.Millisecond},
	} {
		t.Run(test.budget.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a socket that stays open and silent: its last frame
				// arrived before the final check's re-subscribe. Reads show the
				// sandbox still booting.
				began := time.Now()
				var readAt []time.Duration
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					readAt = append(readAt, time.Since(began))
					detail := sandboxFixture("sbx")
					detail["status"] = "booting"
					writeJSON(t, w, detail)
				})
				source := &waitTestSource{events: make(chan stateObservation)}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: test.budget})
				// Then: one re-subscribe when min(15 s, budget/4) is left; no
				// frame follows within min(the pong deadline, half the budget
				// left), so the sandbox is read once, inside the budget.
				require.ErrorIs(t, err, ErrRequestTimeout)
				require.Equal(t, test.budget, time.Since(began))
				resubscribes := source.resubscribes()
				require.Len(t, resubscribes, 1)
				require.Equal(t, test.at, resubscribes[0].Sub(began))
				require.Equal(t, []time.Duration{test.read}, readAt)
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
				source := &waitTestSource{events: make(chan stateObservation)}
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

func TestWait_whenTheFinalChecksReadFails_endsOnlyWhenTheFailureIsNotTransient(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 408, 429, 500, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a silent socket, and a final check whose one read fails.
				reads := 0
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads++
					w.WriteHeader(status)
				})
				sandbox.client.stateSource = &waitTestSource{
					events: make(chan stateObservation),
				}
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
				// Then: a failure that is not transient (any 4xx but a 429, a
				// 404 of the batch request included) ends the wait with that
				// error; a transient one leaves the wait to run out, with the
				// read's error as the cause. The read is not retried.
				var sdkError *Error
				require.ErrorAs(t, err, &sdkError)
				require.Equal(t, 1, reads)
				if status == http.StatusNotFound {
					// A 404 of the batch request is no missing sandbox.
					require.NotErrorIs(t, err, ErrNotFound)
					require.ErrorIs(t, err, ErrNotImplemented)
					require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
					return
				}
				if status < 500 && status != http.StatusTooManyRequests {
					require.Equal(t, status, sdkError.StatusCode)
					require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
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

// broadcastSource gives each watch its own channel; send delivers a frame to
// every open watch.
type broadcastSource struct {
	mu      sync.Mutex
	watches []chan stateObservation
}

func (s *broadcastSource) watch(context.Context, string, string) (<-chan stateObservation, func(), events.WatchLiveness) {
	s.mu.Lock()
	defer s.mu.Unlock()
	channel := make(chan stateObservation, 64)
	s.watches = append(s.watches, channel)
	return channel, func() {}, events.WatchLiveness{
		Jitter: func(d time.Duration) time.Duration { return d },
	}
}

func (s *broadcastSource) send(frame stateObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, channel := range s.watches {
		channel <- frame
	}
}

func TestWait_whenARefutedReportRepeats_reReadsItOnABackOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the socket keeps reporting failed (version 1, provisional);
		// every read shows booting.
		var mu sync.Mutex
		var readAt []time.Duration
		began := time.Now()
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			readAt = append(readAt, time.Since(began))
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, detail)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		done := make(chan error, 2)
		// t.Context() carries no deadline: a context deadline would become the
		// wait's own and give it a final check, hiding a wait that never ends.
		// Two waits share the reads.
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		go func() { done <- other.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		// When: the report repeats every 500 ms for five minutes.
		for range 600 {
			source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
		}
		// Then: read at 0, 2, 6, 14 and 30 s, then every 30 s; never on a
		// repeated frame.
		mu.Lock()
		got := append([]time.Duration(nil), readAt...)
		mu.Unlock()
		require.GreaterOrEqual(t, len(got), 13)
		require.LessOrEqual(t, len(got), 14)
		want := []time.Duration{0, 2 * time.Second, 6 * time.Second, 14 * time.Second, 30 * time.Second, time.Minute}
		for index, at := range want {
			require.InDelta(t, at.Seconds(), got[index].Seconds(), 0.6, index)
		}
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		require.NoError(t, <-done)
		require.NoError(t, <-done)
	})
}

func TestWait_whenThePlatformCommitsARefutedReport_anUnboundedWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: two reads show booting; the platform then commits failed,
		// which sends no frame (the socket keeps repeating the report).
		var mu sync.Mutex
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			status := map[bool]string{true: "booting", false: "failed"}[reads <= 2]
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = status
			writeJSON(t, w, detail)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		// No deadline, so no final check (see the back-off test's context).
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		began := time.Now()
		stop := make(chan struct{})
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			for range 60 {
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				select {
				case <-stop:
					return
				case <-time.After(500 * time.Millisecond):
				}
			}
		}()
		// Then: the third read, about 6 s after the first, ends the wait.
		var waited error
		select {
		case waited = <-done:
		case <-time.After(10 * time.Minute):
			t.Fatal("an unbounded wait on a committed report did not end")
		}
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, waited, &terminal)
		close(stop)
		<-sent
		require.Less(t, time.Since(began), 8*time.Second)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, 3, reads)
	})
}

func TestWait_whenARefutedReportIsSupersededByAnotherState_itsReReadsStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, detail)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		time.Sleep(3 * time.Second)
		synctest.Wait()
		// When: the socket reports booting (a newer version).
		source.send(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		// Then: no read after the first two.
		mu.Lock()
		require.Equal(t, 2, reads)
		mu.Unlock()
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 3})
		require.NoError(t, <-done)
	})
}

func TestWait_whenTheReReadFindsTheReportCommitted_raises(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			status := map[bool]string{true: "booting", false: "failed"}[reads == 1]
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = status
			writeJSON(t, w, detail)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, <-done, &terminal)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, 2, reads)
	})
}

func TestWait_whenTwoWaitsSeeOneRefutedReport_theyAgree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: wait A's read refutes failed; wait B starts later, while the
		// report is held.
		var mu sync.Mutex
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, detail)
		})
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		time.Sleep(2 * confirmWindow)
		synctest.Wait()
		second := make(chan error, 1)
		go func() { second <- other.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1, Held: true})
		synctest.Wait()
		// When
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		// Then: both wait on through the refuted report and end on the target;
		// B judged A's read for itself, so the one read was shared (no time
		// passed, so no re-read was due).
		require.NoError(t, <-first)
		require.NoError(t, <-second)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, 1, reads)
	})
}

func TestWaitTestSource_aResubscribeHookMayUseTheSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check's re-subscribe flips the session to batched
		// reads through the source itself.
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &waitTestSource{events: make(chan stateObservation)}
		source.onResubscribe = func() { source.setReading(true) }
		sandbox.client.stateSource = source
		// When / Then: no deadlock; the batched read decides.
		require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 8 * time.Second}))
		require.Len(t, source.resubscribes(), 1)
	})
}

func TestWait_whenANewerReportArrivesWhileAnOlderReadIsOnTheWire_theOlderReadKeepsToItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: wait A's read of failed@1 is held on the wire; meanwhile both
		// waits see lost@2, which wait B reads (lost) before A's read answers
		// (booting).
		release := make(chan struct{})
		var mu sync.Mutex
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			first := reads == 1
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = "lost"
			if first {
				<-release
				detail["status"] = "booting"
			}
			writeJSON(t, w, detail)
		})
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		// A's collection window closes and its read goes on the wire.
		time.Sleep(confirmWindow)
		synctest.Wait()
		second := make(chan error, 1)
		go func() { second <- other.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "lost", Version: 2})
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, <-second, &terminal)
		// When: A's older read answers.
		close(release)
		// Then: it decides only its own report; A takes lost@2 from B's read.
		require.ErrorAs(t, <-first, &terminal)
		require.Equal(t, "lost", terminal.RawState)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, 2, reads)
	})
}

func TestWait_whenTheBudgetRunsOutWhileATerminalReportIsRead_theReportRaises(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a failed report whose confirming read is held past the
		// wait's budget.
		release := make(chan struct{})
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			<-release
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		// The first wait (no deadline) makes the read; the second has 5 s.
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Reason: "disk full", Version: 1})
		synctest.Wait()
		second := make(chan error, 1)
		go func() { second <- other.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Reason: "disk full", Version: 1})
		// When: the budget runs out before the read answers.
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, <-second, &terminal)
		// Then: the report itself raises, as in Python and TypeScript.
		require.Equal(t, "failed", terminal.RawState)
		close(release)
		require.NoError(t, <-first)
	})
}

func TestWait_whenOneConfirmingReadDecidesOneWaitOnly_eachWaitJudgesIt(t *testing.T) {
	for _, readerTarget := range []SandboxState{SandboxStateStopped, SandboxStateStarted} {
		t.Run(string(readerTarget), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a wait for stopped and a wait for started see failed@1;
				// the first to see it makes the one read, which shows running.
				release := make(chan struct{})
				var mu sync.Mutex
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					reads++
					first := reads == 1
					mu.Unlock()
					if first {
						<-release
					}
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				other, err := sandbox.client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				sharerTarget := map[SandboxState]SandboxState{
					SandboxStateStopped: SandboxStateStarted, SandboxStateStarted: SandboxStateStopped,
				}[readerTarget]
				reader, sharer := make(chan error, 1), make(chan error, 1)
				go func() {
					reader <- sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{readerTarget}, Timeout: WaitForever})
				}()
				synctest.Wait()
				go func() {
					sharer <- other.Wait(t.Context(), &WaitOptions{Until: []SandboxState{sharerTarget}, Timeout: WaitForever})
				}()
				synctest.Wait()
				report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
				source.mu.Lock()
				readerEvents, sharerEvents := source.watches[0], source.watches[1]
				source.mu.Unlock()
				readerEvents <- report
				synctest.Wait()
				sharerEvents <- report
				synctest.Wait()
				// When: the read (after its collection window) answers running.
				close(release)
				time.Sleep(confirmWindow)
				synctest.Wait()
				// Then: the wait for started ends at once, whichever wait read;
				// the wait for stopped goes on, and its re-read comes 2 s later.
				started, stopped := reader, sharer
				if readerTarget == SandboxStateStopped {
					started, stopped = sharer, reader
				}
				select {
				case startedErr := <-started:
					require.NoError(t, startedErr)
				default:
					t.Fatal("the read showing started did not end the wait for started")
				}
				time.Sleep(3 * time.Second)
				synctest.Wait()
				mu.Lock()
				require.Equal(t, 2, reads)
				mu.Unlock()
				source.send(stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 2})
				require.NoError(t, <-stopped)
			})
		})
	}
}

func TestWait_theReReadBackOffRunsFromTheEndOfTheRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: every read takes 5 s and shows booting; the report repeats.
		var mu sync.Mutex
		var startedAt []time.Duration
		began := time.Now()
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			startedAt = append(startedAt, time.Since(began))
			mu.Unlock()
			time.Sleep(5 * time.Second)
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, detail)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		for range 20 {
			source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
		}
		// Then: the re-read starts 2 s after the first read ended (at 7 s),
		// not as soon as it returns.
		mu.Lock()
		got := append([]time.Duration(nil), startedAt...)
		mu.Unlock()
		require.GreaterOrEqual(t, len(got), 2)
		// (each read leaves after its 20 ms collection window).
		require.InDelta(t, 0, got[0].Seconds(), 0.03)
		require.InDelta(t, 7, got[1].Seconds(), 0.6)
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		require.NoError(t, <-done)
	})
}

func TestWaitObserver_anAnsweredSnapshotOfAnotherStateDropsTheReport(t *testing.T) {
	sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
		t.Fatal("no read expected")
	})
	w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	o := &waitObserver{w: w, retry: &waitReadRetry{}}
	report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 2}
	o.report, o.reportKey, o.rereadAt = report, reportKey(report), time.Now().Add(time.Hour)
	// An older state changes nothing.
	decided, err := o.decide(t.Context(), stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 1}, false, false)
	require.False(t, decided)
	require.NoError(t, err)
	require.False(t, o.rereadAt.IsZero())
	// A snapshot as new or newer, of a state the wait goes on through, ends
	// the report and its re-reads.
	decided, err = o.decide(t.Context(), stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 3}, false, false)
	require.False(t, decided)
	require.NoError(t, err)
	require.True(t, o.rereadAt.IsZero())
	require.Empty(t, o.reportKey)
}

func TestWaitObserver_anOlderTerminalReportNeverStopsANewerOnesReReads(t *testing.T) {
	sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
		t.Fatal("no read expected")
	})
	w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	o := &waitObserver{w: w, retry: &waitReadRetry{}}
	newer := stateObservation{State: SandboxStateError, RawState: "lost", Version: 8}
	rereadAt := time.Now().Add(time.Hour)
	o.report, o.reportKey, o.rereadAt = newer, reportKey(newer), rereadAt
	// When: an older terminal report arrives.
	decided, err := o.confirmTerminal(t.Context(), stateObservation{State: SandboxStateError, RawState: "failed", Version: 7})
	// Then: nothing changes; the newer report's re-read stays armed.
	require.False(t, decided)
	require.NoError(t, err)
	require.Equal(t, reportKey(newer), o.reportKey)
	require.Equal(t, rereadAt, o.rereadAt)

	// The same when only the sandbox's shared reads know the newer report.
	book := sandbox.client.confirmations()
	book.acquire("sbx")
	defer book.release("sbx")
	book.mu.Lock()
	book.ids[sandboxIdentity("sbx")].report = &confirmReport{key: reportKey(newer), version: newer.Version}
	book.mu.Unlock()
	fresh := &waitObserver{w: w, retry: &waitReadRetry{}}
	decided, err = fresh.confirmTerminal(t.Context(), stateObservation{State: SandboxStateError, RawState: "failed", Version: 7})
	require.False(t, decided)
	require.NoError(t, err)
	require.Empty(t, fresh.reportKey)
}

// deadlineOnlyContext reports a deadline but never ends: the wait's own timer
// passes the deadline before the context would report it.
type deadlineOnlyContext struct {
	context.Context
	deadline time.Time
}

func (c deadlineOnlyContext) Deadline() (time.Time, bool) { return c.deadline, true }

func TestWait_whenTheCallersDeadlinePassesDuringAnotherWaitsConfirmingRead_returnsDeadlineExceeded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: wait A's confirming read of failed@1 is on the wire for a
		// minute; wait B, bounded by its caller's 5 s deadline, waits for it.
		release := make(chan struct{})
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			<-release
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		ctx := deadlineOnlyContext{Context: t.Context(), deadline: time.Now().Add(5 * time.Second)}
		second := make(chan error, 1)
		go func() { second <- other.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		source.mu.Lock()
		readerEvents, waiterEvents := source.watches[0], source.watches[1]
		source.mu.Unlock()
		readerEvents <- report
		synctest.Wait()
		waiterEvents <- report
		// When: the caller's deadline passes first.
		time.Sleep(6 * time.Second)
		synctest.Wait()
		// Then: B ends with the caller's deadline, not the unconfirmed report.
		select {
		case waited := <-second:
			require.ErrorIs(t, waited, context.DeadlineExceeded)
			var terminal *SandboxTerminalStateError
			require.NotErrorAs(t, waited, &terminal)
		default:
			t.Fatal("the wait did not end at its caller's deadline")
		}
		close(release)
		require.NoError(t, <-first)
	})
}

func TestWait_theFinalCheckReadsUnlessItsOwnIDAnswersTheResubscribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a socket that keeps receiving frames (another id's events,
		// pongs), but no snapshot of this id answers the final check.
		began := time.Now()
		var reads []time.Duration
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads = append(reads, time.Since(began))
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &waitTestSource{events: make(chan stateObservation, 4)}
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: re-subscribed at 45 s; the one read, at the end of its window
		// (half the 15 s left), decides.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{52500 * time.Millisecond}, reads)
	})
}

func TestWait_theFinalCheckSkipsItsReadWhenItsOwnIDAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &waitTestSource{events: make(chan stateObservation, 4)}
		source.answer = func() []stateObservation {
			return []stateObservation{{State: SandboxStateStarting, RawState: "booting", Version: 1}}
		}
		sandbox.client.stateSource = source
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Zero(t, reads)
	})
}

func TestWait_aLimitForTheResubscribedIDReadsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check's re-subscribe is refused with LIMIT 1 s
		// after it went out.
		began := time.Now()
		var reads []time.Duration
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads = append(reads, time.Since(began))
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		var mu sync.Mutex
		var limitedAt time.Time
		signal := make(chan struct{})
		source := &waitTestSource{events: make(chan stateObservation, 4)}
		source.onResubscribe = func() {
			time.AfterFunc(time.Second, func() {
				mu.Lock()
				limitedAt = time.Now()
				mu.Unlock()
				close(signal)
			})
		}
		source.limited = func() (time.Time, <-chan struct{}) {
			mu.Lock()
			defer mu.Unlock()
			return limitedAt, signal
		}
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: re-subscribed at 45 s, read at 46 s, not at 52.5 s.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{46 * time.Second}, reads)
	})
}

func TestWait_whenTheConfirmingReadIsRefused_theHandleKeepsTheReport(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		want   error
	}{
		{"unauthorized", http.StatusUnauthorized, ErrAuthentication},
		{"forbidden", http.StatusForbidden, ErrForbidden},
		{"missing", http.StatusNotFound, ErrNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the socket reports failed with a reason; the read that
				// would confirm it is refused.
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(test.status)
					writeJSON(t, w, map[string]string{"code": http.StatusText(test.status), "message": "no", "source": "API"})
				})
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				done := make(chan error, 1)
				go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Reason: "image pull failed", Version: 1})
				// Then: the wait ends with the read's error, and the handle
				// shows what the stream reported.
				require.ErrorIs(t, <-done, test.want)
				require.Equal(t, SandboxStateError, sandbox.State())
				require.Equal(t, "failed", sandbox.Info().RawState)
				require.Equal(t, "image pull failed", sandbox.Info().Error)
			})
		})
	}
}

func TestWait_aConfirmingBatchEndsWithItsWaits(t *testing.T) {
	for _, test := range []struct {
		name string
		// budget is each wait's own deadline (0: none, ended by the test).
		budget time.Duration
		cancel time.Duration
		want   time.Duration
	}{
		// Bounded waits: the request ends by the latest deadline among them.
		{"deadline", 5 * time.Second, 0, 5 * time.Second},
		// Waits with no deadline whose callers give up: it ends when the
		// last one leaves, not before.
		{"cancelled", 0, 3 * time.Second, 3 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: two waits' confirming reads share one batch request,
				// which the server never answers.
				began := time.Now()
				var mu sync.Mutex
				var ended []time.Duration
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					<-r.Context().Done()
					mu.Lock()
					ended = append(ended, time.Since(began))
					mu.Unlock()
				})
				sandbox.client.config.timeout = 10 * time.Minute
				other, err := sandbox.client.lifecycleSandbox("sbxtwo")
				require.NoError(t, err)
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				options := &WaitOptions{Timeout: WaitForever}
				if test.budget > 0 {
					options.Timeout = test.budget
				}
				done := make(chan error, 2)
				cancels := make([]context.CancelFunc, 0, 2)
				for _, s := range []*Sandbox{sandbox, other} {
					ctx, cancel := context.WithCancel(t.Context())
					cancels = append(cancels, cancel)
					go func() { done <- s.Wait(ctx, options) }()
				}
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				if test.cancel > 0 {
					// The first caller gives up at 1 s, the last at 3 s.
					time.Sleep(time.Second)
					cancels[0]()
					synctest.Wait()
					mu.Lock()
					require.Empty(t, ended, "the request outlived only one of its waits")
					mu.Unlock()
					time.Sleep(test.cancel - time.Second)
					cancels[1]()
				}
				<-done
				<-done
				synctest.Wait()
				// Then
				mu.Lock()
				defer mu.Unlock()
				require.Len(t, ended, 1)
				require.InDelta(t, test.want.Seconds(), ended[0].Seconds(), 0.1)
				for _, cancel := range cancels {
					cancel()
				}
			})
		})
	}
}

func TestWait_aCloseThatBeganWinsOverAWaitThatEndedWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the client's close, then the target frame, are both ready
		// when the wait looks (a source that hands over the frame as the
		// client closes).
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		events := make(chan stateObservation, 1)
		source := &waitTestSource{events: events}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		sandbox.client.cancel(closedError())
		events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1}
		// Then: the close wins, whichever the wait took first.
		require.ErrorIs(t, <-done, ErrClientClosed)
	})
}

func TestWait_aFinalCheckAnswerFromBeforeAMoveDoesNotCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check re-subscribed at 45 s; at 46 s routing moves
		// the watch to another session, where a snapshot answering a
		// subscribe sent at 45 s (the target's own) reaches it.
		began := time.Now()
		var reads []time.Duration
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads = append(reads, time.Since(began))
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		var moves atomic.Uint64
		source := &waitTestSource{events: make(chan stateObservation, 4)}
		source.sentAt = func() time.Time {
			if resubscribed := source.resubscribes(); len(resubscribed) > 0 {
				return resubscribed[len(resubscribed)-1]
			}
			return began
		}
		source.moves = moves.Load
		source.onResubscribe = func() {
			if len(source.resubscribes()) != 1 {
				return
			}
			time.AfterFunc(time.Second, func() {
				answered := time.Now().Add(-time.Second)
				moves.Add(1)
				source.setReading(false)
				source.events <- stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2, Answered: answered}
			})
		}
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: the wait re-subscribes on the new session at 46 s and, with no
		// answer to that, reads once at the end of its window (half the 14 s
		// left): the old answer did not stand for its own.
		require.NoError(t, err)
		require.Len(t, source.resubscribes(), 2)
		require.Equal(t, []time.Duration{53 * time.Second}, reads)
	})
}

func TestWait_aCloseOrCancellationReadyWithAResultWins(t *testing.T) {
	for _, test := range []struct {
		name  string
		frame stateObservation
	}{
		{"a target", stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1}},
		{"a not-found", stateObservation{NotFound: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for range 20 {
				synctest.Test(t, func(t *testing.T) {
					// Given: the caller cancels, then the frame arrives: the
					// wait may wake on either, and may find both ready (in a
					// synctest bubble its goroutine runs in parallel, so the
					// cancellation comes first to make every order end the
					// same way).
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
						writeJSON(t, w, sandboxFixture("sbx"))
					})
					events := make(chan stateObservation, 1)
					sandbox.client.stateSource = &waitTestSource{events: events}
					ctx, cancel := context.WithCancel(t.Context())
					done := make(chan error, 1)
					go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: time.Minute}) }()
					synctest.Wait()
					cancel()
					events <- test.frame
					// Then: the cancellation wins, whatever the wait took first.
					require.ErrorIs(t, <-done, context.Canceled)
				})
			}
		})
	}
}

func TestConfirmRead_aCancellationReadyWithTheBatchResultWins(t *testing.T) {
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			// Given: two waits' confirming reads share one batch; the first
			// wait's caller cancels while the server answers, so the result
			// and the cancellation are both ready when the wait looks.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/sandboxes/batch-wait", r.URL.Path)
				cancel()
				one, two := sandboxFixture("sbx"), sandboxFixture("sbxtwo")
				writeJSON(t, w, map[string]any{"sandboxes": []any{one, two}})
			})
			other, err := sandbox.client.lifecycleSandbox("sbxtwo")
			require.NoError(t, err)
			first, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			second, err := other.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			results := make(chan error, 1)
			go func() {
				readErr := confirmReadOnce(t.Context(), second)
				results <- readErr
			}()
			// When
			readErr := confirmReadOnce(ctx, first)
			// Then: the cancellation wins over the ready result; the other
			// wait takes the answer.
			require.ErrorIs(t, readErr, context.Canceled)
			require.NoError(t, <-results)
		})
	}
}

func TestWait_aBatchedTargetTheWaitHasNotTakenYetIsNotOverwritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait reading in batches; a terminal frame makes it confirm
		// with a slow read, during which one round answers the target and the
		// next a later stop.
		var rounds atomic.Int32
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			item := sandboxFixture("sbx")
			if r.URL.Path != "/sandboxes/batch-wait" {
				time.Sleep(5 * time.Second)
				item["status"] = "booting"
				writeJSON(t, w, item)
				return
			}
			switch rounds.Add(1) {
			case 1:
				item["status"] = "booting"
			case 2:
				item["status"] = "running"
			default:
				item["status"] = "stopping"
			}
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		source := &waitTestSource{events: make(chan stateObservation, 1)}
		source.setReading(true)
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 20 * time.Second}) }()
		synctest.Wait()
		require.Equal(t, int32(1), rounds.Load())
		// When
		source.events <- stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		// Then: the target the second round answered ends the wait.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
	})
}

func TestConfirmRead_runningOutOfTheCallersDeadlineIsTheCallersError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait bounded by the caller's context deadline, whose
		// confirming read shares a batch that is still unanswered when that
		// deadline passes (the read's own timer may see it before the
		// context's does).
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(10 * time.Second)
			one, two := sandboxFixture("sbx"), sandboxFixture("sbxtwo")
			writeJSON(t, w, map[string]any{"sandboxes": []any{one, two}})
		})
		other, err := sandbox.client.lifecycleSandbox("sbxtwo")
		require.NoError(t, err)
		first, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		second, err := other.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		first.deadline, first.contextDeadline = time.Now().Add(time.Second), true
		results := make(chan error, 1)
		go func() {
			readErr := confirmReadOnce(t.Context(), second)
			results <- readErr
		}()
		// When
		err = confirmReadOnce(t.Context(), first)
		// Then: the caller's deadline, as the plain read reports it.
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, <-results)
	})
}

func TestWait_theFinalChecksReadIsUnheld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a bounded wait on an open socket whose final check gets no
		// answer.
		began := time.Now()
		var reads []string
		var at []time.Duration
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			reads = append(reads, r.URL.RawQuery)
			at = append(at, time.Since(began))
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		sandbox.client.stateSource = &waitTestSource{events: make(chan stateObservation, 1)}
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: its one read asks for the sandbox as it is now, with no hold
		// and no target, and the wait runs out its budget on the socket.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, []string{"ids=sbx"}, reads)
		require.Equal(t, []time.Duration{52500 * time.Millisecond}, at)
	})
}

func TestWait_aMoveDiscardsOnlyTheFinalCheckAnswerNotTheReportedState(t *testing.T) {
	for _, test := range []struct {
		name  string
		frame stateObservation
		reads int
		err   error
	}{
		// A target the left session reported is a real report: it ends the
		// wait, as it would from any socket.
		{"a target", stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2}, 0, nil},
		// A terminal state is confirmed by one read whatever its session.
		{"a terminal state", stateObservation{State: SandboxStateError, RawState: "failed", Version: 2}, 1, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the final check re-subscribed at 45 s; at 46 s routing
				// moves the watch, and a frame the left session sent (answering
				// a subscribe from before the re-subscribe) reaches it.
				began := time.Now()
				var reads atomic.Int32
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads.Add(1)
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				var moves atomic.Uint64
				source := &waitTestSource{events: make(chan stateObservation, 4)}
				source.sentAt = func() time.Time {
					if resubscribed := source.resubscribes(); len(resubscribed) > 0 {
						return resubscribed[len(resubscribed)-1]
					}
					return began
				}
				source.moves = moves.Load
				source.onResubscribe = func() {
					if len(source.resubscribes()) != 1 {
						return
					}
					time.AfterFunc(time.Second, func() {
						moves.Add(1)
						frame := test.frame
						frame.Answered = time.Now().Add(-2 * time.Second)
						source.events <- frame
					})
				}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
				// Then
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
				require.Equal(t, int32(test.reads), reads.Load())
			})
		})
	}
}

func TestWait_aNewerTargetQueuedDuringItsConfirmingReadWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: failed@1 is being confirmed by a slow read, which then shows
		// failed (as of before v2); meanwhile running@2 reaches the watch.
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			time.Sleep(10 * time.Second)
			item := sandboxFixture("sbx")
			item["status"] = "failed"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		time.Sleep(confirmWindow)
		synctest.Wait()
		// When
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		// Then: the newer target wins over the read that shows the report.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Equal(t, int32(1), reads.Load())
	})
}

func TestWait_aSharedConfirmingReadOutlivesTheWaitThatStartedIt(t *testing.T) {
	for _, test := range []struct {
		name   string
		budget time.Duration
		reads  int32
	}{
		// A's cancellation leaves B the read's one member: the same request
		// goes on and decides.
		{"cancelled", WaitForever, 1},
		// B joined after the window closed, so the request was bound by A's
		// 2 s budget: it ends with no read had for B, which reads again.
		{"out of budget", 2 * time.Second, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: wait A starts the confirming read of failed@1 (the read
				// takes 10 s and shows running); wait B (no deadline) joins it.
				var reads atomic.Int32
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					reads.Add(1)
					select {
					case <-time.After(10 * time.Second):
					case <-r.Context().Done():
						return
					}
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				other, err := sandbox.client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				first := make(chan error, 1)
				go func() { first <- sandbox.Wait(ctx, &WaitOptions{Timeout: test.budget}) }()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				time.Sleep(confirmWindow)
				synctest.Wait()
				second := make(chan error, 1)
				go func() { second <- other.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1, Held: true})
				synctest.Wait()
				// When: A ends (cancelled, or its 2 s budget runs out).
				if test.budget == WaitForever {
					cancel()
				}
				require.Error(t, <-first)
				// Then: B is not failed by A's end, and a read decides.
				require.NoError(t, <-second)
				require.Equal(t, test.reads, reads.Load())
			})
		})
	}
}

func TestWait_aKnownNotFoundDuringAnInFlightConfirmingRead(t *testing.T) {
	for _, test := range []struct {
		name  string
		until SandboxState
		read  string
	}{
		// A delete: the not-found is its target, over a read that shows the
		// report again.
		{"a delete", SandboxStateDestroyed, "failed"},
		// Any other wait: the read refutes the report, and the queued
		// not-found then decides.
		{"a wait for started", SandboxStateStarted, "booting"},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: failed@1 is being confirmed by a slow read; the socket
				// then reports the sandbox gone (a known NOT_FOUND).
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodDelete {
						writeJSON(t, w, map[string]string{})
						return
					}
					time.Sleep(10 * time.Second)
					item := sandboxFixture("sbx")
					item["status"] = test.read
					writeJSON(t, w, item)
				})
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				done := make(chan error, 1)
				go func() {
					if test.until == SandboxStateDestroyed {
						done <- sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: WaitForever})
						return
					}
					done <- sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{test.until}, Timeout: WaitForever})
				}()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				time.Sleep(confirmWindow)
				synctest.Wait()
				// When
				source.send(stateObservation{NotFound: true})
				err := <-done
				// Then
				if test.until == SandboxStateDestroyed {
					require.NoError(t, err)
					require.Equal(t, SandboxStateDestroyed, sandbox.State())
				} else {
					require.ErrorIs(t, err, ErrNotFound)
				}
			})
		})
	}
}

func TestBatchReads_aNewcomerReissueKeepsTheFloorFromWhenTheReadWasSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the first batched read resolves its credential slowly (it
		// goes out 800 ms after it was scheduled); a newcomer joins 50 ms
		// after scheduling.
		var mu sync.Mutex
		var sends []time.Time
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			sends = append(sends, time.Now())
			mu.Unlock()
			select {
			case <-time.After(30 * time.Second):
			case <-r.Context().Done():
				return
			}
			writeJSON(t, w, map[string]any{"sandboxes": []any{}})
		})
		client := sandbox.client
		client.apiClient.auth = &slowFirstCredential{delay: 800 * time.Millisecond}
		other, err := client.lifecycleSandbox("sbxtwo")
		require.NoError(t, err)
		client.stateSource = readingSource{}
		done := make(chan error, 2)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 4 * time.Second}) }()
		time.Sleep(50 * time.Millisecond)
		// When
		go func() { done <- other.Wait(t.Context(), &WaitOptions{Timeout: 4 * time.Second}) }()
		time.Sleep(3 * time.Second)
		synctest.Wait()
		// Then: the re-issue with the newcomer goes out no sooner than the
		// minimum interval after the first read was sent.
		mu.Lock()
		defer mu.Unlock()
		require.GreaterOrEqual(t, len(sends), 2)
		require.GreaterOrEqual(t, sends[1].Sub(sends[0]), batchMinInterval)
		mu.Unlock()
		require.ErrorIs(t, <-done, ErrRequestTimeout)
		require.ErrorIs(t, <-done, ErrRequestTimeout)
		mu.Lock()
	})
}

func TestBatchReads_aNewcomersRoundIsLengthenedByTheRoundsSpread(t *testing.T) {
	for _, kind := range []string{"re-issue", "idle wake"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a batch whose rounds are lengthened by 1.1 (the draw
				// fixed); a held request on the wire, or an idle batch whose
				// interval grew to 2 s (rounds at 0, 1.1 and 3.3 s).
				began := time.Now()
				var mu sync.Mutex
				type send struct {
					at  time.Duration
					ids string
				}
				var sends []send
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					ids := r.URL.Query().Get("ids")
					mu.Lock()
					sends = append(sends, send{time.Since(began), ids})
					mu.Unlock()
					if kind == "re-issue" {
						select {
						case <-time.After(30 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
					var items []any
					for _, id := range strings.Split(ids, ",") {
						item := sandboxFixture(id)
						item["status"] = "pending"
						items = append(items, item)
					}
					writeJSON(t, w, map[string]any{"sandboxes": items})
				})
				client := sandbox.client
				client.batches().random = func() float64 { return 0.5 }
				client.stateSource = readingSource{}
				other, err := client.lifecycleSandbox("other")
				require.NoError(t, err)
				options := &WaitOptions{Timeout: WaitForever}
				joinAt := 500 * time.Millisecond
				if kind == "idle wake" {
					options.Until = []SandboxState{SandboxStateStopped, SandboxStatePaused}
					joinAt = 3400 * time.Millisecond
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 2)
				go func() { done <- sandbox.Wait(ctx, options) }()
				time.Sleep(joinAt)
				synctest.Wait()
				// When: another wait joins.
				go func() { done <- other.Wait(ctx, options) }()
				time.Sleep(2 * time.Second)
				synctest.Wait()
				// Then: it is read 1 s x 1.1 after the round went out.
				want := 1100 * time.Millisecond
				if kind == "idle wake" {
					want = 3300*time.Millisecond + 1100*time.Millisecond
				}
				mu.Lock()
				var joined []time.Duration
				for _, s := range sends {
					if strings.Contains(s.ids, "other") {
						joined = append(joined, s.at)
					}
				}
				mu.Unlock()
				require.NotEmpty(t, joined)
				require.Equal(t, want, joined[0])
				cancel()
				for range 2 {
					<-done
				}
			})
		})
	}
}

// readingSource is a source whose every watch reads in batches.
type readingSource struct{}

func (readingSource) watch(context.Context, string, string) (<-chan stateObservation, func(), events.WatchLiveness) {
	return make(chan stateObservation), func() {}, events.WatchLiveness{
		Jitter:  func(d time.Duration) time.Duration { return d },
		Reading: func() (bool, <-chan struct{}) { return true, make(chan struct{}) },
	}
}

// idSource routes each frame to the watches of its sandbox id; jitter, when
// set, is every watch's Jitter (the hub draws ±10%).
type idSource struct {
	mu      sync.Mutex
	watches map[string][]chan stateObservation
	jitter  func(time.Duration) time.Duration
}

func (s *idSource) watch(_ context.Context, id, _ string) (<-chan stateObservation, func(), events.WatchLiveness) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watches == nil {
		s.watches = make(map[string][]chan stateObservation)
	}
	channel := make(chan stateObservation, 64)
	s.watches[id] = append(s.watches[id], channel)
	jitter := s.jitter
	if jitter == nil {
		jitter = func(d time.Duration) time.Duration { return d }
	}
	return channel, func() {}, events.WatchLiveness{
		Jitter: jitter,
	}
}

func (s *idSource) send(id string, frame stateObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, channel := range s.watches[id] {
		channel <- frame
	}
}

func TestWait_aRefutedBurstStaysBatchedThroughItsReReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: 500 waits (no deadline) on one endpoint; each sees failed@1
		// at once, and every read shows booting, so every report is refuted
		// and re-read on the back-off. The jitter is the hub's ±10%.
		var mu sync.Mutex
		batches, singles := 0, 0
		// Each request's id count and URL-encoded id bytes.
		var sizes, idBytes []int
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/sandboxes/batch-wait" {
				mu.Lock()
				singles++
				mu.Unlock()
				item := sandboxFixture(strings.TrimPrefix(r.URL.Path, "/sandboxes/"))
				item["status"] = "booting"
				writeJSON(t, w, item)
				return
			}
			ids := strings.Split(r.URL.Query().Get("ids"), ",")
			cost := 0
			for _, id := range ids {
				cost += idCost(id)
			}
			mu.Lock()
			batches++
			sizes, idBytes = append(sizes, len(ids)), append(idBytes, cost)
			mu.Unlock()
			items := make([]any, 0, len(ids))
			for _, id := range ids {
				item := sandboxFixture(id)
				item["status"] = "booting"
				items = append(items, item)
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
		})
		client := sandbox.client
		client.confirmBatches().random = rand.Float64
		source := &idSource{jitter: func(d time.Duration) time.Duration {
			return time.Duration(float64(d) * (1 + (2*rand.Float64()-1)*batchJitter))
		}}
		client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		ids := make([]string, 500)
		done := make(chan error, len(ids))
		for index := range ids {
			ids[index] = fmt.Sprintf("sb%d-region-a", index)
			handle, err := client.lifecycleSandbox(ids[index])
			require.NoError(t, err)
			go func() { done <- handle.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		}
		synctest.Wait()
		// When: every report arrives at once, then five minutes pass.
		for _, id := range ids {
			source.send(id, stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		// Then: the first read and the steps at 2, 6, 14, 30 s, then every
		// 30 s, each at most ceil(500 / 200) requests (a little slack), with
		// no plain read.
		mu.Lock()
		gotBatches, gotSingles := batches, singles
		mu.Unlock()
		steps := 1 + 4 + (300-30)/30
		require.Zero(t, gotSingles)
		require.LessOrEqual(t, gotBatches, steps*3+6)
		mu.Lock()
		for index := range sizes {
			require.LessOrEqual(t, sizes[index], batchMaxIDs)
			require.LessOrEqual(t, idBytes[index], batchMaxIDBytes)
		}
		mu.Unlock()
		cancel()
		for range ids {
			<-done
		}
	})
}

func TestWait_aConfirmingReadEndsOnlyWhenItsLastWaitLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: 20 waits (no deadline) on one sandbox share the confirming
		// read of failed@1, which stalls.
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(_ http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			<-r.Context().Done()
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		cancels := make([]context.CancelFunc, 20)
		done := make(chan error, len(cancels))
		for index := range cancels {
			handle, err := sandbox.client.lifecycleSandbox("sbx")
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			cancels[index] = cancel
			go func() { done <- handle.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		}
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		time.Sleep(time.Second)
		synctest.Wait()
		// When: the waits are cancelled one at a time, whoever made the read.
		for _, cancel := range cancels[:19] {
			cancel()
			require.ErrorIs(t, <-done, context.Canceled)
			time.Sleep(time.Second)
			synctest.Wait()
		}
		// Then: one read, still running for the last wait.
		require.Equal(t, int32(1), reads.Load())
		cancels[19]()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

// confirmReadOnce makes one confirming read with w as its only member (until
// another joins).
func confirmReadOnce(ctx context.Context, w *sandboxWait) error {
	_, answer, _, err := w.awaitConfirm(ctx, w.startConfirm(false), nil, nil)
	if answer == answerCut {
		return unreadError(w.sandbox.id)
	}
	return err
}

func TestWait_aConfirmingReadThatBreaksTheContractFailsItsWaitWithIt(t *testing.T) {
	for _, readKind := range []string{"plain", "batched"} {
		t.Run(readKind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the confirming read returns a booting sandbox whose
				// label value is not a string.
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					broken := func(id string) map[string]any {
						item := sandboxFixture(id)
						item["status"], item["labels"] = "booting", map[string]any{"broken": 123}
						return item
					}
					if r.URL.Path != "/sandboxes/batch-wait" {
						writeJSON(t, w, broken(strings.TrimPrefix(r.URL.Path, "/sandboxes/")))
						return
					}
					items := []any{}
					for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
						items = append(items, broken(id))
					}
					writeJSON(t, w, map[string]any{"sandboxes": items})
				})
				ids := []string{"sbx"}
				if readKind == "batched" {
					ids = append(ids, "sbxtwo")
				}
				source := &idSource{}
				sandbox.client.stateSource = source
				done := make(chan error, len(ids))
				for _, id := range ids {
					handle, err := sandbox.client.lifecycleSandbox(id)
					require.NoError(t, err)
					go func() { done <- handle.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
				}
				synctest.Wait()
				// When
				for _, id := range ids {
					source.send(id, stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				}
				// Then: the response breaks the contract: that is the error,
				// not the terminal report.
				for range ids {
					err := <-done
					var sdkErr *Error
					require.ErrorAs(t, err, &sdkErr)
					require.Equal(t, 400, sdkErr.StatusCode)
					require.Equal(t, "SDK", sdkErr.Source)
				}
			})
		})
	}
}

func TestWait_anEqualVersionTargetCorrectionQueuedDuringItsConfirmingReadWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: failed@7 is being confirmed by a slow read that shows the
		// report again; meanwhile running@7 (a correction at the same
		// version) reaches the watch.
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			time.Sleep(time.Second)
			item := sandboxFixture("sbx")
			item["status"] = "failed"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 7})
		time.Sleep(confirmWindow)
		synctest.Wait()
		// When
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 7})
		// Then: the correction wins over the read that shows the report.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Equal(t, int32(1), reads.Load())
	})
}

func TestWait_aWaitThatJoinsAfterTheSharedReadTakesItsMetadata(t *testing.T) {
	for _, readKind := range []string{"plain", "batched"} {
		t.Run(readKind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: wait A's confirming read of failed@1 refuted it (booting,
				// with metadata the handles do not have yet); wait B on another
				// handle of the sandbox registers after that read.
				reads := 0
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					reads++
					item := func(id string) map[string]any {
						detail := sandboxFixture(id)
						detail["status"], detail["name"], detail["cpu"] = "booting", "from read", 4
						return detail
					}
					if r.URL.Path != "/sandboxes/batch-wait" {
						writeJSON(t, w, item(strings.TrimPrefix(r.URL.Path, "/sandboxes/")))
						return
					}
					items := []any{}
					for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
						items = append(items, item(id))
					}
					writeJSON(t, w, map[string]any{"sandboxes": items})
				})
				source := &idSource{}
				sandbox.client.stateSource = source
				ids := []string{"sbx"}
				if readKind == "batched" {
					ids = append(ids, "sbxtwo")
				}
				done := make(chan error, 2*len(ids))
				for _, id := range ids {
					handle, err := sandbox.client.lifecycleSandbox(id)
					require.NoError(t, err)
					go func() { done <- handle.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
				}
				synctest.Wait()
				for _, id := range ids {
					source.send(id, stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				}
				time.Sleep(time.Second)
				synctest.Wait()
				require.Equal(t, 1, reads)
				other, err := sandbox.client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				go func() { done <- other.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
				synctest.Wait()
				// When: the report repeats; B joins it.
				source.send("sbx", stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				synctest.Wait()
				// Then: B's handle took the shared read's metadata, with no new
				// read.
				require.Equal(t, "from read", other.Info().Name)
				require.InDelta(t, 4, other.Info().Resources.CPU, 0)
				require.Equal(t, 1, reads)
				for _, id := range ids {
					source.send(id, stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
				}
				for range len(ids) + 1 {
					require.NoError(t, <-done)
				}
			})
		})
	}
}

func TestWait_aRefutedReportsBackOffIsOnlyEverLengthened(t *testing.T) {
	for _, test := range []struct {
		name   string
		draw   float64
		factor float64
	}{{"minimum", 0, 1}, {"maximum", 1, 1.2}} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: every read of the refuted failed@1 shows booting, and
				// the back-off's draw at its minimum or maximum.
				var mu sync.Mutex
				var readAt []time.Time
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					readAt = append(readAt, time.Now())
					mu.Unlock()
					item := sandboxFixture("sbx")
					item["status"] = "booting"
					writeJSON(t, w, item)
				})
				sandbox.client.confirmBatches().random = func() float64 { return test.draw }
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
				synctest.Wait()
				// When: the report repeats for two minutes.
				for range 240 {
					source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
					time.Sleep(500 * time.Millisecond)
					synctest.Wait()
				}
				// Then: each step is 2, 4, 8, 16, 30, 30 s lengthened by the
				// draw, never shorter (a gap adds the 20 ms collection window).
				mu.Lock()
				got := append([]time.Time(nil), readAt...)
				mu.Unlock()
				require.GreaterOrEqual(t, len(got), 7)
				steps := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
				for index, step := range steps {
					gap := got[index+1].Sub(got[index]) - confirmWindow
					require.Equal(t, time.Duration(float64(step)*test.factor), gap, index)
					require.GreaterOrEqual(t, gap, step)
				}
				cancel()
				<-done
			})
		})
	}
}

func TestConfirmRead_aWaitThatJoinsAReadWhoseLastMemberLeftInTheWindowIsAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: wait A starts a confirming read and leaves inside the 20 ms
		// collection window (its last member); wait B joins that read before
		// A takes it back.
		reads := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		first, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		second, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		batcher := sandbox.client.confirmBatches()
		fetch := first.startConfirm(false)
		require.True(t, batcher.leave(fetch, first.deadline))
		batcher.join(fetch, time.Time{})
		// When
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		answered := make(chan confirmAnswer, 1)
		go func() {
			_, answer, _, readErr := second.awaitConfirm(ctx, fetch, nil, nil)
			assert.NoError(t, readErr)
			answered <- answer
		}()
		time.Sleep(time.Second)
		synctest.Wait()
		// Then: B is answered by that one read.
		select {
		case answer := <-answered:
			require.Equal(t, answerRead, answer)
			require.Equal(t, 1, reads)
		default:
			cancel()
			<-answered
			t.Fatal("the joining wait was never answered")
		}
	})
}

func TestConfirmRead_aJoinerTakesUpAReadWhoseLastMemberLeftInsideTheWindow(t *testing.T) {
	for _, joinAt := range []time.Duration{0, time.Millisecond, confirmWindow - time.Millisecond} {
		t.Run(joinAt.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a confirming read in its collection window, whose
				// only member left at once.
				reads := 0
				var mu sync.Mutex
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					reads++
					mu.Unlock()
					item := sandboxFixture("sbx")
					item["status"] = "booting"
					writeJSON(t, w, item)
				})
				wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				batcher := sandbox.client.confirmBatches()
				began := time.Now()
				fetch := wait.startConfirm(false)
				require.True(t, batcher.leave(fetch, wait.deadline))
				// When: another wait joins it before the window closes.
				time.Sleep(joinAt)
				batcher.join(fetch, time.Time{})
				_, answer, last, readErr := wait.awaitConfirm(t.Context(), fetch, nil, nil)
				// Then: it takes that one read, made when the window closed.
				require.Equal(t, answerRead, answer)
				require.False(t, last)
				require.NoError(t, readErr)
				require.Equal(t, confirmWindow, time.Since(began))
				require.Equal(t, 1, reads)
			})
		})
	}
	t.Run("after the window", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// Given: the window closed with no member left: the read was
			// dropped. When a wait joins it: it is answered at once as cut (no
			// read had), and reads again itself.
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
				t.Error("no read is made")
			})
			wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			batcher := sandbox.client.confirmBatches()
			fetch := wait.startConfirm(false)
			require.True(t, batcher.leave(fetch, wait.deadline))
			time.Sleep(confirmWindow)
			synctest.Wait()
			batcher.join(fetch, time.Time{})
			joined := time.Now()
			_, answer, _, readErr := wait.awaitConfirm(t.Context(), fetch, nil, nil)
			require.Equal(t, answerCut, answer)
			require.NoError(t, readErr)
			require.Equal(t, joined, time.Now())
		})
	})
}

func TestWait_aWaitThatJoinsAsTheReadsLastMemberLeavesNeverHangs(t *testing.T) {
	// Given: wait A (cancellable) starts the confirming read of failed@1; A
	// is cancelled while wait B (no deadline) takes the same report: before
	// B joins, as it joins, and later inside the collection window, or after
	// the window has closed. On virtual time each order is exact, and a wait
	// left blocked is a deadlock synctest reports.
	for _, cancelAt := range []time.Duration{-1, 0, time.Millisecond, confirmWindow / 2, confirmWindow - time.Millisecond, confirmWindow} {
		t.Run(cancelAt.String(), func(t *testing.T) {
			for _, cancelFirst := range []bool{true, false} {
				synctest.Test(t, func(t *testing.T) {
					sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
						item := sandboxFixture("sbx")
						item["status"] = "booting"
						writeJSON(t, w, item)
					})
					other, err := sandbox.client.lifecycleSandbox("sbx")
					require.NoError(t, err)
					first, second := &broadcastSource{}, &broadcastSource{}
					var mu sync.Mutex
					watches := 0
					sandbox.client.stateSource = sourceFunc(func(ctx context.Context, id, region string) (<-chan stateObservation, func(), events.WatchLiveness) {
						mu.Lock()
						defer mu.Unlock()
						watches++
						if watches == 1 {
							return first.watch(ctx, id, region)
						}
						return second.watch(ctx, id, region)
					})
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					doneFirst, doneSecond := make(chan error, 1), make(chan error, 1)
					go func() { doneFirst <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
					synctest.Wait()
					go func() { doneSecond <- other.Wait(t.Context(), &WaitOptions{Timeout: WaitForever}) }()
					synctest.Wait()
					mu.Lock()
					require.Equal(t, 2, watches)
					mu.Unlock()
					first.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
					// When: A is cancelled at cancelAt (-1: before B takes the
					// report), B taking the report at 0, either side first.
					if cancelAt < 0 {
						cancel()
						synctest.Wait()
					}
					if cancelAt == 0 && cancelFirst {
						cancel()
					}
					second.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
					if cancelAt == 0 && !cancelFirst {
						cancel()
					}
					if cancelAt > 0 {
						time.Sleep(cancelAt)
						cancel()
					}
					<-doneFirst
					time.Sleep(confirmWindow)
					synctest.Wait()
					// Then: B is still waiting (its read refuted the report)...
					select {
					case early := <-doneSecond:
						t.Fatalf("B ended early: %v", early)
					default:
					}
					// ...and ends when the sandbox starts.
					second.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
					require.NoError(t, <-doneSecond)
				})
			}
		})
	}
}

type sourceFunc func(ctx context.Context, id, region string) (<-chan stateObservation, func(), events.WatchLiveness)

func (f sourceFunc) watch(ctx context.Context, id, region string) (<-chan stateObservation, func(), events.WatchLiveness) {
	return f(ctx, id, region)
}

func TestWait_aFrameVersionRuleDropsIsNoReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: failed@2 is refuted by its read (booting).
		var mu sync.Mutex
		var readAt []time.Time
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			readAt = append(readAt, time.Now())
			mu.Unlock()
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 2})
		time.Sleep(time.Second)
		synctest.Wait()
		// When: older frames with other statuses arrive.
		source.send(stateObservation{State: SandboxStateError, RawState: "lost", Version: 1})
		source.send(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 1})
		synctest.Wait()
		// Then: no read, and the back-off goes on as it was: the next re-read
		// is at its step (2 s after the first read ended, plus the window),
		// while failed@2 keeps repeating.
		mu.Lock()
		require.Len(t, readAt, 1)
		mu.Unlock()
		for range 6 {
			source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 2})
			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
		}
		mu.Lock()
		require.Len(t, readAt, 2)
		require.Equal(t, 2*time.Second+confirmWindow, readAt[1].Sub(readAt[0]))
		mu.Unlock()
		cancel()
		<-done
	})
}

func TestWait_aConfirmingBatchThatAnswers404FailsItsWaitsWithTheReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: two deletes see failed@1 in one collection window, and the
		// batch-wait request answers 404 (an API that serves no batched
		// reads).
		var mu sync.Mutex
		var paths []string
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				writeJSON(t, w, map[string]string{})
				return
			}
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			writeJSON(t, w, map[string]string{"code": "NOT_FOUND", "message": "no route"})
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
			go func() { done <- handle.Delete(t.Context(), &LifecycleWaitOptions{Timeout: WaitForever}) }()
		}
		synctest.Wait()
		// When
		for _, id := range ids {
			source.send(id, stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		}
		// Then: the read could not be had, so each delete ends with the
		// report, never as a finished delete; one batch request was made.
		for range ids {
			err := <-done
			var terminal *SandboxTerminalStateError
			require.ErrorAs(t, err, &terminal)
			require.Equal(t, "failed", terminal.RawState)
		}
		for _, handle := range handles {
			require.NotEqual(t, SandboxStateDestroyed, handle.State())
		}
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{"/sandboxes/batch-wait"}, paths)
	})
}

func TestWait_anAppliedCorrectionDropsTheSharedReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: failed@1 is refuted by its read (booting), then corrected to
		// booting@1.
		var mu sync.Mutex
		var reads []time.Duration
		began := time.Now()
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads = append(reads, time.Since(began))
			mu.Unlock()
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 1})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// When: failed@1 is reported again.
		source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// Then: it is a new report, read again at once (not the dropped
		// report's stored read and back-off).
		mu.Lock()
		require.Len(t, reads, 2)
		mu.Unlock()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

// storedRefutingRead starts a wait for stopped whose confirming read of
// failed@1 shows status (refuting the report for it), and returns once that
// read is stored in the client's book. It runs inside a synctest bubble.
func storedRefutingRead(t *testing.T, status string) (*Sandbox, func()) {
	t.Helper()
	sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
		item := sandboxFixture("sbx")
		item["status"] = status
		writeJSON(t, w, item)
	})
	source := &broadcastSource{}
	sandbox.client.stateSource = source
	ctx, cancel := context.WithCancel(t.Context())
	longDone := make(chan error, 1)
	go func() {
		longDone <- sandbox.Wait(ctx, &WaitOptions{Until: []SandboxState{SandboxStateStopped}, Timeout: WaitForever})
	}()
	synctest.Wait()
	source.mu.Lock()
	require.Len(t, source.watches, 1)
	source.mu.Unlock()
	source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
	book := sandbox.client.confirmations()
	// The confirming read's collection window, then its answer.
	time.Sleep(confirmWindow)
	synctest.Wait()
	book.mu.Lock()
	s := book.ids[sandboxIdentity("sbx")]
	require.True(t, s != nil && s.report != nil && s.report.has)
	book.mu.Unlock()
	return sandbox, func() {
		cancel()
		require.ErrorIs(t, <-longDone, context.Canceled)
	}
}

func TestWait_aWaitThatReachesAStoredConfirmingReadPastItsBudgetJudgesIt(t *testing.T) {
	for _, test := range []struct {
		status string
		check  func(t *testing.T, err error)
	}{
		// The stored read refutes the report for this wait too: its budget
		// spent, its own timeout ends it.
		{"booting", func(t *testing.T, err error) { require.ErrorIs(t, err, ErrTimeout) }},
		// The stored read shows this wait's target.
		{"running", func(t *testing.T, err error) { require.NoError(t, err) }},
	} {
		t.Run(test.status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: another wait's read of failed@1, stored before this
				// wait's deadline, showed status; this wait (for started,
				// 200 ms) is on the sandbox's book.
				sandbox, stop := storedRefutingRead(t, test.status)
				defer stop()
				second, err := sandbox.client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				wait, err := second.newWait("wait", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				wait.deadline = time.Now().Add(200 * time.Millisecond)
				book := sandbox.client.confirmations()
				book.acquire("sbx")
				defer book.release("sbx")
				// When: it takes the report only past its budget (held up
				// before it reached the book).
				time.Sleep(300 * time.Millisecond)
				observer := &waitObserver{w: wait, watch: sandboxWatch{events: make(chan stateObservation)}}
				decided, err := observer.onEvent(t.Context(), stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				// Then: it decides by what the stored read showed, as Python
				// and TypeScript judge it when a wait registers, never by the
				// report the read refuted.
				require.True(t, decided)
				test.check(t, err)
			})
		})
	}
}

func TestWait_atTheDeadlineARepeatedReportIsJudgedByItsStoredRead(t *testing.T) {
	for _, test := range []struct {
		status string
		check  func(t *testing.T, err error)
	}{
		{"booting", func(t *testing.T, err error) { require.ErrorIs(t, err, ErrTimeout) }},
		{"running", func(t *testing.T, err error) { require.NoError(t, err) }},
	} {
		t.Run(test.status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: another wait's read of failed@1 showed status, and a
				// repeat of failed@1 is queued for a second wait whose deadline
				// fired.
				sandbox, stop := storedRefutingRead(t, test.status)
				defer stop()
				second, err := sandbox.client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				wait, err := second.newWait("wait", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				// The stored read ended before this wait's deadline.
				time.Sleep(20 * time.Millisecond)
				wait.deadline = time.Now().Add(-time.Millisecond)
				events := make(chan stateObservation, 1)
				events <- stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
				observer := &waitObserver{w: wait, watch: sandboxWatch{events: events}}
				// When
				decided, err := observer.onTimer(t.Context())
				// Then: the stored read decides, not the report it refuted.
				require.True(t, decided)
				test.check(t, err)
			})
		})
	}
}

func TestWait_aStoredReadPastTheBudgetDecidesByItsStateOrTheReport(t *testing.T) {
	for _, test := range []struct {
		name     string
		readEnds time.Duration
		fresh    stateObservation
		raw      string
	}{
		// A read that ended before the deadline and shows a terminal state no
		// lag can show raises with the read's state.
		{"terminal read", -time.Second, stateObservation{State: SandboxStateDestroyed, RawState: "deleted"}, "deleted"},
		// A read that ended after the deadline: the report was still
		// unconfirmed for this wait when its budget ran out.
		{"read after the deadline", time.Second, stateObservation{State: SandboxStateStarting, RawState: "booting"}, "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
				t.Error("no read is made")
			})
			wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			deadline := time.Now().Add(-time.Millisecond)
			wait.deadline = deadline
			report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
			observer := &waitObserver{w: wait, report: report, reportKey: reportKey(report)}
			r := &confirmReport{key: reportKey(report), version: 1, has: true, reads: 1}
			// When
			decided, err := observer.takeShared(t.Context(), sandbox.client.confirmations(), r,
				sharedRead{fresh: test.fresh, at: deadline.Add(test.readEnds)}, false)
			// Then
			require.True(t, decided)
			var terminal *SandboxTerminalStateError
			require.ErrorAs(t, err, &terminal)
			require.Equal(t, test.raw, terminal.RawState)
		})
	}
}

func TestConfirmRead_aReadyReadIsNotTakenPastTheWaitsBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 20 {
			// Given: a confirming read that answered running, and a member
			// whose budget ran out before it looked.
			sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(t, w, sandboxFixture("sbx"))
			})
			wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			wait.deadline = time.Now().Add(10 * time.Millisecond)
			fetch := wait.startConfirm(false)
			time.Sleep(time.Second)
			synctest.Wait()
			// When
			_, answer, _, readErr := wait.awaitConfirm(t.Context(), fetch, nil, nil)
			// Then: the read was not had for it.
			require.Equal(t, answerEnded, answer)
			require.ErrorIs(t, readErr, ErrTimeout)
		}
	})
}

func TestConfirmRead_closeWaitsForTheConfirmingRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a confirming read whose request is on the wire, against a
		// handler that takes 50 ms to finish after its request is cancelled.
		entered := make(chan struct{})
		var finished atomic.Bool
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
			time.Sleep(50 * time.Millisecond)
			finished.Store(true)
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		fetch := wait.startConfirm(false)
		<-entered
		answered := make(chan error, 1)
		go func() {
			_, _, _, readErr := wait.awaitConfirm(context.Background(), fetch, nil, nil)
			answered <- readErr
		}()
		// When
		closing := time.Now()
		require.NoError(t, sandbox.client.Close())
		// Then: Close returned only after the flush and its request ended
		// (50 ms later), and the member is answered then, not left blocked.
		require.True(t, finished.Load())
		require.Equal(t, 50*time.Millisecond, time.Since(closing))
		require.ErrorIs(t, <-answered, ErrClientClosed)
		require.Equal(t, 50*time.Millisecond, time.Since(closing))
	})
}

func TestConfirmRead_aReadStartedOnAClosedClientEndsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a closed client.
		sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
			t.Error("no request is sent")
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		require.NoError(t, sandbox.client.Close())
		// When
		fetch := wait.startConfirm(false)
		// Then: the read is answered with the closed-client error, no worker runs,
		// at the same instant.
		began := time.Now()
		<-fetch.done
		require.Equal(t, began, time.Now())
		require.ErrorIs(t, fetch.err, ErrClientClosed)
	})
}

func TestWait_atTheDeadlineAFrameDeliveredBeforeItIsTakenFirst(t *testing.T) {
	for _, test := range []struct {
		name   string
		frames []stateObservation
		check  func(t *testing.T, err error)
	}{
		{
			"terminal report",
			[]stateObservation{{State: SandboxStateError, RawState: "failed", Version: 2}},
			func(t *testing.T, err error) {
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, "failed", terminal.RawState)
			},
		},
		{
			"target",
			[]stateObservation{{State: SandboxStateStarted, RawState: "running", Version: 2}},
			func(t *testing.T, err error) { require.NoError(t, err) },
		},
		{"superseded report", []stateObservation{
			{State: SandboxStateError, RawState: "failed", Version: 2},
			{State: SandboxStateStarting, RawState: "booting", Version: 3},
		}, func(t *testing.T, err error) { require.ErrorIs(t, err, ErrTimeout) }},
		{"nothing", nil, func(t *testing.T, err error) { require.ErrorIs(t, err, ErrTimeout) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: frames the watch delivered before the deadline that the
			// wait has not handled when its deadline timer fires.
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
				t.Error("no read is made")
			})
			wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			wait.deadline = time.Now().Add(-time.Millisecond)
			events := make(chan stateObservation, len(test.frames))
			for _, frame := range test.frames {
				events <- frame
			}
			observer := &waitObserver{w: wait, watch: sandboxWatch{events: events}}
			// When
			decided, err := observer.onTimer(t.Context())
			// Then
			require.True(t, decided)
			test.check(t, err)
		})
	}
}

func TestWait_aNewerStateQueuedDuringAConfirmingReadSupersedesTheReport(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
	}{{"terminal read", http.StatusOK}, {"failed read", http.StatusServiceUnavailable}} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: failed@1 is being confirmed by a slow read that shows
				// failed again (or fails).
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					time.Sleep(time.Second)
					if test.status != http.StatusOK {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(test.status)
						writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "message": "busy"})
						return
					}
					item := sandboxFixture("sbx")
					item["status"] = "failed"
					writeJSON(t, w, item)
				})
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				done := make(chan error, 1)
				go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				// When: a newer state arrives while the read is on the wire,
				// then the target.
				source.send(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
				time.Sleep(2 * time.Second)
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 3})
				// Then: the newer state superseded the report, so neither the
				// read nor the report ended the wait; the target did.
				require.NoError(t, <-done)
			})
		})
	}
}

func TestWait_aRepeatOfARefutedReportDecidesNothingForAWaitWhoseTargetItIs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait for started sees destroyed@2; its read shows booting,
		// which refutes the report.
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		require.Equal(t, 1, reads)
		// When: a wait for destroyed registers and the report is repeated.
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		second := make(chan error, 1)
		go func() {
			second <- other.Wait(ctx, &WaitOptions{Until: []SandboxState{SandboxStateDestroyed}, Timeout: WaitForever})
		}()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// Then: the repeat decides nothing for it either (the read refuted
		// it), and no new read is made; a newer report does decide.
		select {
		case secondErr := <-second:
			t.Fatalf("the repeat of a refuted report ended the wait: %v", secondErr)
		default:
		}
		require.Equal(t, 1, reads)
		source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 3})
		require.NoError(t, <-second)
		cancel()
		<-first
	})
}

func TestConfirmRead_aMemberThatLeavesInTheWindowDoesNotBoundTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: an unbounded wait A and a 300 ms wait B share a confirming
		// read of failed@1, and A leaves inside the 20 ms window. The first
		// read stalls until its bound.
		var mu sync.Mutex
		var bounds []bool
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			_, bounded := r.Context().Deadline()
			mu.Lock()
			bounds = append(bounds, bounded)
			first := len(bounds) == 1
			mu.Unlock()
			if first {
				<-r.Context().Done()
				return
			}
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		aCtx, cancelA := context.WithCancel(t.Context())
		defer cancelA()
		aDone, bDone, cDone := make(chan error, 1), make(chan error, 1), make(chan error, 1)
		go func() { aDone <- sandbox.Wait(aCtx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		source.send(report)
		time.Sleep(5 * time.Millisecond)
		go func() { bDone <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 300 * time.Millisecond}) }()
		synctest.Wait()
		source.send(report)
		time.Sleep(5 * time.Millisecond)
		cancelA()
		require.ErrorIs(t, <-aDone, context.Canceled)
		time.Sleep(30 * time.Millisecond)
		// When: C (2 s) joins the read after it went out.
		go func() { cDone <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 2 * time.Second}) }()
		synctest.Wait()
		source.send(report)
		// Then: the request was bounded by B, the member still waiting when
		// it went out, so B ends with the report and C, outliving that
		// bound, reads again and sees running.
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, <-bDone, &terminal)
		require.NoError(t, <-cDone)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []bool{true, true}, bounds)
	})
}

func TestWait_aLateWaitJudgesANewerSharedReadItHasNotJudged(t *testing.T) {
	for _, entry := range []string{"stored", "deadline"} {
		t.Run(entry, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: A and B judge read #1 of failed@7 as refuting.
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads++
					item := sandboxFixture("sbx")
					if reads == 1 {
						item["status"] = "booting"
					}
					writeJSON(t, w, item)
				})
				client := sandbox.client
				other, err := client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				a, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				b, err := other.newWait("wait", []SandboxState{SandboxStateStarted})
				require.NoError(t, err)
				start := time.Now()
				a.deadline = start.Add(3 * time.Second)
				book := client.confirmations()
				book.acquire("sbx")
				book.acquire("sbx")
				defer book.release("sbx")
				defer book.release("sbx")
				report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 7}
				first := &waitObserver{w: a}
				second := &waitObserver{w: b}
				decided, err := first.confirmTerminal(t.Context(), report)
				require.False(t, decided)
				require.NoError(t, err)
				decided, err = second.confirmTerminal(t.Context(), report)
				require.False(t, decided)
				require.NoError(t, err)
				// When: B re-reads before A's deadline, finding A's target.
				// A is a delayed consumer: it is not scheduled again until 4s.
				time.Sleep(2 * time.Second)
				decided, err = second.confirmRead(t.Context(), true)
				require.True(t, decided)
				require.NoError(t, err)
				book.mu.Lock()
				r := book.ids[sandboxIdentity("sbx")].report
				readAt := r.lastAt
				require.Equal(t, 2, r.reads)
				book.mu.Unlock()
				time.Sleep(2 * time.Second)
				if entry == "stored" {
					decided, err = first.confirmRead(t.Context(), false)
				} else {
					first.queued = append(first.queued, report)
					decided, err = first.onTimer(t.Context())
				}
				// Then: the new stored read, not the previously judged read,
				// must decide A, since that target was read before its deadline.
				require.True(t, readAt.Before(a.deadline))
				require.True(t, decided)
				require.NoError(t, err)
			})
		})
	}
}

func TestWait_aWaitWhoseTargetIsARefutedReportNeverRaisesItsTarget(t *testing.T) {
	for _, mode := range []string{"reread503", "rereadSlowPastBudget", "rereadBooting", "delete"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a wait for started sees deleted@2; its read shows
				// booting, which refutes the report. Later reads fail (503),
				// stall past the second wait's budget, or show booting again.
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodDelete {
						writeJSON(t, w, map[string]string{})
						return
					}
					reads++
					if reads >= 2 {
						switch mode {
						case "reread503", "delete":
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusServiceUnavailable)
							writeJSON(t, w, map[string]any{"message": "unavailable", "code": "SERVICE_UNAVAILABLE"})
							return
						case "rereadSlowPastBudget":
							select {
							case <-time.After(10 * time.Second):
							case <-r.Context().Done():
								return
							}
						}
					}
					item := sandboxFixture("sbx")
					item["status"] = "booting"
					writeJSON(t, w, item)
				})
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				first := make(chan error, 1)
				go func() { first <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				// When: a wait for destroyed (3 s) sees the report repeated.
				other, err := sandbox.client.lifecycleSandbox("sbx")
				require.NoError(t, err)
				second := make(chan error, 1)
				go func() {
					if mode == "delete" {
						second <- other.Delete(ctx, &LifecycleWaitOptions{Timeout: 3 * time.Second})
						return
					}
					second <- other.Wait(ctx, &WaitOptions{Until: []SandboxState{SandboxStateDestroyed}, Timeout: 3 * time.Second})
				}()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
				// Then: the report decides nothing for it, whatever its later
				// reads do: it times out, never naming its own target as a
				// terminal state.
				err = <-second
				var terminal *SandboxTerminalStateError
				require.NotErrorAs(t, err, &terminal)
				require.ErrorIs(t, err, ErrTimeout)
				cancel()
				<-first
			})
		})
	}
}

func TestWait_atTheDeadlineARepeatOfARefutedReportIsNoTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait for started saw deleted@2 and its read showed booting,
		// which refuted the report.
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.mu.Lock()
		require.Len(t, source.watches, 1)
		source.mu.Unlock()
		source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
		book := sandbox.client.confirmations()
		// The confirming read's collection window, then its answer.
		time.Sleep(confirmWindow)
		synctest.Wait()
		book.mu.Lock()
		s := book.ids[sandboxIdentity("sbx")]
		require.True(t, s != nil && s.report != nil && s.report.refuted)
		book.mu.Unlock()
		// When: a wait for destroyed, whose deadline fired, has a repeat of that
		// report queued.
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		wait, err := other.newWait("wait", []SandboxState{SandboxStateDestroyed})
		require.NoError(t, err)
		time.Sleep(20 * time.Millisecond)
		wait.deadline = time.Now().Add(-time.Millisecond)
		events := make(chan stateObservation, 1)
		events <- stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2}
		observer := &waitObserver{w: wait, watch: sandboxWatch{events: events}}
		decided, err := observer.onTimer(t.Context())
		// Then: the repeat is no target for it; the stored read (booting) leaves
		// it to its timeout.
		require.True(t, decided)
		require.ErrorIs(t, err, ErrTimeout)
		cancel()
		<-first
	})
}

func TestWait_aRepeatOfARefutedReportLeavesTheHandleAsTheReadShowedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait for started saw deleted@2 and its read showed
		// booting, which refuted the report; a second handle waits for
		// destroyed.
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan error, 1)
		go func() { first <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		read := sandbox.State()
		require.NotEqual(t, SandboxStateDestroyed, read)
		other, err := sandbox.client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		second := make(chan error, 1)
		go func() {
			second <- other.Wait(ctx, &WaitOptions{Until: []SandboxState{SandboxStateDestroyed}, Timeout: WaitForever})
		}()
		synctest.Wait()
		// When: the report is repeated to both waits.
		source.send(stateObservation{State: SandboxStateDestroyed, RawState: "deleted", Version: 2})
		synctest.Wait()
		// Then: neither handle takes it (a terminal state for the first
		// wait, the target of the second): the first keeps what the read
		// showed, the second at most takes that read.
		require.Equal(t, read, sandbox.State())
		require.NotEqual(t, SandboxStateDestroyed, other.State())
		cancel()
		<-first
		<-second
	})
}

func TestWait_aLimitAfterAMoveRestartsTheFinalCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check re-subscribed at 45 s; at 46 s routing moves
		// the watch to another session, whose entry for the id was refused
		// with LIMIT at 45.5 s (after the old re-subscribe), and that refusal
		// wakes the wait before the move does.
		began := time.Now()
		var reads []time.Duration
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads = append(reads, time.Since(began))
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		var mu sync.Mutex
		var limitedAt time.Time
		signal := make(chan struct{})
		var moves atomic.Uint64
		source := &waitTestSource{events: make(chan stateObservation, 4)}
		source.sentAt = func() time.Time {
			if resubscribed := source.resubscribes(); len(resubscribed) > 0 {
				return resubscribed[len(resubscribed)-1]
			}
			return began
		}
		source.moves = moves.Load
		source.limited = func() (time.Time, <-chan struct{}) {
			mu.Lock()
			defer mu.Unlock()
			return limitedAt, signal
		}
		source.onResubscribe = func() {
			if len(source.resubscribes()) != 1 {
				return
			}
			time.AfterFunc(time.Second, func() {
				moves.Add(1)
				mu.Lock()
				limitedAt = time.Now().Add(-500 * time.Millisecond)
				close(signal)
				signal = make(chan struct{})
				mu.Unlock()
			})
		}
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: the check starts over on the new session at 46 s (the refusal
		// predates that re-subscribe) and, with no answer, reads once at the
		// end of its window (half the 14 s left), not at 46 s.
		require.NoError(t, err)
		require.Len(t, source.resubscribes(), 2)
		require.Equal(t, []time.Duration{53 * time.Second}, reads)
	})
}

func TestWait_theFinalChecksReadOutlivesTheSocketsFallback(t *testing.T) {
	for _, mode := range []string{"fallbackAnswers", "socketRecovers", "noFallback"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the final check re-subscribes at 45 s, hears nothing
				// and reads once at 52.5 s, unheld; that read is answered at
				// 55 s. At 53 s no socket can decide any more (the batched
				// reads start), and with socketRecovers the socket is back at
				// 54 s, before the answer; with noFallback the socket decides
				// throughout.
				began := time.Now()
				release := make(chan struct{})
				type request struct {
					at   time.Duration
					held bool
				}
				var mu sync.Mutex
				var requests []request
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					first := len(requests) == 0
					requests = append(requests, request{time.Since(began), r.URL.Query().Has("wait") || r.URL.Query().Has("wait_exact")})
					mu.Unlock()
					status := "running"
					if first {
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
						if mode != "socketRecovers" {
							status = "booting"
						}
					}
					item := sandboxFixture("sbx")
					item["status"] = status
					writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
				})
				source := &waitTestSource{events: make(chan stateObservation, 4)}
				sandbox.client.stateSource = source
				if mode != "noFallback" {
					time.AfterFunc(53*time.Second, func() { source.setReading(true) })
				}
				if mode == "socketRecovers" {
					time.AfterFunc(54*time.Second, func() { source.setReading(false) })
				}
				time.AfterFunc(55*time.Second, func() { close(release) })
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
				// Then: the one read is had in every case, and it is never
				// sent twice. With the socket back, its answer (running) ends
				// the wait; with no socket, the wait goes on with a held
				// batched read after it, which ends it; on a socket that
				// decides throughout, the wait runs out after that one read.
				mu.Lock()
				defer mu.Unlock()
				if mode == "noFallback" {
					require.ErrorIs(t, err, ErrRequestTimeout)
					require.Len(t, requests, 1)
					require.False(t, requests[0].held)
					return
				}
				require.NoError(t, err)
				require.NotEmpty(t, requests)
				require.False(t, requests[0].held)
				require.GreaterOrEqual(t, requests[0].at, 52*time.Second)
				if mode == "socketRecovers" {
					require.Len(t, requests, 1)
					return
				}
				require.Len(t, requests, 2)
				require.True(t, requests[1].held)
				require.GreaterOrEqual(t, requests[1].at, 55*time.Second)
			})
		})
	}
}

func TestWait_aRestartStepIsNotDecidedByASnapshotAlreadyOnItsWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a snapshot of a subscribe sent before the step is on its way
		// when the step registers (the held state is hidden meanwhile).
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &waitTestSource{events: make(chan stateObservation, 4), pending: true}
		sandbox.client.stateSource = source
		step, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		step.confirmHeld = true
		step.deadline = time.Now().Add(time.Minute)
		began := time.Now()
		done := make(chan error, 1)
		go func() { done <- step.run(t.Context()) }()
		time.Sleep(time.Second)
		synctest.Wait()
		// When: that snapshot arrives, answering a subscribe sent before the
		// step began.
		source.events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1, Answered: began.Add(-time.Second)}
		time.Sleep(time.Second)
		synctest.Wait()
		// Then: it decides nothing; the step re-subscribed, and the snapshot
		// answering that decides.
		select {
		case decided := <-done:
			t.Fatalf("decided by a snapshot from before the step: %v", decided)
		default:
		}
		require.Len(t, source.resubscribes(), 1)
		source.events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1, Answered: source.resubscribes()[0]}
		require.NoError(t, <-done)
		require.Zero(t, reads.Load())
	})
}

func TestWait_aFinalCheckAnswerTakenBeforeItsSendSignalStillCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check's re-subscribe is queued; it goes out, and
		// the hub signals that send and then delivers its answer.
		reads := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		wait.deadline = time.Now().Add(10 * time.Second)
		var sent time.Time
		changed := make(chan struct{})
		observer := &waitObserver{
			w: wait, retry: &waitReadRetry{}, silence: time.Second,
			watch: sandboxWatch{events: make(chan stateObservation, 1), activity: events.WatchLiveness{
				SentAt:      func() (time.Time, <-chan struct{}) { return sent, changed },
				Resubscribe: func(time.Duration) {},
			}},
		}
		defer observer.stopReading()
		observer.queueFinalResubscribe()
		sent = time.Now()
		close(changed)
		// When: the step takes the answer before the send signal (both are
		// ready, and select may pick either).
		answer := stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 7, Answered: sent}
		decided, err := observer.onWatch(t.Context(), answer, true)
		require.False(t, decided)
		require.NoError(t, err)
		observer.checkResubscribeSent()
		time.Sleep(time.Second)
		_, err = observer.onTimer(t.Context())
		require.NoError(t, err)
		time.Sleep(10 * time.Millisecond)
		synctest.Wait()
		// Then: its own answer counts: no read.
		require.Zero(t, reads)
	})
}

func TestWait_aStateAppliedUnderAnotherSpellingDropsTheSharedReport(t *testing.T) {
	for _, mode := range []string{"readAnswers", "budgetEnds"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: waits on two spellings of one sandbox; failed@7 under
				// the first starts a confirming read, answered at 2 s (with
				// failed).
				lower := "00000000-0000-0000-0000-000000000001"
				upper := "00000000000000000000000000000001"
				var reads atomic.Int32
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					reads.Add(1)
					select {
					case <-time.After(2 * time.Second):
					case <-r.Context().Done():
						return
					}
					item := sandboxFixture(lower)
					item["status"] = "failed"
					writeJSON(t, w, item)
				})
				client := sandbox.client
				source := &idSource{}
				client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				first, err := client.lifecycleSandbox(lower)
				require.NoError(t, err)
				second, err := client.lifecycleSandbox(upper)
				require.NoError(t, err)
				budget := WaitForever
				if mode == "budgetEnds" {
					budget = time.Second
				}
				firstDone, secondDone := make(chan error, 1), make(chan error, 1)
				go func() { firstDone <- first.Wait(ctx, &WaitOptions{Timeout: budget}) }()
				go func() { secondDone <- second.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
				synctest.Wait()
				source.send(lower, stateObservation{State: SandboxStateError, RawState: "failed", Version: 7})
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				require.EqualValues(t, 1, reads.Load())
				// When: booting@8 is applied under the second spelling while
				// that read is on the wire.
				source.send(upper, stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 8})
				time.Sleep(3 * time.Second)
				synctest.Wait()
				// Then: the report no longer stands: the read decides nothing
				// for the first wait (it waits on), or its budget ends in a
				// timeout, never the dropped report.
				if mode == "budgetEnds" {
					ended := <-firstDone
					var terminal *SandboxTerminalStateError
					require.NotErrorAs(t, ended, &terminal)
					require.ErrorIs(t, ended, ErrTimeout)
				} else {
					select {
					case ended := <-firstDone:
						t.Fatalf("decided by a dropped report: %v", ended)
					default:
					}
				}
				require.EqualValues(t, 1, reads.Load())
				cancel()
				<-secondDone
			})
		})
	}
}

func TestWait_aRestartStepIsNotDecidedByAPreStepSnapshotQueuedDuringAConfirmingRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a restart step (its confirmation began at registration, a
		// snapshot of an earlier subscribe being on its way) sees failed@1;
		// the confirming read takes 2 s and shows failed.
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
				return
			}
			item := sandboxFixture("sbx")
			item["status"] = "failed"
			writeJSON(t, w, item)
		})
		source := &waitTestSource{events: make(chan stateObservation, 4), pending: true}
		sandbox.client.stateSource = source
		step, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		step.confirmHeld = true
		step.deadline = time.Now().Add(time.Minute)
		began := time.Now()
		done := make(chan error, 1)
		go func() { done <- step.run(t.Context()) }()
		synctest.Wait()
		source.events <- stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// When: while the read is on the wire, a snapshot of started@2
		// answering a subscribe sent before the step arrives.
		source.events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2, Answered: began.Add(-time.Second)}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		// Then: it decides nothing for the step; the answer to the step's own
		// subscribe does.
		select {
		case decided := <-done:
			t.Fatalf("decided by a snapshot from before the step: %v", decided)
		default:
		}
		require.NotEmpty(t, source.resubscribes())
		source.events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2, Answered: source.resubscribes()[0]}
		require.NoError(t, <-done)
	})
}

func TestWait_atTheDeadlineAPreStepSnapshotDoesNotDecideARestartStep(t *testing.T) {
	// Given: a restart step whose confirmation began, its deadline passed,
	// with a snapshot of a subscribe sent before the step queued.
	sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, sandboxFixture("sbx"))
	})
	step, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	step.confirmHeld = true
	confirmSince := time.Now()
	step.deadline = confirmSince.Add(-time.Millisecond)
	events := make(chan stateObservation, 2)
	events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2, Answered: confirmSince.Add(-time.Second)}
	observer := &waitObserver{w: step, watch: sandboxWatch{events: events}, confirmSince: confirmSince}
	// When
	decided, err := observer.onTimer(t.Context())
	// Then: it is no target for the step: the step times out.
	require.True(t, decided)
	require.ErrorIs(t, err, ErrTimeout)
	// A snapshot answering the step's own subscribe still decides it.
	events <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2, Answered: confirmSince}
	observer = &waitObserver{w: step, watch: sandboxWatch{events: events}, confirmSince: confirmSince}
	decided, err = observer.onTimer(t.Context())
	require.True(t, decided)
	require.NoError(t, err)
}

func TestWait_aConfirmingReadShowingTheTargetDecidesNothingOnceANewerStateArrived(t *testing.T) {
	for _, raw := range []string{"booting", "lost"} {
		t.Run(raw, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: failed@1 starts a read, held on the wire; a newer state
				// (booting@2, or lost@2) arrives before it answers running.
				var reads atomic.Int32
				release := make(chan struct{})
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					reads.Add(1)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				source := &broadcastSource{}
				sandbox.client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
				synctest.Wait()
				source.send(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				time.Sleep(confirmWindow)
				synctest.Wait()
				require.EqualValues(t, 1, reads.Load())
				state := SandboxStateStarting
				if raw == "lost" {
					state = SandboxStateError
				}
				source.send(stateObservation{State: state, RawState: raw, Version: 2})
				synctest.Wait()
				// When
				close(release)
				time.Sleep(time.Second)
				synctest.Wait()
				// Then: the old read's answer decides nothing. On booting@2 the
				// wait goes on; lost@2 is a new report, confirmed by its own
				// read (which shows running).
				if raw == "booting" {
					select {
					case result := <-done:
						t.Fatalf("decided by a superseded read: %v", result)
					default:
					}
					require.EqualValues(t, 1, reads.Load())
					cancel()
					require.ErrorIs(t, <-done, context.Canceled)
					return
				}
				require.NoError(t, <-done)
				require.EqualValues(t, 2, reads.Load())
			})
		})
	}
}

func TestWait_aRefutedRepeatAtTheResubscribesInstantIsNoFinalCheckAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check re-subscribed at T; a snapshot answered it,
		// but it repeated a refuted report, received at that same instant T.
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		wait.deadline = time.Now().Add(time.Minute)
		at := time.Now()
		observer := &waitObserver{
			w: wait, retry: &waitReadRetry{}, watch: sandboxWatch{events: make(chan stateObservation)},
			resubscribedAt: at, repeatedAt: at, finalAnswered: true, silence: time.Second,
		}
		defer observer.stopReading()
		time.Sleep(time.Second)
		// When: the silence window ends.
		decided, err := observer.onTimer(t.Context())
		// Then: the repeat answered nothing: the one read goes out.
		require.False(t, decided)
		require.NoError(t, err)
		require.NotNil(t, observer.member)
		require.True(t, observer.once)
	})
}

func TestWait_aTerminalStateErrorNamesTheOperationOnEveryWaitPath(t *testing.T) {
	for _, test := range []struct{ path, call string }{
		{"confirming read", "wait"},
		{"confirming read", "delete"},
		{"batched read", "stop"},
		{"final check", "wait"},
		{"spent budget", "pause"},
		{"restart step", "restart"},
		{"refuted report re-read", "wait"},
	} {
		t.Run(test.path+"/"+test.call, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a sandbox whose reads show it failed (the first one
				// booting, for a refuted report's re-read; one slower than the
				// budget, for a spent budget).
				var reads atomic.Int32
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						writeJSON(t, w, map[string]string{"id": "sbx", "status": "stopping"})
						return
					}
					read := reads.Add(1)
					if test.path == "spent budget" {
						select {
						case <-time.After(5 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
					item := sandboxFixture("sbx")
					item["status"], item["error"] = "failed", "the host failed"
					if test.path == "refuted report re-read" && read == 1 {
						item["status"], item["error"] = "booting", nil
					}
					writeJSON(t, w, item)
				})
				var send func(stateObservation)
				switch test.path {
				case "batched read":
					sandbox.client.stateSource = noopStateSource{}
				case "final check":
					sandbox.client.stateSource = &waitTestSource{events: make(chan stateObservation, 4)}
				default:
					source := &broadcastSource{}
					sandbox.client.stateSource = source
					send = source.send
				}
				timeout := 10 * time.Second
				if test.path == "spent budget" {
					timeout = time.Second
				}
				done := make(chan error, 1)
				go func() {
					options := &LifecycleWaitOptions{Timeout: timeout}
					switch test.call {
					case "wait":
						done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: timeout})
					case "delete":
						done <- sandbox.Delete(t.Context(), options)
					case "stop":
						done <- sandbox.Stop(t.Context(), options)
					case "pause":
						done <- sandbox.Pause(t.Context(), options)
					case "restart":
						done <- sandbox.Restart(t.Context(), options)
					}
				}()
				synctest.Wait()
				// When: the stream reports the failure (a restart leaves
				// started first).
				if send != nil {
					if test.call == "restart" {
						send(stateObservation{State: SandboxStateStopping, RawState: "stopping", Version: 2})
						synctest.Wait()
					}
					send(stateObservation{State: SandboxStateError, RawState: "failed", Reason: "the host failed", Version: 3})
				}
				// Then: the error names the call.
				err := <-done
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, test.call, terminal.Operation)
				require.Equal(t, SandboxStateError, terminal.State)
				require.Equal(t, "failed", terminal.RawState)
				require.Contains(t, err.Error(), test.call+" did not complete: sandbox sbx is error: the host failed")
			})
		})
	}
}

func TestWait_aConfirmingWindowReadsOneSandboxOnceWhateverItsSpellings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: waits on two spellings of one sandbox. failed@7 under the
		// first starts a confirming read; within the same collection window,
		// lost@8 under the second starts the newer report's read, while the
		// first read still has its wait as a member.
		lower := "00000000-0000-0000-0000-000000000001"
		upper := "00000000000000000000000000000001"
		var mu sync.Mutex
		var requests []string
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requests = append(requests, r.URL.Path+"?ids="+r.URL.Query().Get("ids"))
			mu.Unlock()
			item := sandboxFixture(lower)
			item["status"] = "failed"
			if r.URL.Path == "/sandboxes/batch-wait" {
				writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
				return
			}
			writeJSON(t, w, item)
		})
		client := sandbox.client
		source := &idSource{}
		client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first, err := client.lifecycleSandbox(lower)
		require.NoError(t, err)
		second, err := client.lifecycleSandbox(upper)
		require.NoError(t, err)
		firstDone, secondDone := make(chan error, 1), make(chan error, 1)
		go func() { firstDone <- first.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		go func() { secondDone <- second.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.send(lower, stateObservation{State: SandboxStateError, RawState: "failed", Version: 7})
		synctest.Wait()
		source.send(upper, stateObservation{State: SandboxStateError, RawState: "lost", Version: 8})
		synctest.Wait()
		// When: the window flushes.
		time.Sleep(time.Second)
		synctest.Wait()
		// Then: one request reads the sandbox once, the plain read a lone
		// sandbox keeps (as Python and TypeScript group a window's ids by
		// identity), and its answer reaches both reads.
		mu.Lock()
		require.Equal(t, []string{"/sandboxes/" + lower + "?ids="}, requests)
		mu.Unlock()
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, <-secondDone, &terminal)
		require.Equal(t, "failed", terminal.RawState)
		cancel()
		<-firstDone
	})
}

func TestConfirmRead_theReReadBackOffRunsFromWhenTheAnswerArrived(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a confirming read whose request answered one second before
		// this wait took the result (its goroutine was slow to run).
		sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
		w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		observer := &waitObserver{w: w, retry: &waitReadRetry{}}
		book := sandbox.client.confirmations()
		report := &confirmReport{key: "failed@1", version: 1}
		fetch := &confirmFetch{
			id: "sbx", done: make(chan struct{}), members: 1, factor: 1,
			err: newSDKError(CodeServiceUnavailable, 503, "unavailable"), answeredAt: time.Now(),
		}
		close(fetch.done)
		report.fetch = fetch
		answered := fetch.answeredAt
		time.Sleep(time.Second)
		// When
		decided, again, err := observer.await(t.Context(), book, report, fetch)
		// Then: the back-off runs from the answer, the same instant for
		// every report the request read, not from when this wait took it
		// (the report is no longer the sandbox's, so the read decides
		// nothing).
		require.Equal(t, answered, report.lastAt)
		require.False(t, decided)
		require.False(t, again)
		require.NoError(t, err)
	})
}

func TestWait_aTerminalFrameOlderThanAnAppliedStateStartsNoReadWithNoReportPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: two waits on one sandbox, each with its own queue of frames:
		// a wait for stopped, and a pause (started fails it). No terminal
		// report has been made yet. The first wait applies pausing@8 while
		// the pause still has started@7 queued (each wait takes its frames in
		// its own time).
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writeJSON(t, w, map[string]string{})
				return
			}
			reads.Add(1)
			// A read that lags shows the older state.
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		source := &idSource{}
		sandbox.client.stateSource = source
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopDone, pauseDone := make(chan error, 1), make(chan error, 1)
		go func() {
			stopDone <- sandbox.Wait(ctx, &WaitOptions{Until: []SandboxState{SandboxStateStopped}, Timeout: WaitForever})
		}()
		synctest.Wait()
		go func() { pauseDone <- sandbox.Pause(ctx, &LifecycleWaitOptions{Timeout: WaitForever}) }()
		synctest.Wait()
		source.mu.Lock()
		first, second := source.watches["sbx"][0], source.watches["sbx"][1]
		source.mu.Unlock()
		first <- stateObservation{State: SandboxStatePausing, RawState: "pausing", Version: 8}
		synctest.Wait()
		// When: the pause takes its queued started@7.
		second <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 7}
		time.Sleep(time.Second)
		synctest.Wait()
		// Then: it is no new report (pausing@8 superseded it): no read, and
		// the pause goes on until its own frames decide it.
		require.Zero(t, reads.Load())
		select {
		case err := <-pauseDone:
			t.Fatalf("decided by a superseded frame: %v", err)
		default:
		}
		second <- stateObservation{State: SandboxStatePausing, RawState: "pausing", Version: 8}
		second <- stateObservation{State: SandboxStatePaused, RawState: "paused", Version: 9}
		require.NoError(t, <-pauseDone)
		cancel()
		<-stopDone
	})
}

func TestConfirmRead_aWaitThatJoinsAnAnsweredReadNotYetTakenIsDecidedByItAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the shared read of failed@1 has been answered (its fetch is
		// done, showing running) but no member has taken it into the report
		// yet, so the report still points at the fetch.
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		w.deadline = time.Now().Add(time.Minute)
		book := sandbox.client.confirmations()
		book.acquire("sbx")
		defer book.release("sbx")
		item, err := parseSandbox([]byte(`{"id":"sbx","name":"sbx","class":"linux","status":"running","cpu":1,` +
			`"cores_max":1,"memory_mib":1024,"disk_mib":1024,"port_map":[],"region_id":"region-a"}`))
		require.NoError(t, err)
		fetch := &confirmFetch{id: "sbx", done: make(chan struct{}), members: 1, factor: 1, item: item, found: true, full: true}
		close(fetch.done)
		book.mu.Lock()
		book.ids[sandboxIdentity("sbx")].report = &confirmReport{key: "failed@1", version: 1, fetch: fetch, reads: 1}
		book.mu.Unlock()
		report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		observer := &waitObserver{w: w, retry: &waitReadRetry{}, report: report, reportKey: reportKey(report)}
		began := time.Now()
		// When: the newcomer joins that read.
		decided, err := observer.confirmRead(t.Context(), false)
		// Then: it takes the answered read at once (no wait, no new request)
		// and is decided by it: a completed fetch is never waited on.
		require.NoError(t, err)
		require.True(t, decided)
		require.Zero(t, time.Since(began))
		require.Zero(t, reads.Load())
	})
}

func TestWait_atTheDeadlineTakesEveryUpdateTheHubHandedToTheWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the hub has handed the watch three updates, the target last;
		// only the first is in the channel, and the others are still on their
		// way from the hub's backlog (a forwarder hands them over one by one).
		sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
			t.Error("no read is made")
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		wait.deadline = time.Now().Add(-time.Millisecond)
		updates := make(chan stateObservation, 1)
		updates <- stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 1}
		go func() {
			for _, next := range []stateObservation{
				{State: SandboxStateStarting, RawState: "booting", Version: 2},
				{State: SandboxStateStarted, RawState: "running", Version: 3},
			} {
				time.Sleep(time.Millisecond)
				updates <- next
			}
		}()
		observer := &waitObserver{w: wait, watch: sandboxWatch{events: updates, activity: events.WatchLiveness{
			Delivered: func() uint64 { return 3 },
		}}}
		// When: the deadline hits.
		decided, err := observer.atDeadline(t.Context())
		// Then: the target the hub delivered decides, with no read.
		require.True(t, decided)
		require.NoError(t, err)
		require.Equal(t, SandboxStateStarted, sandbox.State())
	})
}

func TestWait_atTheDeadlineRecordsADeliveredStateThatIsNeitherTargetNorTerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait for started whose deadline passed as the hub handed
		// its watch a booting update, after a stopped report it was holding.
		sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
			t.Error("no read is made")
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		wait.terminal = append(wait.terminal, SandboxStateStopped)
		wait.deadline = time.Now().Add(-time.Millisecond)
		updates := make(chan stateObservation, 2)
		updates <- stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 1}
		updates <- stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2}
		observer := &waitObserver{w: wait, watch: sandboxWatch{events: updates, activity: events.WatchLiveness{
			Delivered: func() uint64 { return 2 },
		}}}
		// When: the deadline hits.
		decided, err := observer.atDeadline(t.Context())
		// Then: the wait times out, and the handle holds the latest state the
		// stream reported, as when the wait handles a frame before its deadline.
		require.True(t, decided)
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, SandboxStateStarting, sandbox.State())
		require.Equal(t, "booting", sandbox.rawState())
	})
}

func TestWait_atTheDeadlineAnOlderTerminalFrameAfterANewerStateDecidesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: at the deadline the backlog holds a newer booting (version 3)
		// and then an older stopped (version 2), a terminal state of the wait.
		sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {
			t.Error("no read is made")
		})
		wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		wait.terminal = append(wait.terminal, SandboxStateStopped)
		wait.deadline = time.Now().Add(-time.Millisecond)
		updates := make(chan stateObservation, 2)
		updates <- stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 3}
		updates <- stateObservation{State: SandboxStateStopped, RawState: "stopped", Version: 2}
		observer := &waitObserver{w: wait, watch: sandboxWatch{events: updates, activity: events.WatchLiveness{
			Delivered: func() uint64 { return 2 },
		}}}
		// When: the deadline hits.
		decided, err := observer.atDeadline(t.Context())
		// Then: the older stopped does not stand against the newer state: the
		// wait times out, and the handle keeps the newer state.
		require.True(t, decided)
		require.ErrorIs(t, err, ErrRequestTimeout)
		var terminal *SandboxTerminalStateError
		require.NotErrorAs(t, err, &terminal)
		require.Equal(t, SandboxStateStarting, sandbox.State())
	})
}

// trickleSource hands its frames to the wait as the hub's per-watch backlog
// does: one slot in the channel, the rest forwarded one at a time, each
// after a pause on the bubble's clock, so a frame counted as delivered may
// still be on its way. Delivered counts every frame pushed.
type trickleSource struct {
	mu      sync.Mutex
	backlog []stateObservation
	wake    chan struct{}
	pushed  atomic.Uint64
}

func newTrickleSource() *trickleSource {
	return &trickleSource{wake: make(chan struct{}, 1)}
}

func (s *trickleSource) watch(ctx context.Context, _, _ string) (<-chan stateObservation, func(), events.WatchLiveness) {
	out := make(chan stateObservation, 1)
	done := make(chan struct{})
	go func() {
		for {
			s.mu.Lock()
			if len(s.backlog) == 0 {
				s.mu.Unlock()
				select {
				case <-s.wake:
					continue
				case <-done:
					return
				case <-ctx.Done():
					return
				}
			}
			next := s.backlog[0]
			s.backlog = s.backlog[1:]
			s.mu.Unlock()
			select {
			case out <- next:
			case <-done:
				return
			case <-ctx.Done():
				return
			}
			pause := time.NewTimer(time.Millisecond)
			select {
			case <-pause.C:
			case <-done:
				pause.Stop()
				return
			case <-ctx.Done():
				pause.Stop()
				return
			}
		}
	}()
	var once sync.Once
	return out, func() { once.Do(func() { close(done) }) }, events.WatchLiveness{
		Jitter:    func(d time.Duration) time.Duration { return d },
		Delivered: s.pushed.Load,
	}
}

func (s *trickleSource) push(frames ...stateObservation) {
	s.mu.Lock()
	s.backlog = append(s.backlog, frames...)
	s.pushed.Add(uint64(len(frames)))
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func TestWait_aNewerTargetDeliveredDuringAConfirmingReadWinsOverItsAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the wait's confirming read of failed@1 is on the wire; two
		// repeats of the report, then running@2, are delivered meanwhile
		// (one waits in the channel's slot, the rest are still being
		// forwarded when the read answers).
		gate := make(chan struct{})
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			<-gate
			item := sandboxFixture("sbx")
			item["status"] = "failed"
			writeJSON(t, w, item)
		})
		source := newTrickleSource()
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		failed := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		source.push(failed)
		time.Sleep(confirmWindow)
		synctest.Wait()
		require.Equal(t, 1, reads)
		source.push(failed, failed, stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		time.Sleep(time.Millisecond)
		synctest.Wait()
		// When: the read answers with the report's state.
		close(gate)
		// Then: the newer target already delivered wins over the read.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Equal(t, 1, reads)
	})
}

func TestWait_theFinalCheckTakesAnAnswerDeliveredBeforeItsWindowEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a 4 s wait (no jitter): its final check re-subscribes at
		// 3 s with a 0.5 s window. Just before the window ends, a frame and
		// then the id's answer to that re-subscribe are delivered; the answer
		// is still being forwarded when the window's timer fires.
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			reads++
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		source := newTrickleSource()
		sandbox.client.stateSource = source
		began := time.Now()
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 4 * time.Second}) }()
		time.Sleep(3500*time.Millisecond - 500*time.Microsecond)
		synctest.Wait()
		source.push(
			stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2},
			stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 3, Answered: began.Add(3 * time.Second)},
		)
		// When: the wait runs out.
		err := <-done
		// Then: the answer counted: nothing was read.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Zero(t, reads)
	})
}

func TestWait_aTargetDeliveredBeforeTheFinalChecksReadAnswersWinsOverItsAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a 4 s wait (no jitter) whose final check's one read went out
		// at 3.5 s and is held; its answer will show an older failed. The
		// socket then delivers booting and running: running is still on its
		// way from the watch's backlog when the read answers.
		gate, started := make(chan struct{}), make(chan struct{})
		reads := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			close(started)
			<-gate
			item := sandboxFixture("sbx")
			item["status"] = "failed"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		source := newTrickleSource()
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 4 * time.Second}) }()
		time.Sleep(3600 * time.Millisecond)
		<-started
		source.push(
			stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 1},
			stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2},
		)
		synctest.Wait()
		// When: the read answers.
		close(gate)
		// Then: the target the watch was handed first wins over the read.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Equal(t, 1, reads)
	})
}

// writeUnauthorized answers a request with a refused credential.
func writeUnauthorized(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	writeJSON(t, w, map[string]string{"code": "UNAUTHORIZED", "message": "refused", "source": "API"})
}

func TestWait_aTargetDeliveredBeforeTheFinalChecksReadIsRefusedWinsOverTheRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: as above, but the held read is refused (401).
		gate, started := make(chan struct{}), make(chan struct{})
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			close(started)
			<-gate
			writeUnauthorized(t, w)
		})
		source := newTrickleSource()
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 4 * time.Second}) }()
		time.Sleep(3600 * time.Millisecond)
		<-started
		source.push(
			stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 1},
			stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2},
		)
		synctest.Wait()
		// When: the read is refused.
		close(gate)
		// Then: the target the watch was handed first wins over the refusal.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
	})
}

func TestWait_aTargetDeliveredDuringARefusedConfirmingReadWinsOverTheRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the confirming read of failed@1 is on the wire; running@2
		// is delivered meanwhile, still on its way when the read answers.
		gate := make(chan struct{})
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			<-gate
			writeUnauthorized(t, w)
		})
		source := newTrickleSource()
		sandbox.client.stateSource = source
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		failed := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		source.push(failed)
		time.Sleep(confirmWindow)
		synctest.Wait()
		require.Equal(t, 1, reads)
		source.push(failed, stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		time.Sleep(time.Millisecond)
		synctest.Wait()
		// When: the read is refused (401).
		close(gate)
		// Then: the newer target already delivered wins over the refusal.
		require.NoError(t, <-done)
		require.Equal(t, SandboxStateStarted, sandbox.State())
		require.Equal(t, 1, reads)
	})
}

func TestWait_aReadAnsweredAfterTheDeadlineTakesTheTargetDeliveredBeforeIt(t *testing.T) {
	// Given: a wait whose budget is spent, whose watch was handed running
	// before the deadline (not taken yet), and a batched read's answer
	// showing failed that the wait takes first (Go's select picks between
	// ready cases at random).
	fake := newFakeServer(t, nil)
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	w.deadline = time.Now().Add(-time.Millisecond)
	frames := make(chan stateObservation, 1)
	frames <- stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2}
	delivered := uint64(1)
	observer := &waitObserver{w: w, retry: &waitReadRetry{}, watch: sandboxWatch{
		events: frames, activity: events.WatchLiveness{Delivered: func() uint64 { return delivered }},
	}}
	item, err := parseSandbox([]byte(`{"id":"sbx","name":"sbx","class":"linux","status":"failed","cpu":1,"cores_max":1,` +
		`"memory_mib":1024,"disk_mib":1024,"port_map":[],"region_id":"region-a"}`))
	require.NoError(t, err)
	// When
	done, err := observer.onRead(t.Context(), &batchResult{detail: item, found: true})
	// Then: the deadline decides as when its timer is taken first: the
	// target delivered before it wins.
	require.True(t, done)
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
}

// spentObserver is a wait for started whose budget is spent, judging a
// confirmation of failed@1, whose watch was handed frames before the
// deadline that it has not taken yet.
func spentObserver(t *testing.T, frames ...stateObservation) (*waitObserver, *Sandbox) {
	t.Helper()
	fake := newFakeServer(t, nil)
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	w.deadline = time.Now().Add(-time.Millisecond)
	queue := make(chan stateObservation, len(frames))
	for _, frame := range frames {
		queue <- frame
	}
	delivered := uint64(len(frames))
	report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
	return &waitObserver{w: w, retry: &waitReadRetry{}, report: report, reportKey: reportKey(report), watch: sandboxWatch{
		events: queue, activity: events.WatchLiveness{Delivered: func() uint64 { return delivered }},
	}}, sandbox
}

func TestWait_aSpentBudgetDecidesByTheFramesDeliveredBeforeTheDeadline(t *testing.T) {
	running := stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2}
	booting := stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2}
	gone := stateObservation{NotFound: true}
	for _, test := range []struct {
		name   string
		frames []stateObservation
		decide func(o *waitObserver) (bool, error)
		want   error
	}{
		// A stored read that refutes the report, read before the deadline,
		// reached once the budget is spent: the target handed before wins.
		{"a refuting stored read", []stateObservation{running}, func(o *waitObserver) (bool, error) {
			r := &confirmReport{key: o.reportKey, version: 1}
			return o.takeShared(context.Background(), o.w.sandbox.client.confirmations(), r,
				sharedRead{fresh: booting, at: time.Now().Add(-time.Second)}, false)
		}, nil},
		// A re-read of a report this wait already refuted, past its budget.
		{"a stored read it already judged", []stateObservation{running}, func(o *waitObserver) (bool, error) {
			r := &confirmReport{key: o.reportKey, version: 1}
			return o.takeShared(context.Background(), o.w.sandbox.client.confirmations(), r,
				sharedRead{fresh: booting, at: time.Now().Add(-time.Second)}, true)
		}, nil},
		// The report no longer stands: the sandbox's NOT_FOUND, handed
		// before the deadline, ends the wait as it does on the stream.
		{"a superseded report", []stateObservation{gone}, func(o *waitObserver) (bool, error) {
			return o.reportDecides(context.Background())
		}, ErrNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			observer, sandbox := spentObserver(t, test.frames...)
			// When
			done, err := test.decide(observer)
			// Then: the deadline decides as when its timer is taken first.
			require.True(t, done)
			if test.want == nil {
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
			} else {
				require.ErrorIs(t, err, test.want)
			}
		})
	}
}

func TestResume_aMacOSTargetQueuedBehindAConfirmingReadStillReadsAfterTheTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a macOS Resume confirms failed@1; its read is held while
		// failed@1 repeats and running@2 is delivered. Only a read after
		// running carries the new boot mode and reservation.
		gate, started := make(chan struct{}), make(chan struct{})
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writeJSON(t, w, map[string]string{})
				return
			}
			reads++
			item := sandboxFixture("sbx")
			item["class"] = "macos"
			item["status"], item["mac_boot_mode"], item["reservation_id"] = "failed", "cold", "old-reservation"
			if reads == 1 {
				close(started)
				<-gate
			} else {
				item["status"], item["mac_boot_mode"], item["reservation_id"] = "running", "warm", "new-reservation"
			}
			writeJSON(t, w, item)
		})
		sandbox.info.Class = SandboxClassMacOS
		source := newTrickleSource()
		sandbox.client.stateSource = source
		result := make(chan error, 1)
		go func() { result <- sandbox.Resume(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		failed := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		source.push(failed)
		<-started
		source.push(failed, stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		synctest.Wait()
		// When: the confirming read answers after the target was delivered.
		close(gate)
		// Then: the queued target wins and is followed by the read after it.
		require.NoError(t, <-result)
		require.Equal(t, 2, reads)
		require.Equal(t, MacBootMode("warm"), sandbox.Info().MacBootMode)
		require.Equal(t, "new-reservation", sandbox.Info().ReservationID)
	})
}

func TestDelete_aNotFoundAnswerToASupersededConfirmationDoesNotComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: Delete confirms failed@1; while its read is held, booting@2
		// and booting@3 are delivered (the report no longer stands).
		gate, started := make(chan struct{}), make(chan struct{})
		var batches []string
		var plain []time.Time
		began := time.Now()
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writeJSON(t, w, map[string]string{})
				return
			}
			if r.URL.Path == "/sandboxes/batch-wait" {
				// Later: the final check's one read, still booting.
				batches = append(batches, r.URL.RawQuery)
				item := sandboxFixture("sbx")
				item["status"] = "booting"
				writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
				return
			}
			plain = append(plain, time.Now())
			if len(plain) == 1 {
				close(started)
				<-gate
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			writeJSON(t, w, map[string]string{"code": "NOT_FOUND", "source": "API", "message": "missing"})
		})
		source := newTrickleSource()
		sandbox.client.stateSource = source
		result := make(chan error, 1)
		go func() { result <- sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: time.Second}) }()
		synctest.Wait()
		source.push(stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
		<-started
		source.push(
			stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2},
			stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 3},
		)
		synctest.Wait()
		// When: the read answers 404.
		close(gate)
		// Then: its answer decides nothing, as in Python and TypeScript. The
		// final check's one read (booting) decides nothing either: the
		// delete runs out.
		require.ErrorIs(t, <-result, ErrRequestTimeout)
		require.Equal(t, SandboxStateStarting, sandbox.State())
		require.Len(t, plain, 1)
		require.Len(t, batches, 1)
		require.Equal(t, 20*time.Millisecond, plain[0].Sub(began))
	})
}

// deliveredObserver is a wait for started confirming failed@1, its watch fed
// by a trickleSource, its reads answered by handler.
func deliveredObserver(t *testing.T, handler http.HandlerFunc) (*waitObserver, *trickleSource) {
	t.Helper()
	sandbox := virtualBatchSandbox(t, handler)
	wait, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	wait.deadline = time.Now().Add(time.Minute)
	source := newTrickleSource()
	ch, release, live := source.watch(t.Context(), sandbox.id, "")
	t.Cleanup(release)
	book := sandbox.client.confirmations()
	book.acquire(sandbox.id)
	t.Cleanup(func() { book.release(sandbox.id) })
	report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
	o := &waitObserver{
		w: wait, retry: &waitReadRetry{}, report: report, reportKey: reportKey(report),
		watch: sandboxWatch{events: ch, activity: live},
	}
	t.Cleanup(o.stopReading)
	return o, source
}

func TestWait_aDueReReadTakesATargetDeliveredBeforeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a refuted report's re-read falls due while booting@2 and
		// running@9 have been delivered to the watch.
		requests := 0
		o, source := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
			requests++
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, item)
		})
		r := &confirmReport{
			key: o.reportKey, version: 1, has: true, refuted: true, reads: 1,
			lastAt: time.Now().Add(-3 * time.Second), fresh: stateObservation{State: SandboxStateStarting, RawState: "booting"},
		}
		o.w.sandbox.client.confirmations().ids[sandboxIdentity("sbx")].report = r
		o.judged, o.judgedReads = r, 1
		o.rereadAt = time.Now().Add(-time.Millisecond)
		booting := stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2}
		source.push(booting, stateObservation{State: SandboxStateStarted, RawState: "running", Version: 9})
		synctest.Wait()
		// When: the re-read's timer is taken first.
		done, err := o.onTimer(t.Context())
		// Then: the delivered target ends the wait with no read.
		require.True(t, done)
		require.NoError(t, err)
		require.Zero(t, requests)
		require.Equal(t, 1, r.reads)
	})
}

func TestWait_aFinalCheckSignalTakesTheFramesDeliveredBeforeItsRead(t *testing.T) {
	for _, signal := range []string{"LIMIT", "unsent"} {
		t.Run(signal, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: running was delivered to the watch before the final
				// check's LIMIT or its unsent window was looked at.
				requests := 0
				o, source := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
					requests++
					item := sandboxFixture("sbx")
					item["status"] = "booting"
					writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
				})
				source.push(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 9})
				synctest.Wait()
				// When
				switch signal {
				case "LIMIT":
					o.resubscribedAt = time.Now().Add(-time.Second)
					o.watch.activity.Limited = func() (time.Time, <-chan struct{}) { return time.Now(), nil }
					o.checkLimited(t.Context())
				case "unsent":
					o.queuedAt, o.sendBy = time.Now().Add(-time.Second), time.Now().Add(-time.Millisecond)
					o.checkUnsent(t.Context())
				}
				synctest.Wait()
				// Then: no read starts; the delivered target decides next.
				require.Zero(t, requests)
				require.Nil(t, o.member)
				done, err := o.step(t.Context())
				require.True(t, done)
				require.NoError(t, err)
			})
		})
	}
}

func TestWait_aRestartStepWhoseDeadlinePassedWithAHeldTarget_reportsTheBindingDeadline(t *testing.T) {
	for _, test := range []struct {
		name            string
		contextDeadline bool
		want, notWant   error
	}{
		{"caller deadline", true, context.DeadlineExceeded, nil},
		{"own budget", false, ErrRequestTimeout, context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a restart step (confirmHeld) whose deadline passed as a
				// held target arrived: a held target confirms nothing.
				o, source := deliveredObserver(t, func(http.ResponseWriter, *http.Request) {})
				o.w.confirmHeld = true
				o.w.deadline, o.w.contextDeadline = time.Now().Add(-time.Millisecond), test.contextDeadline
				o.report, o.reportKey = stateObservation{}, ""
				source.push(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1, Held: true})
				synctest.Wait()
				// When: the deadline decides.
				decided, err := o.atDeadline(t.Context())
				// Then: the deadline that binds is the one reported.
				require.True(t, decided)
				require.ErrorIs(t, err, test.want)
				if test.notWant != nil {
					require.NotErrorIs(t, err, test.notWant)
				} else {
					require.ErrorIs(t, err, ErrClientTimeout)
					require.False(t, waitSDKTimeout(err))
				}
			})
		})
	}
}

func TestResume_aCloseDuringTheMacOSReadAfterTheTargetWins(t *testing.T) {
	for _, answer := range []string{"running", "booting", "deleted", "503"} {
		t.Run(answer, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a macOS Resume saw its target; its read after the
				// target is on the wire.
				gate, started := make(chan struct{}), make(chan struct{})
				reads := 0
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						writeJSON(t, w, map[string]string{})
						return
					}
					reads++
					if reads == 1 {
						close(started)
						<-gate
					}
					if answer == "503" {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "message": "busy", "source": "API"})
						return
					}
					item := sandboxFixture("sbx")
					item["class"], item["status"] = "macos", answer
					writeJSON(t, w, item)
				})
				sandbox.info.Class = SandboxClassMacOS
				source := newTrickleSource()
				sandbox.client.stateSource = source
				result := make(chan error, 1)
				go func() { result <- sandbox.Resume(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
				synctest.Wait()
				source.push(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1})
				<-started
				// When: the client closes while the read is on the wire, and
				// the read then answers.
				closed := make(chan error, 1)
				go func() { closed <- sandbox.client.Close() }()
				synctest.Wait()
				close(gate)
				// Then: the close wins, whatever the answer.
				require.ErrorIs(t, <-result, ErrClientClosed)
				require.NoError(t, <-closed)
			})
		})
	}
}

func TestWait_anUnsentFinalCheckReadsOnceAfterTheFramesDeliveredBeforeIt(t *testing.T) {
	for _, test := range []struct {
		name  string
		late  bool
		frame bool
	}{
		// The connection closed after the window passed on an open one
		// (sendLate), and its reconnect hangs.
		{"closed after the window", true, false},
		{"closed after the window, a frame delivered", true, true},
		// The window ended with no open connection.
		{"no connection at the window's end, a frame delivered", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a 10 s wait whose final-check re-subscribe is still
				// unsent after its window; booting@2 (no answer, no target)
				// may have been delivered meanwhile.
				requests := 0
				o, source := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
					requests++
					item := sandboxFixture("sbx")
					item["status"] = "running"
					writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
				})
				o.report, o.reportKey = stateObservation{}, ""
				start := time.Now()
				o.w.deadline = start.Add(10 * time.Second)
				o.silence = 5 * time.Second
				o.queuedAt, o.sendBy, o.sendLate = start.Add(-6*time.Second), start.Add(-time.Second), test.late
				o.watch.activity.Open = func() bool { return false }
				if test.frame {
					source.push(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
					synctest.Wait()
				}
				// When: the unsent check runs (the connection's end woke it).
				o.checkUnsent(t.Context())
				var err error
				for {
					done, stepErr := o.step(t.Context())
					if done {
						err = stepErr
						break
					}
				}
				// Then: the queued frame is handled, then the one read
				// decides at once, well inside the budget.
				require.NoError(t, err)
				require.Equal(t, 1, requests)
				require.Equal(t, SandboxStateStarted, o.w.sandbox.State())
				require.Less(t, time.Since(start), time.Second)
			})
		})
	}
}

func TestWait_aFinalCheckLimitReadsOnceAfterAFrameThatIsNoAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the re-subscribed id was refused with LIMIT, and booting@2
		// (no answer, no target) was delivered before the refusal was looked at.
		requests := 0
		o, source := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
			requests++
			item := sandboxFixture("sbx")
			item["status"] = "running"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		o.report, o.reportKey = stateObservation{}, ""
		start := time.Now()
		o.w.deadline = start.Add(10 * time.Second)
		o.silence = 5 * time.Second
		source.push(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
		synctest.Wait()
		fired := make(chan struct{})
		close(fired)
		o.resubscribedAt, o.limited = start.Add(-time.Second), fired
		o.watch.activity.Limited = func() (time.Time, <-chan struct{}) { return start, make(chan struct{}) }
		// When
		o.checkLimited(t.Context())
		var err error
		for {
			done, stepErr := o.step(t.Context())
			if done {
				err = stepErr
				break
			}
		}
		// Then: the frame is handled first, then the one read decides.
		require.NoError(t, err)
		require.Equal(t, 1, requests)
		require.Less(t, time.Since(start), time.Second)
	})
}

func TestWait_aFailedReReadOfARefutedTargetReportArmsTheNextReRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: running@1, this wait's target, repeats a report a read
		// refuted (it showed booting); its re-read is due. That re-read fails
		// with a 503; the platform then commits running with no new frame.
		var at []time.Duration
		start := time.Now()
		o, _ := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
			at = append(at, time.Since(start))
			if len(at) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "message": "busy", "source": "API"})
				return
			}
			item := sandboxFixture("sbx")
			item["status"] = "running"
			writeJSON(t, w, item)
		})
		running := stateObservation{State: SandboxStateStarted, RawState: "running", Version: 1}
		o.report, o.reportKey = running, reportKey(running)
		r := &confirmReport{
			key: o.reportKey, version: 1, has: true, refuted: true, reads: 1,
			lastAt: start.Add(-3 * time.Second), fresh: stateObservation{State: SandboxStateStarting, RawState: "booting"},
		}
		o.w.sandbox.client.confirmations().ids[sandboxIdentity("sbx")].report = r
		o.judged, o.judgedReads = r, 1
		o.rereadAt = start
		// When
		var err error
		for {
			done, stepErr := o.step(t.Context())
			if done {
				err = stepErr
				break
			}
		}
		// Then: the failed re-read armed the next one on the back-off (4 s
		// after its answer), which sees the commit.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{20 * time.Millisecond, 4*time.Second + 40*time.Millisecond}, at)
	})
}

func TestWait_aSocketThatReadsInBatchesDuringTheFinalChecksSendWindowReadsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the final check's re-subscribe is queued; the socket then
		// reads in batches (its next connect is far away) before it goes out.
		var queries []string
		start := time.Now()
		o, _ := deliveredObserver(t, func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.RawQuery)
			item := sandboxFixture("sbx")
			item["status"] = "running"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		o.report, o.reportKey = stateObservation{}, ""
		o.w.deadline = start.Add(10 * time.Second)
		o.silence = 5 * time.Second
		o.queuedAt, o.sendBy = start, start.Add(2*time.Second)
		o.watch.activity.Reading = func() (bool, <-chan struct{}) { return true, make(chan struct{}) }
		// When: the change wakes the wait.
		decided, err := o.followReading(t.Context())
		require.False(t, decided)
		require.NoError(t, err)
		for {
			done, stepErr := o.step(t.Context())
			if done {
				err = stepErr
				break
			}
		}
		// Then: the batched reads take the wait, as the contract has it (a
		// wait read in batches has no final check): one read held for the
		// target over the budget left, which answers at once.
		require.NoError(t, err)
		require.Equal(t, []string{"ids=sbx&timeout_ms=10000&wait=running"}, queries)
	})
}

func TestResume_aMacOSTargetAConfirmingReadShowsIsFollowedByTheReadAfterTheTarget(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: macOS sandboxes being resumed; the stream reports each
				// failed@1, and the confirming read shows running: one batch for
				// two sandboxes (sparse items, with neither the boot mode nor the
				// reservation), a plain read for one.
				var plain, batches atomic.Int32
				base := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						writeJSON(t, w, map[string]string{})
						return
					}
					if r.URL.Path == "/sandboxes/batch-wait" {
						batches.Add(1)
						ids := strings.Split(r.URL.Query().Get("ids"), ",")
						items := make([]map[string]any, 0, len(ids))
						for _, id := range ids {
							item := sandboxFixture(id)
							item["class"], item["status"], item["error"] = "macos", "running", nil
							delete(item, "mac_boot_mode")
							delete(item, "reservation_id")
							items = append(items, item)
						}
						writeJSON(t, w, map[string]any{"sandboxes": items})
						return
					}
					plain.Add(1)
					item := sandboxFixture(strings.TrimPrefix(r.URL.Path, "/sandboxes/"))
					item["class"], item["status"] = "macos", "running"
					item["mac_boot_mode"], item["reservation_id"] = "warm", "new-reservation"
					writeJSON(t, w, item)
				})
				source := &idSource{}
				base.client.stateSource = source
				results := make(chan error, count)
				handles := make([]*Sandbox, 0, count)
				for _, id := range []string{"a-region-a", "b-region-a"}[:count] {
					sandbox, err := base.client.lifecycleSandbox(id)
					require.NoError(t, err)
					sandbox.info.Class, sandbox.info.MacBootMode = SandboxClassMacOS, MacBootMode("cold")
					sandbox.info.ReservationID = "old-reservation"
					handles = append(handles, sandbox)
					go func() { results <- sandbox.Resume(t.Context(), &LifecycleWaitOptions{Timeout: time.Minute}) }()
				}
				synctest.Wait()
				// When
				for _, sandbox := range handles {
					source.send(sandbox.id, stateObservation{State: SandboxStateError, RawState: "failed", Version: 1})
				}
				for range handles {
					require.NoError(t, <-results)
				}
				// Then: each Resume the batch item decided makes its read after
				// the target; a plain confirming read already carried both.
				if count == 2 {
					require.Equal(t, int32(1), batches.Load())
					require.Equal(t, int32(2), plain.Load())
				} else {
					require.Zero(t, batches.Load())
					require.Equal(t, int32(1), plain.Load())
				}
				for _, sandbox := range handles {
					require.Equal(t, MacBootMode("warm"), sandbox.Info().MacBootMode)
					require.Equal(t, "new-reservation", sandbox.Info().ReservationID)
				}
			})
		})
	}
}

func TestResume_aStoredConfirmingReadShowingTheTargetIsFollowedByTheReadAfterTheTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a macOS Resume step whose report another wait's confirming
		// read, stored, showed running (a batch item: no boot mode).
		plain := 0
		o, _ := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
			plain++
			item := sandboxFixture("sbx")
			item["class"], item["status"] = "macos", "running"
			item["mac_boot_mode"], item["reservation_id"] = "warm", "new-reservation"
			writeJSON(t, w, item)
		})
		o.w.readAfterMacOSTarget = true
		o.w.sandbox.info.Class, o.w.sandbox.info.MacBootMode = SandboxClassMacOS, MacBootMode("cold")
		r := &confirmReport{
			key: o.reportKey, version: 1, reads: 1, has: true,
			fresh: stateObservation{State: SandboxStateStarted, RawState: "running"}, lastAt: time.Now(),
		}
		book := o.w.sandbox.client.confirmations()
		// When: the wait takes the stored read.
		decided, err := o.takeShared(t.Context(), book, r, sharedRead{fresh: r.fresh, at: r.lastAt}, false)
		// Then: one read after the target fills the boot mode in.
		require.True(t, decided)
		require.NoError(t, err)
		require.Equal(t, 1, plain)
		require.Equal(t, MacBootMode("warm"), o.w.sandbox.Info().MacBootMode)
	})
}

func TestWait_aConfirmingReadCutShortTakesTheFramesDeliveredBeforeReadingAgain(t *testing.T) {
	for _, path := range []string{"target", "newer state", "shared report dropped", "nothing new"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: this wait's confirming read ended cut short at a bound
				// another member set (no read was had for it), after frames were
				// delivered, or another spelling's state dropped the report.
				o, source := deliveredObserver(t, func(http.ResponseWriter, *http.Request) {})
				finished := make(chan struct{})
				close(finished)
				fetch := &confirmFetch{done: finished, cut: true}
				report := &confirmReport{key: o.reportKey, version: 1, reads: 1, fetch: fetch}
				book := o.w.sandbox.client.confirmations()
				book.ids[sandboxIdentity("sbx")].report = report
				switch path {
				case "target":
					source.push(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
				case "newer state":
					source.push(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
				case "shared report dropped":
					o.dropShared(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
				}
				synctest.Wait()
				// When
				decided, again, err := o.await(t.Context(), book, report, fetch)
				// Then: the report is read again only when nothing superseded it.
				require.NoError(t, err)
				require.Equal(t, path == "target", decided)
				require.Equal(t, path == "nothing new", again)
				if path == "target" {
					require.Equal(t, SandboxStateStarted, o.w.sandbox.State())
				}
			})
		})
	}
}

func TestWait_aLateJoinerOfACutConfirmingReadTakesTheTargetDeliveredMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a 50 ms Wait sent the confirming read of failed@1; a 1 min
		// Wait joined it after it went out; the short one is then cancelled.
		started := make(chan struct{})
		reads := 0
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			reads++
			if reads == 1 {
				close(started)
				<-r.Context().Done()
				return
			}
			time.Sleep(30 * time.Second)
			item := sandboxFixture("sbx")
			item["status"] = "failed"
			writeJSON(t, w, item)
		})
		source := &broadcastSource{}
		sandbox.client.stateSource = source
		short, cancelShort := context.WithCancel(t.Context())
		defer cancelShort()
		first, later := make(chan error, 1), make(chan error, 1)
		began := time.Now()
		go func() { first <- sandbox.Wait(short, &WaitOptions{Timeout: 50 * time.Millisecond}) }()
		synctest.Wait()
		report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
		source.send(report)
		<-started
		go func() { later <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute}) }()
		synctest.Wait()
		source.send(report)
		synctest.Wait()
		cancelShort()
		require.ErrorIs(t, <-first, context.Canceled)
		// When: a newer target is delivered before the request's bound cuts it.
		source.send(stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2})
		source.send(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 9})
		// Then: the longer Wait takes the target as it arrives, before the cut
		// read ends, with no second confirming read.
		require.NoError(t, <-later)
		require.Equal(t, 1, reads)
		require.Less(t, time.Since(began), 50*time.Millisecond)
	})
}

func TestWait_aReadingChangeJudgesADeliveredTargetBeforeAnyBatchedRead(t *testing.T) {
	// Run many times: the step's select picks the frame arm or the mode-change
	// arm at random when both are ready, and either must decide with no read.
	for range 100 {
		synctest.Test(t, func(t *testing.T) {
			// Given: running@9 delivered to the watch, and the socket's change
			// to batched reads ready with it.
			reads := 0
			o, source := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
				reads++
				item := sandboxFixture("sbx")
				item["status"] = "booting"
				writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
			})
			o.report, o.reportKey = stateObservation{}, ""
			source.push(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 9})
			synctest.Wait()
			ready := make(chan struct{})
			close(ready)
			o.changes = ready
			o.watch.activity.Reading = func() (bool, <-chan struct{}) { return true, nil }
			// When
			done, err := o.step(t.Context())
			require.NoError(t, err)
			if !done {
				synctest.Wait()
				done, err = o.step(t.Context())
			}
			// Then: the delivered target decides, and no batched read went out.
			require.True(t, done)
			require.NoError(t, err)
			synctest.Wait()
			require.Zero(t, reads)
		})
	}
}

func TestWait_theInitialReadingModeJudgesADeliveredTargetBeforeAnyBatchedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: frames reached the watch before observe began, and the
		// socket reads in batches by then.
		reads := 0
		o, source := deliveredObserver(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			item := sandboxFixture("sbx")
			item["status"] = "booting"
			writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
		})
		progress := stateObservation{State: SandboxStateStarting, RawState: "booting", Version: 2}
		source.push(progress, stateObservation{State: SandboxStateStarted, RawState: "running", Version: 9})
		synctest.Wait()
		o.watch.activity.Reading = func() (bool, <-chan struct{}) { return true, nil }
		// When
		err := o.w.observe(t.Context(), o.watch, &waitReadRetry{})
		// Then: the delivered target decides with no batched read.
		require.NoError(t, err)
		synctest.Wait()
		require.Zero(t, reads)
	})
}

func TestWait_aRepeatedReportANewerStateDroppedMeanwhileIsNotReadAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: wait A's read refuted failed@1. A takes a held repeat of it
		// (confirmTerminal has checked it is not older than anything applied
		// yet), and before A takes the book's lock, wait B applies running@2,
		// which drops the shared report. This is the interleaving that sent a
		// second read in TestWait_whenTwoWaitsSeeOneRefutedReport_theyAgree.
		var reads atomic.Int32
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, detail)
		})
		newObserver := func() *waitObserver {
			w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			w.deadline = time.Now().Add(time.Minute)
			report := stateObservation{State: SandboxStateError, RawState: "failed", Version: 1}
			return &waitObserver{w: w, retry: &waitReadRetry{}, report: report, reportKey: reportKey(report)}
		}
		book := sandbox.client.confirmations()
		book.acquire("sbx")
		defer book.release("sbx")
		book.acquire("sbx")
		defer book.release("sbx")
		refuted := &confirmReport{key: "failed@1", version: 1, has: true, refuted: true, reads: 1}
		book.mu.Lock()
		book.ids[sandboxIdentity("sbx")].report = refuted
		book.mu.Unlock()
		first, second := newObserver(), newObserver()
		first.judged, first.judgedReads = refuted, 1
		second.dropShared(stateObservation{State: SandboxStateStarted, RawState: "running", Version: 2})
		// When: A goes on with the repeat.
		decided, err := first.confirmRead(t.Context(), false)
		synctest.Wait()
		// Then: the report no longer stands; nothing is read.
		require.NoError(t, err)
		require.False(t, decided)
		require.Zero(t, reads.Load())
	})
}
