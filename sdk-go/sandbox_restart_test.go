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
	latest       chan stateObservation
}

// deliver sends frames on the latest watch.
func (s *heldStateSource) deliver(frames ...stateObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, frame := range frames {
		s.latest <- frame
	}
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
	s.latest = channel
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
// starting to phase 2 and, to phase 3, the stopped it held from the stop.
func heldStoppedAtTheLastPhase() *heldStateSource {
	stopped := stateObservation{State: SandboxStateStopped, RawState: "stopped"}
	held := stateObservation{State: SandboxStateStopped, RawState: "stopped", Held: true}
	return &heldStateSource{
		watches: [][]stateObservation{{stopped}, {{State: SandboxStateStarting, RawState: "booting"}}, {held}},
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
			source := heldStoppedAtTheLastPhase()
			read := restartReads(t, &seen, test.read)
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
				"GET /sandboxes/sbx": func(w http.ResponseWriter, r *http.Request) {
					read(w, r)
					// The socket reports what follows once the read is out.
					source.deliver(test.after...)
				},
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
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

// A GPU sandbox that runs in a virtual machine reboots in place: the API
// answers the restart with running once the old guest went down, the sandbox
// stays running throughout, and the wait ends once its toolbox answers again.

func proxyErrorBody(code string) map[string]any {
	return map[string]any{"code": code, "source": "DAYTONA_PROXY", "message": "proxy says no"}
}

// statusStartFailed stands for a 409 SANDBOX_START_FAILED in inPlaceServer's
// list: the toolbox proxy's answer after a reboot that failed.
const statusStartFailed = -409

// inPlaceServer answers the restart with running and each GET /version with
// the next of versions (a status code), repeating the last one.
func inPlaceServer(t *testing.T, routes map[string]http.HandlerFunc, versions ...int) *fakeServer {
	t.Helper()
	var probes atomic.Int32
	all := map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "running"}),
		"GET /version": func(w http.ResponseWriter, r *http.Request) {
			status := versions[min(int(probes.Add(1))-1, len(versions)-1)]
			switch status {
			case http.StatusOK:
				writeJSON(t, w, map[string]string{"version": "1.2.3"})
			case http.StatusConflict:
				errorHandler(t, status, proxyErrorBody("SANDBOX_NOT_RUNNING"))(w, r)
			case statusStartFailed:
				errorHandler(t, http.StatusConflict, proxyErrorBody("SANDBOX_START_FAILED"))(w, r)
			case http.StatusNotFound:
				errorHandler(t, status, proxyErrorBody("NOT_FOUND"))(w, r)
			default:
				errorHandler(t, status, proxyErrorBody("BAD_GATEWAY"))(w, r)
			}
		},
	}
	for route, handler := range routes {
		all[route] = handler
	}
	return newFakeServer(t, all)
}

func requestLines(fake *fakeServer) []string {
	requests := fake.requests()
	paths := make([]string, 0, len(requests))
	for _, request := range requests {
		paths = append(paths, request.Method+" "+request.Path)
	}
	return paths
}

func TestRestartInPlace_waitsUntilTheToolboxAnswers(t *testing.T) {
	// Given: the rebooting guest is unreachable twice, then answers.
	fake := inPlaceServer(t, nil, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusOK)
	sandbox := dockerVolumeSandbox(t, fake)
	// When
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then: the sandbox's state never changes, so nothing waits for one.
	require.NoError(t, err)
	require.Equal(t, []string{"POST /sandboxes/sbx/restart", "GET /version", "GET /version", "GET /version"}, requestLines(fake))
}

func TestRestartInPlace_whenTheToolboxStaysDown_honoursTheTimeout(t *testing.T) {
	fake := inPlaceServer(t, nil, http.StatusBadGateway)
	sandbox := dockerVolumeSandbox(t, fake)
	began := time.Now()
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
	elapsed := time.Since(began)
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.ErrorIs(t, err, ErrBadGateway)
	require.GreaterOrEqual(t, elapsed, 900*time.Millisecond)
	require.Less(t, elapsed, 2*time.Second)
	paths := requestLines(fake)
	require.Equal(t, "POST /sandboxes/sbx/restart", paths[0])
	for _, path := range paths[1:] {
		require.Equal(t, "GET /version", path)
	}
}

func TestRestartInPlace_whenAProbeStalls_cutsItAtTheDeadline(t *testing.T) {
	fake := inPlaceServer(t, map[string]http.HandlerFunc{
		"GET /version": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	})
	sandbox := dockerVolumeSandbox(t, fake)
	began := time.Now()
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 500 * time.Millisecond})
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.Less(t, time.Since(began), 2*time.Second)
	// The probe went out and stalled; the deadline cut it.
	require.Equal(t, []string{"POST /sandboxes/sbx/restart", "GET /version"}, requestLines(fake))
}

func TestRestartInPlace_whenTheContextDeadlineComesFirst_returnsIt(t *testing.T) {
	fake := inPlaceServer(t, nil, http.StatusBadGateway)
	sandbox := dockerVolumeSandbox(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := sandbox.Restart(ctx, &LifecycleWaitOptions{Timeout: WaitForever})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotContains(t, err.Error(), "failed to reach the requested state")
}

// A reboot that failed leaves the sandbox failed, and the toolbox proxy then
// answers SANDBOX_START_FAILED; SANDBOX_NOT_RUNNING is the answer for a
// sandbox that is not running.
func TestRestartInPlace_whenTheRebootFailed_returnsTheSandboxState(t *testing.T) {
	for name, refusal := range map[string]int{"SANDBOX_START_FAILED": statusStartFailed, "SANDBOX_NOT_RUNNING": http.StatusConflict} {
		t.Run(name, func(t *testing.T) {
			failed := sandboxFixture("sbx")
			failed["status"] = "failed"
			failed["error"] = "the guest did not boot"
			fake := inPlaceServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, failed)},
				http.StatusBadGateway, refusal)
			sandbox := dockerVolumeSandbox(t, fake)
			err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
			var terminal *SandboxTerminalStateError
			require.ErrorAs(t, err, &terminal)
			require.Equal(t, SandboxStateError, terminal.State)
			require.Equal(t, "failed", terminal.RawState)
			require.Equal(t, "restart", terminal.Operation)
			require.Equal(t, "the guest did not boot", terminal.Reason)
			require.Contains(t, err.Error(), "restart did not complete: sandbox sbx is error: the guest did not boot")
			require.Equal(t, []string{"POST /sandboxes/sbx/restart", "GET /version", "GET /version", "GET /sandboxes/sbx"}, requestLines(fake))
		})
	}
}

func TestRestartInPlace_whenTheAPIStillRunsIt_returnsTheToolboxError(t *testing.T) {
	for _, test := range []struct {
		refusal  int
		sentinel error
	}{{http.StatusConflict, ErrSandboxNotRunning}, {statusStartFailed, ErrSandboxStartFailed}} {
		t.Run(fmt.Sprint(test.sentinel), func(t *testing.T) {
			fake := inPlaceServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, sandboxFixture("sbx"))},
				test.refusal)
			sandbox := dockerVolumeSandbox(t, fake)
			err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
			require.ErrorIs(t, err, test.sentinel)
			require.Equal(t, []string{"POST /sandboxes/sbx/restart", "GET /version", "GET /sandboxes/sbx"}, requestLines(fake))
		})
	}
}

// staleInPlaceServer accepts a reboot at version 4 and reads the sandbox at
// version 2, from before it; its probes answer probes in turn.
func staleInPlaceServer(t *testing.T, probes ...int) *fakeServer {
	t.Helper()
	stale := sandboxFixture("sbx")
	stale["status"], stale["version"] = "booting", 2
	return inPlaceServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]any{"id": "sbx", "status": "running", "version": 4}),
		"GET /sandboxes/sbx":          jsonHandler(t, stale),
	}, probes...)
}

func TestRestartInPlace_whenTheReadPredatesTheFence_probesAgain(t *testing.T) {
	// Given a probe answered SANDBOX_NOT_RUNNING, a read from before the
	// reboot, and a toolbox that then answers.
	fake := staleInPlaceServer(t, http.StatusConflict, http.StatusOK)
	sandbox := dockerVolumeSandbox(t, fake)
	before := sandbox.State()
	// When
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	// Then the stale read decided nothing and was not taken: the toolbox
	// was probed again.
	require.NoError(t, err)
	require.Equal(t, before, sandbox.State())
	require.Equal(t, []string{"POST /sandboxes/sbx/restart", "GET /version", "GET /sandboxes/sbx", "GET /version"}, requestLines(fake))
}

func TestRestartInPlace_whenReadsKeepPredatingTheFence_timesOutWithTheProbeError(t *testing.T) {
	// Given probes answered SANDBOX_NOT_RUNNING and reads from before the
	// reboot.
	fake := staleInPlaceServer(t, http.StatusConflict)
	sandbox := dockerVolumeSandbox(t, fake)
	before := sandbox.State()
	// When
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: time.Second})
	// Then the budget runs out with the probe's answer as its cause.
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.ErrorIs(t, err, ErrSandboxNotRunning)
	var terminal *SandboxTerminalStateError
	require.NotErrorAs(t, err, &terminal)
	require.Equal(t, before, sandbox.State())
}

func TestRestartInPlace_whenTheToolboxRefuses_returnsAtOnce(t *testing.T) {
	fake := inPlaceServer(t, nil, http.StatusNotFound)
	sandbox := dockerVolumeSandbox(t, fake)
	err := sandbox.Restart(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second})
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, []string{"POST /sandboxes/sbx/restart", "GET /version"}, requestLines(fake))
}

func TestRestartInPlace_byID_readsTheToolboxURLFirst(t *testing.T) {
	var fake *fakeServer
	var probes atomic.Int32
	fake = newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/restart": jsonHandler(t, map[string]string{"id": "sbx", "status": "running"}),
		"GET /sandboxes/sbx": func(w http.ResponseWriter, _ *http.Request) {
			detail := sandboxFixture("sbx")
			detail["toolbox_proxy_url"] = fake.Server.URL + "/toolbox"
			writeJSON(t, w, detail)
		},
		"POST /sandboxes/sbx/access-token": jsonHandler(t, map[string]any{
			"access_token": "tok", "expires_at": "2099-01-01T00:00:00Z", "token_type": "Bearer", "operations": []string{"toolbox"},
		}),
		"GET /toolbox/sbx/version": func(w http.ResponseWriter, r *http.Request) {
			if probes.Add(1) == 1 {
				errorHandler(t, http.StatusBadGateway, proxyErrorBody("BAD_GATEWAY"))(w, r)
				return
			}
			writeJSON(t, w, map[string]string{"version": "1.2.3"})
		},
	})
	client := newTestClient(t, fake.Server)
	require.NoError(t, client.Restart(t.Context(), "sbx", &LifecycleWaitOptions{Timeout: 30 * time.Second}))
	require.Equal(t, []string{
		"POST /sandboxes/sbx/restart", "GET /sandboxes/sbx", "POST /sandboxes/sbx/access-token",
		"GET /toolbox/sbx/version", "GET /toolbox/sbx/version",
	}, requestLines(fake))
}

func TestRestart_whenTheAnswerHasNoStatus_returnsBadRequest(t *testing.T) {
	for name, body := range map[string]string{
		"missing": `{"id":"sbx"}`, "null": `{"id":"sbx","status":null}`, "number": `{"id":"sbx","status":3}`, "string": `"accepted"`,
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/sbx/restart": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, err := w.Write([]byte(body))
					assert.NoError(t, err)
				},
			})
			client := newTestClient(t, fake.Server)
			err := client.Restart(t.Context(), "sbx", nil)
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkError *Error
			require.ErrorAs(t, err, &sdkError)
			require.Equal(t, SourceSDK, sdkError.Source)
			require.Len(t, fake.requests(), 1)
		})
	}
}
