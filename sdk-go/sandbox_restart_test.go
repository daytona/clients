// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/events"
)

// restartServer answers POST /restart and then each read with the next of
// statuses, repeating the last one.
func restartServer(t *testing.T, statuses ...string) *fakeServer {
	t.Helper()
	var mu sync.Mutex
	reads := 0
	return newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			status := statuses[min(reads, len(statuses)-1)]
			reads++
			mu.Unlock()
			detail := sandboxFixture("sbx")
			detail["status"] = status
			writeJSON(t, w, detail)
		},
	})
}

func TestRestart_whenTheFirstReadStillShowsRunning_waitsForTheRestart(t *testing.T) {
	// Given: the first read shows the state before the restart.
	fake := restartServer(t, "running", "stopping", "stopped", "booting", "running")
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	requests := fake.requests()
	require.Len(t, requests, 6)
	require.Equal(t, "/sandboxes/sbx/restart", requests[0].Path)
	// Until the start has begun the reads hold nothing: a long poll for
	// running could be answered by the running the restart begins in.
	for _, request := range requests[1:5] {
		require.Empty(t, request.Query.Get("wait"))
	}
	require.Equal(t, "running", requests[5].Query.Get("wait"))
}

func TestRestart_whenTheStartIsSeenWithoutTheStop_completes(t *testing.T) {
	fake := restartServer(t, "assigned", "running")
	client := newTestClient(t, fake.Server)
	require.NoError(t, client.Restart(t.Context(), "sbx", nil))
	require.Len(t, fake.requests(), 3)
}

func TestRestart_whenTheStartEndsStopped_returnsTerminalState(t *testing.T) {
	fake := restartServer(t, "stopping", "booting", "stopped")
	client := newTestClient(t, fake.Server)
	err := client.Restart(t.Context(), "sbx", nil)
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, SandboxStateStopped, terminal.State)
}

func TestRestart_whenTheSandboxNeverLeavesRunning_timesOut(t *testing.T) {
	fake := restartServer(t, "running")
	client := newTestClient(t, fake.Server)
	err := client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: 500 * time.Millisecond})
	require.ErrorIs(t, err, ErrRequestTimeout)
}

func TestRestart_whenNoWait_sendsOnlyTheRequest(t *testing.T) {
	fake := restartServer(t, "stopping")
	client := newTestClient(t, fake.Server)
	require.NoError(t, client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: NoWait}))
	require.Len(t, fake.requests(), 1)
}

func TestRestart_whenRefused_returnsTypedError(t *testing.T) {
	for _, test := range []struct {
		status   int
		code     string
		sentinel error
	}{
		{409, "NOT_SUPPORTED_FOR_CLASS", ErrNotSupportedForClass},
		{409, "CONFLICT", ErrConflict},
		{402, "ORG_SUSPENDED", ErrOrgSuspended},
		{402, "PROJECT_BUDGET_EXCEEDED", ErrProjectBudgetExceeded},
	} {
		t.Run(test.code, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/restart": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(test.status)
					_, err := w.Write([]byte(`{"code":"` + test.code + `","message":"refused","source":"DAYTONA_API"}`))
					assert.NoError(t, err)
				},
			})
			client := newTestClient(t, fake.Server)
			err := client.Restart(t.Context(), "sbx", nil)
			require.ErrorIs(t, err, test.sentinel)
			var sdkError *Error
			require.ErrorAs(t, err, &sdkError)
			require.Equal(t, test.code, sdkError.Code)
			require.Len(t, fake.requests(), 1)
		})
	}
}

func TestRestart_whenInvalid_rejectsBeforeRequests(t *testing.T) {
	fake := newFakeServer(t, nil)
	client := newTestClient(t, fake.Server)
	require.ErrorIs(t, client.Restart(t.Context(), "..", nil), ErrBadRequest)
	require.ErrorIs(t, client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: -2 * time.Hour}), ErrBadRequest)
	require.Empty(t, fake.requests())
}

// heldStateSource is an events source that, like the hub replaying the state
// it holds, sends each watch the next of its frame lists.
type heldStateSource struct {
	mu      sync.Mutex
	watches [][]stateObservation
}

func (s *heldStateSource) watch(context.Context, string, string) (<-chan stateObservation, func(), events.WatchLiveness) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var frames []stateObservation
	if len(s.watches) > 0 {
		frames, s.watches = s.watches[0], s.watches[1:]
	}
	channel := make(chan stateObservation, len(frames))
	for _, frame := range frames {
		channel <- frame
	}
	return channel, func() {}, events.WatchLiveness{
		RegisteredAt: time.Now(), Jitter: func(d time.Duration) time.Duration { return d },
		Frame: func() events.FrameStamp { return events.FrameStamp{} },
	}
}

var failedReads = map[string]struct {
	status int
	code   string
}{
	"503": {http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"},
	"403": {http.StatusForbidden, "FORBIDDEN"},
	"404": {http.StatusNotFound, "NOT_FOUND"},
}

// restartReads answers each GET with the next status ("503", "403" and "404"
// fail it; the last one repeats) and records what it answered.
func restartReads(t *testing.T, seen *[]string, statuses ...string) http.HandlerFunc {
	t.Helper()
	var mu sync.Mutex
	return func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		status := statuses[min(len(*seen), len(statuses)-1)]
		*seen = append(*seen, status)
		mu.Unlock()
		if failure, ok := failedReads[status]; ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(failure.status)
			_, err := w.Write([]byte(`{"code":"` + failure.code + `","message":"refused","source":"DAYTONA_API"}`))
			assert.NoError(t, err)
			return
		}
		detail := sandboxFixture("sbx")
		detail["status"] = status
		writeJSON(t, w, detail)
	}
}

func TestRestart_whenTheSourceHoldsStartedAndItsReadFails_waitsForARead(t *testing.T) {
	// Given: phase 1 sees stopped; the next phases get the started the source
	// held from before the restart, and the read that would confirm it fails.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "503", "stopped", "booting", "running"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	held := stateObservation{State: SandboxStateStarted, RawState: "running", Held: true}
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
		{{State: SandboxStateStopped, RawState: "stopped"}}, {held}, {held},
	}}
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then: it returned only once a read showed the sandbox running again.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	// Phase 1's stopped event needs no read; the held started's confirming
	// read fails, and the long polls decide.
	require.Equal(t, []string{"503", "stopped", "booting", "running"}, seen)
}

func TestRestart_whenTheSourceHoldsStartedAndAReadContradictsIt_waits(t *testing.T) {
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "stopped", "booting", "running"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	held := stateObservation{State: SandboxStateStarted, RawState: "running", Held: true}
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
		{{State: SandboxStateStopped, RawState: "stopped"}}, {held}, {held},
	}}
	require.NoError(t, sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second}))
	require.Equal(t, SandboxStateStarted, sandbox.State())
	// The held started's confirming read shows stopped; the long polls decide.
	require.Equal(t, []string{"stopped", "booting", "running"}, seen)
}

// heldStoppedAtTheLastPhase is a source that reports stopped to phase 1,
// starting to phase 2 and, to phase 3, the stopped it held from the stop.
func heldStoppedAtTheLastPhase() *heldStateSource {
	stopped := stateObservation{State: SandboxStateStopped, RawState: "stopped"}
	held := stateObservation{State: SandboxStateStopped, RawState: "stopped", Held: true}
	return &heldStateSource{watches: [][]stateObservation{
		{stopped}, {{State: SandboxStateStarting, RawState: "booting"}}, {held},
	}}
}

func TestRestart_whenAHeldStoppedsReadIsRefused_returnsTheRefusal(t *testing.T) {
	for _, test := range []struct {
		refused  string
		sentinel error
	}{{"403", ErrForbidden}, {"404", ErrNotFound}} {
		t.Run(test.refused, func(t *testing.T) {
			var seen []string
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
				"GET /sandboxes/sbx":          restartReads(t, &seen, test.refused, "running"),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.client.stateSource = heldStoppedAtTheLastPhase()
			// When
			err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
			// Then: the refusal is the outcome, never the held stopped.
			require.ErrorIs(t, err, test.sentinel)
			var terminal *SandboxTerminalStateError
			require.NotErrorAs(t, err, &terminal)
			require.Equal(t, []string{test.refused}, seen)
		})
	}
}

func TestRestart_whenAHeldStoppedsReadFailsTransiently_readsOn(t *testing.T) {
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "503", "running"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.client.stateSource = heldStoppedAtTheLastPhase()
	require.NoError(t, sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second}))
	require.Equal(t, SandboxStateStarted, sandbox.State())
	require.Equal(t, []string{"503", "running"}, seen)
}

func TestRestart_whenAnUnconfirmedTargetsReadFailed_timesOutWithThatCause(t *testing.T) {
	// Given: the held started's confirming read fails; later reads show the
	// sandbox stopped until the budget runs out.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "503", "stopped"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	held := stateObservation{State: SandboxStateStarted, RawState: "running", Held: true}
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
		{{State: SandboxStateStopped, RawState: "stopped"}}, {held},
	}}
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
	// Then
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.ErrorIs(t, err, ErrServiceUnavailable)
}

func TestRestart_whenTheRequestIsSlow_countsTheBudgetFromAcceptance(t *testing.T) {
	// Given: the restart is accepted after longer than the wait budget.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(600 * time.Millisecond)
			writeJSON(t, w, map[string]string{"id": "sbx", "status": "stopping"})
		},
		"GET /sandboxes/sbx": restartReads(t, &seen, "stopping", "booting", "running"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 500 * time.Millisecond})
	// Then: as for the other lifecycle verbs, the whole budget is the wait's.
	require.NoError(t, err)
	require.Equal(t, []string{"stopping", "booting", "running"}, seen)
}

func TestConfirmEvent_whenTheCallersDeadlineHasPassed_reportsItUnderConfirmTarget(t *testing.T) {
	for _, test := range []struct {
		name            string
		contextDeadline bool
		want, notWant   error
	}{
		{"caller deadline", true, context.DeadlineExceeded, nil},
		{"own budget", false, ErrRequestTimeout, context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given a restart phase whose deadline passed as an event arrived
			sandbox := virtualWaitSandbox(t, func(http.ResponseWriter, *http.Request) {})
			w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
			require.NoError(t, err)
			w.confirmHeld = true
			w.deadline, w.contextDeadline = time.Now().Add(-time.Millisecond), test.contextDeadline
			// When the event is confirmed
			decided, err := w.confirmEvent(t.Context(),
				stateObservation{State: SandboxStateStarted, RawState: "running", Held: true}, &waitReadRetry{})
			// Then the deadline that binds is the one reported
			require.True(t, decided)
			require.ErrorIs(t, err, test.want)
			if test.notWant != nil {
				require.NotErrorIs(t, err, test.notWant)
			} else {
				// The caller's deadline (a client timeout), not the SDK's wait timeout.
				require.ErrorIs(t, err, ErrClientTimeout)
				require.False(t, waitSDKTimeout(err))
			}
		})
	}
}

func TestRestart_whenEventsReportEachStep_readsNothing(t *testing.T) {
	// Given: frames received during each step (none held from before it).
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "running"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
		{{State: SandboxStateStopping, RawState: "stopping"}},
		{{State: SandboxStateStarting, RawState: "booting"}},
		{{State: SandboxStateStarted, RawState: "running"}},
	}}
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then: as for the other lifecycle waits, an event ends each step with no read.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	require.Empty(t, seen)
}

func TestRestart_onTheRealHub_confirmsTheStartedItHeldFromBeforeTheRestart(t *testing.T) {
	// Given: the real events hub holds the running from before the restart,
	// another watch keeps the subscription, and the stream answers every
	// resubscribe with that running (a lagging stream). A read decides the
	// first step (stopped).
	finished := make(chan struct{})
	var mu sync.Mutex
	var seen []string
	snapshot := []byte(`{"type":"snapshot","id":"sbx-region-a","status":"running","version":1,"error":null}`)
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /events/region-a/ticket": jsonHandler(t, map[string]string{"ticket": "test-ticket"}),
		"GET /events/region-a": func(w http.ResponseWriter, r *http.Request) {
			defer close(finished)
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"daytona.events.v1"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer closeEventsTestSocket(t, conn)
			for {
				if _, _, readErr := conn.Read(r.Context()); readErr != nil {
					return
				}
				if err = conn.Write(r.Context(), websocket.MessageText, snapshot); err != nil {
					return
				}
			}
		},
		"POST /sandboxes/sbx-region-a/restart": jsonHandler(t, map[string]string{"id": "sbx-region-a", "status": "stopping"}),
		"GET /sandboxes/sbx-region-a": func(w http.ResponseWriter, _ *http.Request) {
			statuses := []string{"stopped", "stopped", "booting", "running"}
			mu.Lock()
			status := statuses[min(len(seen), len(statuses)-1)]
			seen = append(seen, status)
			mu.Unlock()
			detail := sandboxFixture("sbx-region-a")
			detail["status"] = status
			writeJSON(t, w, detail)
		},
	})
	client := newEventsTestClient(t, fake.Server)
	t.Cleanup(func() {
		require.NoError(t, client.Close())
		<-finished
	})
	warm, release, _ := client.stateSource.watch(t.Context(), "sbx-region-a", "")
	require.Equal(t, SandboxStateStarted, eventsReceive(t, warm).State)
	defer release()
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	// When: a short budget, so the hub's early probe (a read) soon decides
	// the first step.
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 6 * time.Second})
	// Then: the held running is confirmed by a read (stopped), and the long
	// polls decide; the restart does not return on it.
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"stopped", "stopped", "booting", "running"}, seen)
}

func TestRestart_whenALiveTerminalEventsReadFails_returnsTheEventsState(t *testing.T) {
	// Given: events received during each step (none held): stopping, booting,
	// then stopped once the start began; the read confirming stopped fails.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "503", "running"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
		{{State: SandboxStateStopping, RawState: "stopping"}},
		{{State: SandboxStateStarting, RawState: "booting"}},
		{{State: SandboxStateStopped, RawState: "stopped"}},
	}}
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then: as for any wait, a live terminal event whose confirming read
	// fails is the outcome; the wait does not poll on.
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, SandboxStateStopped, terminal.State)
	require.Equal(t, []string{"503"}, seen)
}
