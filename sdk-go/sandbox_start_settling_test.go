// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// A macOS Start that finds the sandbox stopping or pausing first waits for
// that to settle. When another caller starts the sandbox meanwhile, that wait
// sees running (a frame, or a batched read's item, which carries no
// reservation) and Start ends there: one read follows it for the boot mode
// and the reservation, as after a start. A settled paused or stopped is read
// by nobody: the resume or start request goes out next. The Python twin is
// test_a_macos_start_that_settles_started_reads_after_the_target in
// tests/test_events_socket_only.py; TypeScript's is in
// tests/events-socket-only.test.ts.

// settlingMacOS serves a macOS sandbox whose single reads show status() and
// name the reservation "before" on the first read, "after" on later ones;
// batch-wait items carry its class and status, never its reservation.
type settlingMacOS struct {
	mu     sync.Mutex
	status string
	reads  []string
	posts  []string
}

func (s *settlingMacOS) setStatus(status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *settlingMacOS) snapshot() (reads, posts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reads...), append([]string(nil), s.posts...)
}

func (s *settlingMacOS) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		status := s.status
		if r.Method == http.MethodPost {
			s.posts = append(s.posts, r.URL.Path)
			s.mu.Unlock()
			writeJSON(t, w, map[string]string{})
			return
		}
		detail := sandboxFixture("sbx")
		detail["class"] = "macos"
		detail["status"] = status
		if r.URL.Path == "/sandboxes/batch-wait" {
			s.mu.Unlock()
			writeJSON(t, w, map[string]any{"sandboxes": []any{detail}})
			return
		}
		s.reads = append(s.reads, status)
		detail["reservation_id"] = "before"
		if len(s.reads) > 1 {
			detail["reservation_id"] = "after"
		}
		s.mu.Unlock()
		writeJSON(t, w, detail)
	}
}

func TestStart_aMacOSStartThatSettlesStarted_readsAfterTheTarget(t *testing.T) {
	for _, via := range []string{"frame", "batched read"} {
		for _, initial := range []string{"stopping", "pausing"} {
			t.Run(initial+"/"+via, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// Given: a macOS sandbox read stopping or pausing, which
					// another caller then starts.
					server := &settlingMacOS{status: initial}
					sandbox := virtualBatchSandbox(t, server.handler(t))
					source := &waitTestSource{events: make(chan stateObservation, 1)}
					source.setReading(via == "batched read")
					sandbox.client.stateSource = source
					done := make(chan error, 1)
					go func() { done <- sandbox.Start(t.Context(), nil) }()
					synctest.Wait()
					reads, _ := server.snapshot()
					require.Equal(t, []string{initial}, reads)
					require.Equal(t, "before", sandbox.Info().ReservationID)
					// When: the settling wait sees running.
					server.setStatus("running")
					if via == "frame" {
						source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
					}
					// Then: Start ends after one read that fills in the
					// reservation, and sends no request.
					require.NoError(t, <-done)
					reads, posts := server.snapshot()
					require.Equal(t, []string{initial, "running"}, reads)
					require.Empty(t, posts)
					require.Equal(t, SandboxStateStarted, sandbox.State())
					require.Equal(t, "after", sandbox.Info().ReservationID)
				})
			})
		}
	}
}

func TestStart_aMacOSStartThatSettlesPausedOrStopped_makesNoReadBeforeItsRequest(t *testing.T) {
	for _, settled := range []SandboxState{SandboxStatePaused, SandboxStateStopped} {
		t.Run(string(settled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a macOS sandbox read stopping.
				server := &settlingMacOS{status: "stopping"}
				sandbox := virtualBatchSandbox(t, server.handler(t))
				source := &waitTestSource{events: make(chan stateObservation, 1)}
				sandbox.client.stateSource = source
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- sandbox.Start(ctx, nil) }()
				synctest.Wait()
				// When: the settling wait sees it paused or stopped.
				server.setStatus(string(settled))
				source.events <- stateObservation{State: settled, RawState: string(settled)}
				synctest.Wait()
				// Then: no read follows it; the resume or start goes out.
				reads, posts := server.snapshot()
				require.Equal(t, []string{"stopping"}, reads)
				action := "start"
				if settled == SandboxStatePaused {
					action = "resume"
				}
				require.Equal(t, []string{"/sandboxes/sbx/" + action}, posts)
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
			})
		})
	}
}

// closingTransport answers every request with handler after closing the
// client (or, with cancel set, cancelling the caller's context), whatever the
// request's context says: the response of a read the close or cancellation
// raced with.
type closingTransport struct {
	client  func() *Client
	handler http.HandlerFunc
	closed  chan error
	cancel  context.CancelFunc
}

func (tr closingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if tr.cancel != nil {
		tr.cancel()
	} else {
		tr.closed <- tr.client().Close()
	}
	response := httptest.NewRecorder()
	tr.handler.ServeHTTP(response, request)
	return response.Result(), nil
}

func TestStart_aSandboxAlreadyStartedStillEndsWithACloseDuringItsRead(t *testing.T) {
	// Given: Start's first read shows the sandbox started, so it needs nothing
	// more; the client closes while that read is on the wire, and the read's
	// answer still arrives.
	var client *Client
	closed := make(chan error, 1)
	var posts []string
	transport := closingTransport{
		client: func() *Client { return client },
		handler: func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				posts = append(posts, r.URL.Path)
			}
			detail := sandboxFixture("sbx")
			detail["class"], detail["status"] = "macos", "running"
			writeJSON(t, w, detail)
		},
		closed: closed,
	}
	client = newTestClient(t, &httptest.Server{URL: "http://start.example"}, WithHTTPClient(&http.Client{Transport: transport}))
	sandbox, err := client.lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Start(t.Context(), nil)
	// Then: the close wins over the no-op success.
	require.NoError(t, <-closed)
	require.ErrorIs(t, err, ErrClientClosed)
	require.Empty(t, posts)
}

// lateTransport serves requests with handler as waitTestTransport does, but
// returns the handler's answer even when the request's context ended
// meanwhile: an answer, or a failure, that arrives after the wait's deadline.
type lateTransport struct{ handler http.HandlerFunc }

func (tr lateTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	singleReads(tr.handler).ServeHTTP(response, request)
	return response.Result(), nil
}

func TestStart_aMacOSStartWhoseSettlingReadAfterStartedSpendsTheBudgetStillSucceeds(t *testing.T) {
	// The read after the target is still on the wire when the 10 s budget
	// runs out. It then answers running, fails with a 503 (both arriving after
	// the deadline), or is cut by the deadline itself.
	for _, read := range []string{"answers late", "fails late", "cut by the deadline"} {
		t.Run(read, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a macOS sandbox read stopping; the settling wait sees
				// started.
				var mu sync.Mutex
				var reads, posts int
				handler := func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					if r.Method == http.MethodPost {
						posts++
						mu.Unlock()
						writeJSON(t, w, map[string]string{})
						return
					}
					reads++
					n := reads
					mu.Unlock()
					detail := sandboxFixture("sbx")
					detail["class"], detail["status"] = "macos", "stopping"
					if n > 1 {
						time.Sleep(time.Minute)
						if read == "fails late" {
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
						detail["status"], detail["reservation_id"] = "running", "after"
					}
					writeJSON(t, w, detail)
				}
				var sandbox *Sandbox
				if read == "cut by the deadline" {
					sandbox = virtualWaitSandbox(t, handler)
				} else {
					server := &httptest.Server{URL: "http://wait.example"}
					client := newTestClient(t, server, WithHTTPClient(&http.Client{Transport: lateTransport{handler: handler}}))
					var err error
					sandbox, err = client.lifecycleSandbox("sbx")
					require.NoError(t, err)
				}
				source := &waitTestSource{events: make(chan stateObservation, 1)}
				source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Start(t.Context(), &LifecycleWaitOptions{Timeout: 10 * time.Second})
				// Then: the observed target is the success; a read that
				// answered fills in the reservation.
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandbox.State())
				if read == "answers late" {
					require.Equal(t, "after", sandbox.Info().ReservationID)
				} else {
					require.Empty(t, sandbox.Info().ReservationID)
				}
				mu.Lock()
				defer mu.Unlock()
				require.Equal(t, 2, reads)
				require.Zero(t, posts)
			})
		})
	}
}

func TestStart_aSandboxAlreadyStartedStillEndsWithACancellationDuringItsRead(t *testing.T) {
	// Given: Start's first read shows the sandbox started; the caller's
	// context is cancelled while that read is on the wire, and the read's
	// answer still arrives.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport := closingTransport{
		handler: func(w http.ResponseWriter, _ *http.Request) {
			detail := sandboxFixture("sbx")
			detail["class"], detail["status"] = "macos", "running"
			writeJSON(t, w, detail)
		},
		cancel: cancel,
	}
	client := newTestClient(t, &httptest.Server{URL: "http://start.example"}, WithHTTPClient(&http.Client{Transport: transport}))
	sandbox, err := client.lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	err = sandbox.Start(ctx, nil)
	// Then: the cancellation wins over the no-op success.
	require.ErrorIs(t, err, context.Canceled)
}

func TestStart_aCloseOrCancellationDuringASettlingMacOSReadAfterStartedWins(t *testing.T) {
	for _, ending := range []string{"close", "cancel"} {
		t.Run(ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a macOS sandbox read stopping; the settling wait sees
				// started, and the client closes (or the caller cancels) while
				// the read after the target is on the wire; its answer arrives.
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var sandbox *Sandbox
				var mu sync.Mutex
				reads, posts := 0, 0
				closed := make(chan error, 1)
				sandbox = virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					if r.Method == http.MethodPost {
						posts++
						mu.Unlock()
						writeJSON(t, w, map[string]string{})
						return
					}
					reads++
					n := reads
					mu.Unlock()
					detail := sandboxFixture("sbx")
					detail["class"], detail["status"] = "macos", "stopping"
					if n > 1 {
						if ending == "close" {
							closed <- sandbox.client.Close()
						} else {
							cancel()
						}
						detail["status"] = "running"
					}
					writeJSON(t, w, detail)
				})
				source := &waitTestSource{events: make(chan stateObservation, 1)}
				source.events <- stateObservation{State: SandboxStateStarted, RawState: "running"}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Start(ctx, nil)
				// Then: the close or the cancellation wins over the success.
				if ending == "close" {
					require.NoError(t, <-closed)
					require.ErrorIs(t, err, ErrClientClosed)
				} else {
					require.ErrorIs(t, err, context.Canceled)
				}
				mu.Lock()
				defer mu.Unlock()
				require.Equal(t, 2, reads)
				require.Zero(t, posts)
			})
		})
	}
}
