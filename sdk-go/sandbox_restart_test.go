// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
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
	// answers are the frames each re-subscribe gets, in order: the first of
	// each answers the subscribe (a snapshot), the rest follow it.
	answers      [][]stateObservation
	resubscribes int
}

func (s *heldStateSource) watch(context.Context, string, string) (<-chan stateObservation, func(), events.WatchLiveness) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var frames []stateObservation
	if len(s.watches) > 0 {
		frames, s.watches = s.watches[0], s.watches[1:]
	}
	channel := make(chan stateObservation, 16)
	for _, frame := range frames {
		channel <- frame
	}
	return channel, func() {}, events.WatchLiveness{
		Jitter: func(d time.Duration) time.Duration { return d },
		Resubscribe: func(time.Duration) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.resubscribes++
			if len(s.answers) == 0 {
				return
			}
			var answer []stateObservation
			answer, s.answers = s.answers[0], s.answers[1:]
			for index, frame := range answer {
				if index == 0 {
					frame.Answered = time.Now()
				}
				channel <- frame
			}
		},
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

func TestRestart_whenTheSourceHoldsStartedAndASnapshotContradictsIt_waits(t *testing.T) {
	// Given: phase 1 sees stopped; the next phases get the started the source
	// held from before the restart, which a fresh subscribe contradicts.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "500"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	held := stateObservation{State: SandboxStateStarted, RawState: "running", Held: true}
	source := &heldStateSource{
		watches: [][]stateObservation{{{State: SandboxStateStopped, RawState: "stopped"}}, {held}, {held}},
		answers: [][]stateObservation{
			{{State: SandboxStateStopped, RawState: "stopped"}, {State: SandboxStateStarting, RawState: "booting"}},
			{{State: SandboxStateStarted, RawState: "running"}},
		},
	}
	sandbox.client.stateSource = source
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then: it returned only once a snapshot showed the sandbox running
	// again, and nothing read the sandbox.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	require.Equal(t, 2, source.resubscribes)
	require.Empty(t, seen)
}

// heldStoppedAtTheLastPhase is a source that reports stopped to phase 1,
// starting to phase 2 and, to phase 3, the stopped it held from the stop,
// which a re-subscribe answers with answer.
func heldStoppedAtTheLastPhase(after ...stateObservation) *heldStateSource {
	stopped := stateObservation{State: SandboxStateStopped, RawState: "stopped"}
	held := stateObservation{State: SandboxStateStopped, RawState: "stopped", Held: true}
	return &heldStateSource{
		watches: [][]stateObservation{{stopped}, {{State: SandboxStateStarting, RawState: "booting"}}, append([]stateObservation{held}, after...)},
	}
}

func TestRestart_whenAHeldStopped(t *testing.T) {
	for name, test := range map[string]struct {
		read  string
		after []stateObservation
		check func(t *testing.T, sandbox *Sandbox, err error)
	}{
		"is confirmed, raises it": {
			read: "stopped",
			check: func(t *testing.T, _ *Sandbox, err error) {
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
				require.Equal(t, SandboxStateStopped, terminal.State)
			},
		},
		"is contradicted, waits on": {
			read:  "booting",
			after: []stateObservation{{State: SandboxStateStarted, RawState: "running"}},
			check: func(t *testing.T, sandbox *Sandbox, err error) {
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
			},
		},
		"is no longer found, raises not found": {
			read: "404",
			check: func(t *testing.T, _ *Sandbox, err error) {
				require.ErrorIs(t, err, ErrNotFound)
				var terminal *SandboxTerminalStateError
				require.NotErrorAs(t, err, &terminal)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
				"GET /sandboxes/sbx":          restartReads(t, &seen, test.read),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			source := heldStoppedAtTheLastPhase(test.after...)
			sandbox.client.stateSource = source
			// When
			err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
			// Then: one plain read of the sandbox decides, with no re-subscribe.
			test.check(t, sandbox, err)
			require.Equal(t, []string{test.read}, seen)
			require.Zero(t, source.resubscribes)
		})
	}
}

func TestRestart_whenAHeldTargetIsNeverConfirmed_timesOut(t *testing.T) {
	// Given: the held started's re-subscribe is never answered, and the final
	// check's one read (the socket stays silent) shows the sandbox stopped.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "stopped"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	held := stateObservation{State: SandboxStateStarted, RawState: "running", Held: true}
	sandbox.client.stateSource = &heldStateSource{watches: [][]stateObservation{
		{{State: SandboxStateStopped, RawState: "stopped"}}, {held},
	}}
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
	// Then: the held state never decides; the budget runs out.
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.Equal(t, SandboxStateStopped, sandbox.State())
	require.Equal(t, []string{"stopped"}, seen)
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
	// another watch keeps the subscription, and the stream sends no event: it
	// answers each subscribe with a snapshot of the current status. The first
	// snapshot after the restart shows stopped, and the start follows it.
	finished := make(chan struct{})
	var mu sync.Mutex
	current, reads := "running", 0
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
			version := 0
			ctx := r.Context()
			send := func(ctx context.Context, kind, status string) error {
				version++
				frame := fmt.Sprintf(`{"type":%q,"id":"sbx-region-a","status":%q,"version":%d,"error":null}`, kind, status, version)
				return conn.Write(ctx, websocket.MessageText, []byte(frame))
			}
			for {
				_, data, readErr := conn.Read(r.Context())
				if readErr != nil {
					return
				}
				var frame struct {
					Type string            `json:"type"`
					IDs  []json.RawMessage `json:"ids"`
				}
				if json.Unmarshal(data, &frame) != nil || frame.Type != "subscribe" {
					continue
				}
				for range frame.IDs {
					mu.Lock()
					status := current
					if status == "stopped" {
						current = "running"
					}
					mu.Unlock()
					if err = send(ctx, "snapshot", status); err != nil {
						return
					}
					if status == "stopped" {
						if err = send(ctx, "event", "booting"); err != nil {
							return
						}
						if err = send(ctx, "event", "running"); err != nil {
							return
						}
					}
				}
			}
		},
		"POST /sandboxes/sbx-region-a/restart": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			current = "stopped"
			mu.Unlock()
			writeJSON(t, w, map[string]string{"id": "sbx-region-a", "status": "stopping"})
		},
		"GET /sandboxes/sbx-region-a": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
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
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 4 * time.Second})
	// Then: the held running does not end the restart; the final check's
	// snapshot (stopped) ends the first step, the held running of the next
	// steps is confirmed by re-subscribing, and nothing reads the sandbox.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	mu.Lock()
	defer mu.Unlock()
	require.Zero(t, reads)
}

// gatedStateSource holds back one sandbox's watch frames until gate closes,
// as a wait busy elsewhere would: the hub keeps what it has not taken.
type gatedStateSource struct {
	inner sandboxStateSource
	id    string
	gate  <-chan struct{}
}

func (s gatedStateSource) watch(
	ctx context.Context, id, region string,
) (<-chan stateObservation, func(), events.WatchLiveness) {
	updates, release, activity := s.inner.watch(ctx, id, region)
	if id != s.id || updates == nil {
		return updates, release, activity
	}
	out := make(chan stateObservation)
	stop := make(chan struct{})
	var once sync.Once
	// The wait reads this channel, not the hub's: its Delivered counts what
	// this source handed over (the hub's own count includes updates it still
	// holds back).
	var delivered atomic.Uint64
	activity.Delivered = delivered.Load
	go func() {
		defer close(out)
		select {
		case <-s.gate:
		case <-stop:
			return
		}
		for update := range updates {
			select {
			case out <- update:
				delivered.Add(1)
			case <-stop:
				return
			}
		}
	}()
	return out, func() {
		once.Do(func() { close(stop) })
		release()
	}, activity
}

func TestRestart_onTheRealHub_completesWhenItsStepTakesTheStopAfterTheStartArrived(t *testing.T) {
	// Given: the real events hub holds the running from before the restart;
	// after the restart, the final check's snapshot (stopped) and the start's
	// events (booting, running) arrive back to back while the first step
	// takes nothing (it is busy). A marker sandbox's frame, sent after them on
	// the same stream, shows they have all reached the step's watch.
	finished := make(chan struct{})
	var mu sync.Mutex
	current, reads := "running", 0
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
			version := 0
			ctx := r.Context()
			send := func(kind, id, status string) error {
				version++
				frame := fmt.Sprintf(`{"type":%q,"id":%q,"status":%q,"version":%d,"error":null}`, kind, id, status, version)
				return conn.Write(ctx, websocket.MessageText, []byte(frame))
			}
			for {
				_, data, readErr := conn.Read(ctx)
				if readErr != nil {
					return
				}
				var frame struct {
					Type string `json:"type"`
					IDs  []struct {
						ID string `json:"id"`
					} `json:"ids"`
				}
				if json.Unmarshal(data, &frame) != nil || frame.Type != "subscribe" {
					continue
				}
				for _, entry := range frame.IDs {
					if entry.ID != "sbx-region-a" {
						if err = send("snapshot", entry.ID, "running"); err != nil {
							return
						}
						continue
					}
					mu.Lock()
					status := current
					if status == "stopped" {
						current = "running"
					}
					mu.Unlock()
					if err = send("snapshot", entry.ID, status); err != nil {
						return
					}
					if status == "stopped" {
						for _, next := range [][2]string{
							{"sbx-region-a", "booting"}, {"sbx-region-a", "running"}, {"mk-region-a", "stopped"},
						} {
							if err = send("event", next[0], next[1]); err != nil {
								return
							}
						}
					}
				}
			}
		},
		"POST /sandboxes/sbx-region-a/restart": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			current = "stopped"
			mu.Unlock()
			writeJSON(t, w, map[string]string{"id": "sbx-region-a", "status": "stopping"})
		},
		"GET /sandboxes/sbx-region-a": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			reads++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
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
	marker, releaseMarker, _ := client.stateSource.watch(t.Context(), "mk-region-a", "")
	defer releaseMarker()
	gate := make(chan struct{})
	go func() {
		for update := range marker {
			if update.State == SandboxStateStopped {
				close(gate)
				return
			}
		}
	}()
	client.stateSource = gatedStateSource{inner: client.stateSource, id: "sbx-region-a", gate: gate}
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 4 * time.Second})
	// Then: the step still takes the stopped (the answer to its final check),
	// then the start's events: the restart completes with no read.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	mu.Lock()
	defer mu.Unlock()
	require.Zero(t, reads)
}

func TestRestart_whenALiveTerminalEventIsConfirmed_returnsItsState(t *testing.T) {
	// Given: events received during each step (none held): stopping, booting,
	// then stopped once the start began, which one read confirms.
	var seen []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":          restartReads(t, &seen, "stopped"),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	source := &heldStateSource{
		watches: [][]stateObservation{
			{{State: SandboxStateStopping, RawState: "stopping"}},
			{{State: SandboxStateStarting, RawState: "booting"}},
			{{State: SandboxStateStopped, RawState: "stopped"}},
		},
		answers: [][]stateObservation{{{State: SandboxStateStopped, RawState: "stopped"}}},
	}
	sandbox.client.stateSource = source
	// When
	err = sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then
	var terminal *SandboxTerminalStateError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, SandboxStateStopped, terminal.State)
	require.Zero(t, source.resubscribes)
	require.Equal(t, []string{"stopped"}, seen)
}
