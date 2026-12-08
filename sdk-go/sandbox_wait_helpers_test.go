// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/events"
)

type waitTestSource struct {
	events   chan stateObservation
	released atomic.Int32
	region   string
	jitter   func(time.Duration) time.Duration
	mu       sync.Mutex
	// resubscribed records when each re-subscribe was asked for.
	resubscribed []time.Time
	// answer, when set, gives the frames a re-subscribe gets (events must be
	// buffered): the first answers it, the rest follow.
	answer func() []stateObservation
	// onResubscribe runs on each re-subscribe.
	onResubscribe func()
	// sentAt, when set, reports when the latest subscribe went out.
	sentAt func() time.Time
	// within records the window each re-subscribe asked to go out in.
	within []time.Duration
	// connected, when set, makes the watch report Open: whether the
	// session has an open connection (setOpen flips it).
	connected *bool
	// limited, when set, is the watch's Limited; moves, its Moves.
	limited func() (time.Time, <-chan struct{})
	moves   func() uint64
	// pending is the watch's Pending: a snapshot was on its way at registration.
	pending bool
	// reading is what the watch's Reading reports; changes is closed when
	// setReading flips it.
	reading bool
	changes chan struct{}
}

// setReading flips the session mode the watch reports: reading in batches, or
// deciding on the socket.
func (s *waitTestSource) setReading(reading bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reading = reading
	if s.changes != nil {
		close(s.changes)
	}
	s.changes = make(chan struct{})
}

// setOpen flips whether the session has an open connection, and closes the
// Reading channel, as the hub does.
func (s *waitTestSource) setOpen(open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*s.connected = open
	if s.changes != nil {
		close(s.changes)
	}
	s.changes = make(chan struct{})
}

func (s *waitTestSource) resubscribes() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.resubscribed...)
}

func (s *waitTestSource) watch(
	_ context.Context, _, region string,
) (<-chan stateObservation, func(), events.WatchLiveness) {
	s.region = region
	var once sync.Once
	activity := events.WatchLiveness{
		Jitter: func(d time.Duration) time.Duration { return d },
		Resubscribe: func(within time.Duration) {
			// Record under the lock; run the hook and deliver the answer
			// after it, so a hook may flip modes or inspect the source.
			s.mu.Lock()
			s.resubscribed = append(s.resubscribed, time.Now())
			s.within = append(s.within, within)
			hook, answer := s.onResubscribe, s.answer
			s.mu.Unlock()
			if hook != nil {
				hook()
			}
			if answer == nil {
				return
			}
			for index, frame := range answer() {
				if index == 0 {
					frame.Answered = time.Now()
				}
				s.events <- frame
			}
		},
	}
	if s.jitter != nil {
		activity.Jitter = s.jitter
	}
	if s.sentAt != nil {
		activity.SentAt = func() (time.Time, <-chan struct{}) {
			// The fake has no send to signal: wake the caller to look again.
			next := make(chan struct{})
			time.AfterFunc(time.Millisecond, func() { close(next) })
			return s.sentAt(), next
		}
	}
	if s.limited != nil {
		activity.Limited = s.limited
	}
	if s.connected != nil {
		activity.Open = func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return *s.connected
		}
	}
	if s.moves != nil {
		activity.Moves = s.moves
	}
	activity.Pending = s.pending
	activity.Reading = func() (bool, <-chan struct{}) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.changes == nil {
			s.changes = make(chan struct{})
		}
		return s.reading, s.changes
	}
	return s.events, func() { once.Do(func() { s.released.Add(1) }) }, activity
}

// Recorder-backed HTTP keeps timers within synctest's virtual clock. Unlike
// real sockets, a handler waiting on the request context is durably blocked.
type waitTestTransport struct{ handler http.HandlerFunc }

func (tr waitTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	singleReads(tr.handler).ServeHTTP(response, request)
	if request.Context().Err() != nil {
		return nil, request.Context().Err()
	}
	return response.Result(), nil
}

func virtualWaitSandbox(t *testing.T, handler http.HandlerFunc) *Sandbox {
	t.Helper()
	server := &httptest.Server{URL: "http://wait.example"}
	client := newTestClient(t, server, WithHTTPClient(&http.Client{Transport: waitTestTransport{handler: handler}}))
	// No jitter on the batched reads or the confirm back-off, so their timing
	// is exact.
	client.batches().random = func() float64 { return 0 }
	client.confirmBatches().random = func() float64 { return 0 }
	sandbox, err := client.lifecycleSandbox("sbx")
	require.NoError(t, err)
	return sandbox
}

// rawBatchTransport serves batch-wait requests with handler as they are (no
// per-id split), inside synctest's virtual clock.
type rawBatchTransport struct{ handler http.HandlerFunc }

func (tr rawBatchTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	tr.handler.ServeHTTP(response, request)
	if request.Context().Err() != nil {
		return nil, request.Context().Err()
	}
	return response.Result(), nil
}

// virtualBatchSandbox is virtualWaitSandbox with handler answering the
// batch-wait requests themselves.
func virtualBatchSandbox(t *testing.T, handler http.HandlerFunc) *Sandbox {
	t.Helper()
	server := &httptest.Server{URL: "http://wait.example"}
	client := newTestClient(t, server, WithHTTPClient(&http.Client{Transport: rawBatchTransport{handler: handler}}))
	client.batches().random = func() float64 { return 0 }
	client.confirmBatches().random = func() float64 { return 0 }
	sandbox, err := client.lifecycleSandbox("sbx")
	require.NoError(t, err)
	return sandbox
}
