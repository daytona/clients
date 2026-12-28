// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestParseWake_needsAnIntegerVersion(t *testing.T) {
	for _, body := range []string{
		``, `{}`, `{"version":null}`, `{"version":"5"}`, `{"version":5.5}`, `{"version":-1}`, `not json`,
		`{"version":0}`, `{"version":0,"start_pending":true,"start_timeout_at":"2026-12-23T00:00:00Z"}`,
	} {
		require.Nil(t, ParseWake("start", []byte(body)), body)
	}
	first := ParseWake("start", []byte(`{"version":1}`))
	require.NotNil(t, first)
	require.Equal(t, int64(1), first.Fence)

	wake := ParseWake("resume", []byte(`{"version":5,"start_pending":true,"start_timeout_at":"2026-12-23T00:00:00Z"}`))

	require.NotNil(t, wake)
	require.Equal(t, "resume", wake.Operation)
	require.Equal(t, int64(5), wake.Fence)
	require.Equal(t, time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC), wake.TimeoutAt.UTC())
}

func TestWaitForImage_keepsWaiting_whileQueued(t *testing.T) {
	// Given an image that waits for a builder before it becomes ready.
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status := "queued"
		if reads.Add(1) > 2 {
			status = "ready"
		}
		_, _ = w.Write([]byte(`{"id":"img","status":"` + status + `"}`))
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")
	// When waiting for readiness.
	image, err := WaitForImage(t.Context(), client, "img", time.Minute)
	// Then the queued reads are waited through.
	require.NoError(t, err)
	require.Equal(t, "ready", string(image.V.Status))
	require.Equal(t, int32(3), reads.Load())
}

func TestWaitForImage_exitsTimeout_whenTheBuildTimesOutInTheQueue(t *testing.T) {
	// Given an image whose build never got a builder.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"img","status":"failed","error":"queue_timed_out"}`))
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")
	// When waiting for readiness.
	_, err := WaitForImage(t.Context(), client, "img", time.Minute)
	// Then the queue timeout is its own outcome, not a generic failure.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.True(t, errors.Is(err, ErrImageQueueTimedOut))
	require.ErrorContains(t, err, "image build timed out waiting for a builder (queue_timed_out)")
}

func TestWaitForSandbox_fencedResume_endsWithAnUnheldRead(t *testing.T) {
	// Given: a server that holds every wait for running for its whole
	// timeout_ms, while the resume stays queued.
	var mu sync.Mutex
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		if ms, err := strconv.Atoi(r.URL.Query().Get("timeout_ms")); err == nil {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		_, _ = w.Write([]byte(`{"id":"sbx","status":"paused","version":6,"start_pending":true}`))
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")
	// When
	_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: 2500 * time.Millisecond,
		Wake: &Wake{Operation: "resume", Fence: 5}})
	// Then: every hold leaves the last second for a read that is not held.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "is still waiting to start")
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, queries)
	require.Equal(t, "running", queries[0].Get("wait"))
	held, _ := strconv.Atoi(queries[0].Get("timeout_ms"))
	require.LessOrEqual(t, held, 1500)
	require.Empty(t, queries[len(queries)-1].Get("wait"), "the last read is not held")
}

// holdingTransport answers every read with a queued resume after holding it
// for its whole timeout_ms, on synctest's clock; it records each query.
type holdingTransport struct {
	mu      sync.Mutex
	queries []url.Values
}

func (tr *holdingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	query := request.URL.Query()
	tr.mu.Lock()
	tr.queries = append(tr.queries, query)
	tr.mu.Unlock()
	if ms, err := strconv.Atoi(query.Get("timeout_ms")); err == nil {
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
	}
	response := httptest.NewRecorder()
	_, _ = response.WriteString(`{"id":"sbx","status":"paused","version":6,"start_pending":true}`)
	return response.Result(), nil
}

func TestWaitForSandbox_fencedResume_sendsTheUnheldReadWhateverTheBudget(t *testing.T) {
	for _, budget := range []time.Duration{
		2500 * time.Millisecond, 6600 * time.Millisecond, 6700 * time.Millisecond, 7 * time.Second,
		7500 * time.Millisecond, 9 * time.Second, 13 * time.Second, 30 * time.Second,
	} {
		t.Run(budget.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a server that holds every wait for running for its
				// whole timeout_ms, while the resume stays queued.
				transport := &holdingTransport{}
				client := api.New("http://api.example", "fixture", "test")
				client.HTTP.Transport = transport
				// When
				_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: budget,
					Wake: &Wake{Operation: "resume", Fence: 5}})
				// Then: the wait times out only after a read that is not held,
				// sent inside the reserved last second.
				require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
				require.ErrorContains(t, err, "is still waiting to start")
				transport.mu.Lock()
				defer transport.mu.Unlock()
				last := transport.queries[len(transport.queries)-1]
				require.Empty(t, last.Get("wait"), "the last read is not held: %v", transport.queries)
				for _, query := range transport.queries[:len(transport.queries)-1] {
					require.Equal(t, "running", query.Get("wait"), "only the last read is unheld: %v", transport.queries)
				}
			})
		})
	}
}

// pendingResumeTransport answers the first read at once with a paused
// sandbox whose resume is pending, holds every later wait for running for its
// whole timeout_ms (the server does not release it when the resume settles
// back to paused), and answers an unheld read with the queue timeout.
type pendingResumeTransport struct {
	mu      sync.Mutex
	queries []url.Values
}

func (tr *pendingResumeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	query := request.URL.Query()
	tr.mu.Lock()
	tr.queries = append(tr.queries, query)
	first := len(tr.queries) == 1
	tr.mu.Unlock()
	body := `{"id":"sbx","status":"paused","version":6,"start_pending":true}`
	ms, err := strconv.Atoi(query.Get("timeout_ms"))
	switch {
	case err != nil:
		body = `{"id":"sbx","status":"paused","version":7,"start_pending":false,"last_error":"QUEUE_TIMEOUT"}`
	case !first:
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
	}
	response := httptest.NewRecorder()
	_, _ = response.WriteString(body)
	return response.Result(), nil
}

func TestWaitForSandbox_aPendingResumeSeenWithoutAFence_holdsShortAndEndsUnheld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a resume accepted elsewhere waits in the queue, then times out.
		transport := &pendingResumeTransport{}
		client := api.New("http://api.example", "fixture", "test")
		client.HTTP.Transport = transport
		// When: `sandbox wait --for running`, with no fence of its own.
		_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: 13 * time.Second})
		// Then: after the first read showed the pending resume, the holds
		// stay short and a final unheld read sees the queue timeout.
		require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
		require.ErrorIs(t, err, ErrWakeTimedOut)
		transport.mu.Lock()
		defer transport.mu.Unlock()
		require.Greater(t, len(transport.queries), 2)
		for _, query := range transport.queries[1 : len(transport.queries)-1] {
			held, convErr := strconv.Atoi(query.Get("timeout_ms"))
			require.NoError(t, convErr, "only the last read is unheld: %v", transport.queries)
			require.LessOrEqual(t, held, int(resumeHold/time.Millisecond))
		}
		require.Empty(t, transport.queries[len(transport.queries)-1].Get("wait"))
	})
}

func TestWaitForSandbox_aPendingResumeSeenByAWaitForAnotherStatus_keepsTheLongPoll(t *testing.T) {
	for _, target := range []string{"stopped", "deleted"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a paused sandbox whose resume is pending.
				transport := &pendingResumeTransport{}
				client := api.New("http://api.example", "fixture", "test")
				client.HTTP.Transport = transport
				// When waiting for another status.
				_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: target, Timeout: 13 * time.Second})
				// Then the reads after the first stay held for the budget left.
				require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
				transport.mu.Lock()
				defer transport.mu.Unlock()
				require.Greater(t, len(transport.queries), 1)
				held, convErr := strconv.Atoi(transport.queries[1].Get("timeout_ms"))
				require.NoError(t, convErr, "%v", transport.queries)
				require.Greater(t, held, int(resumeHold/time.Millisecond))
			})
		})
	}
}

func TestRetryRead_retriesTransientFailuresWithinTheDeadline(t *testing.T) {
	unavailable := &api.APIError{Status: http.StatusServiceUnavailable, Code: "SERVICE_UNAVAILABLE"}
	for _, tc := range []struct {
		name     string
		failures []error
		deadline time.Duration
		reads    int
		err      error
		timeout  bool
	}{
		{"transient, then success", []error{unavailable, unavailable}, time.Minute, 3, nil, false},
		{"any other failure ends it", []error{&api.APIError{Status: http.StatusForbidden}}, time.Minute, 1, &api.APIError{Status: http.StatusForbidden}, false},
		{"no retry past the deadline", []error{unavailable, unavailable}, 1500 * time.Millisecond, 2, unavailable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given a read that fails with tc.failures, then succeeds.
				reads := 0
				began := time.Now()
				// When
				paused, err := RetryRead(t.Context(), began.Add(tc.deadline), tc.deadline, func(ctx context.Context) error {
					reads++
					if reads <= len(tc.failures) {
						return tc.failures[reads-1]
					}
					return nil
				})
				// Then it reads again after 1 s, then 2 s, while the deadline allows.
				require.Equal(t, tc.reads, reads)
				require.Equal(t, time.Since(began), paused)
				switch {
				case tc.err == nil:
					require.NoError(t, err)
					require.Equal(t, 3*time.Second, time.Since(began))
				case tc.timeout:
					// The deadline ends it as a wait's timeout, carrying the
					// last failure.
					require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
					require.ErrorIs(t, err, tc.err)
					require.ErrorContains(t, err, "timed out after 1.5s waiting for the operation to finish; the last read failed")
				default:
					require.Equal(t, tc.err, err)
				}
			})
		})
	}
}

func TestRetryRead_aRetryHintLongerThanTheTimeLeftReturnsTheRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a read rate limited for an hour, and ten minutes left.
		limited := &api.APIError{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", RetryAfter: "3600"}
		// When
		_, err := RetryRead(t.Context(), time.Now().Add(10*time.Minute), 10*time.Minute, func(context.Context) error { return limited })
		// Then the refusal itself is the answer.
		require.Equal(t, limited, err)
	})
}

func TestRetryRead_startsNoAttemptAfterALateWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a pause that wakes 2 s late, past the 1.5 s deadline.
		pause := readRetryPause
		t.Cleanup(func() { readRetryPause = pause })
		readRetryPause = func(ctx context.Context, d time.Duration) bool {
			time.Sleep(d + 2*time.Second)
			return true
		}
		unavailable := &api.APIError{Status: http.StatusServiceUnavailable, Code: "SERVICE_UNAVAILABLE"}
		reads := 0
		began := time.Now()
		// When
		paused, err := RetryRead(t.Context(), began.Add(1500*time.Millisecond), 1500*time.Millisecond, func(context.Context) error {
			reads++
			return unavailable
		})
		// Then the late wake ends it as a timeout carrying the last failure.
		require.Equal(t, 1, reads)
		require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
		require.ErrorIs(t, err, unavailable)
		require.Equal(t, 3*time.Second, paused)
	})
}

func TestRetryRead_whenCancelledDuringAPause_isInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a read that fails transiently, and a caller that cancels
		// during the pause after it.
		ctx, cancel := context.WithCancel(t.Context())
		reads := 0
		// When
		_, err := RetryRead(ctx, time.Now().Add(time.Minute), time.Minute, func(context.Context) error {
			reads++
			time.AfterFunc(500*time.Millisecond, cancel)
			return &api.APIError{Status: http.StatusServiceUnavailable, Code: "SERVICE_UNAVAILABLE"}
		})
		// Then the command reports the interruption, not the stale 503.
		require.Equal(t, 1, reads)
		require.Equal(t, cerr.ExitInterrupted, cerr.ExitCode(err))
		require.ErrorIs(t, err, context.Canceled)
		var refusal *api.APIError
		require.NotErrorAs(t, err, &refusal)
	})
}

// catalogDropTransport answers the home region's read of a sandbox with 404
// until the region catalog has been asked once, drops that catalog read
// without a response, and then finds the sandbox.
type catalogDropTransport struct {
	mu    sync.Mutex
	paths []string
}

func (tr *catalogDropTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	tr.mu.Lock()
	tr.paths = append(tr.paths, request.URL.Path)
	catalogAsked := false
	for _, path := range tr.paths[:len(tr.paths)-1] {
		catalogAsked = catalogAsked || path == "/regions"
	}
	tr.mu.Unlock()
	response := httptest.NewRecorder()
	switch {
	case request.URL.Path == "/regions":
		return nil, errors.New("connection reset by peer")
	case catalogAsked:
		_, _ = response.WriteString(`{"id":"11111111-1111-1111-1111-111111111111","status":"running","version":6}`)
	default:
		response.WriteHeader(http.StatusNotFound)
		_, _ = response.WriteString(`{"code":"NOT_FOUND","message":"not found"}`)
	}
	return response.Result(), nil
}

func TestRetryRead_retriesACatalogReadDroppedAfterAHomeNotFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the home region does not find the sandbox, and the region
		// catalog's connection drops.
		transport := &catalogDropTransport{}
		client := api.New("http://api.example", "fixture", "test")
		client.HTTP.Transport = transport
		cache := NewCatalogCache()
		var resolved ResolvedSandbox
		// When: the lookup runs under the read retry policy.
		_, err := RetryRead(t.Context(), time.Now().Add(10*time.Second), 10*time.Second, func(ctx context.Context) error {
			var resolveErr error
			resolved, resolveErr = ResolveSandbox(ctx, client, cache, "11111111-1111-1111-1111-111111111111")
			return resolveErr
		})
		// Then: the dropped catalog read is retried, not judged by the 404.
		require.NoError(t, err)
		require.Equal(t, "running", resolved.Detail.Status)
		require.Equal(t, []string{
			"/sandboxes/11111111-1111-1111-1111-111111111111", "/regions",
			"/sandboxes/11111111-1111-1111-1111-111111111111",
		}, transport.paths)
	})
}

func TestWaitForSandbox_fencedWake_endsOnRunningEvenWithStartPending(t *testing.T) {
	// Given: a read at the fence that shows the sandbox running while still
	// reporting start_pending.
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		_, _ = w.Write([]byte(`{"id":"sbx","status":"running","version":6,"start_pending":true}`))
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")
	for _, operation := range []string{"start", "resume"} {
		reads.Store(0)
		// When
		detail, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: 3 * time.Second,
			Wake: &Wake{Operation: operation, Fence: 5}})
		// Then: running is the start; the wait ends on the first read.
		require.NoError(t, err, operation)
		require.Equal(t, "running", detail.V.Status, operation)
		require.Equal(t, int32(1), reads.Load(), operation)
	}
}

func TestWaitForSandbox_fencedRestart_keepsWaitingOnRunningUntilItLeftRunning(t *testing.T) {
	// Given: a restart fenced at 5 whose first read is still running at the
	// fence, before the restart stopped it.
	answers := []string{
		`{"id":"sbx","status":"running","version":5,"start_pending":false}`,
		`{"id":"sbx","status":"stopping","version":6}`,
		`{"id":"sbx","status":"running","version":7,"start_pending":false}`,
	}
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answers[min(int(reads.Add(1))-1, len(answers)-1)]))
	}))
	defer srv.Close()
	client := api.New(srv.URL, "fixture", "test")
	// When
	detail, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: 10 * time.Second,
		Restart: true, Wake: &Wake{Operation: "restart", Fence: 5}})
	// Then: only the running after the sandbox left running ends the wait.
	require.NoError(t, err)
	require.Equal(t, int64(7), *detail.V.Version)
	require.Equal(t, int32(3), reads.Load())
}

// unavailableTransport answers every read with 503.
type unavailableTransport struct{}

func (unavailableTransport) RoundTrip(*http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	response.WriteHeader(http.StatusServiceUnavailable)
	_, _ = response.WriteString(`{"code":"SERVICE_UNAVAILABLE","message":"try again"}`)
	return response.Result(), nil
}

func TestWaitForSandbox_fencedStartWhoseReadsAllFailReportsTheReadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a fenced start whose every read is refused with 503.
		client := api.New("http://api.example", "fixture", "test")
		client.HTTP.Transport = unavailableTransport{}
		// When the budget runs out.
		_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: 10 * time.Second,
			Wake: &Wake{Operation: "start", Fence: 5}})
		// Then the timeout carries the failed read, and does not claim the
		// start is waiting in the queue.
		require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
		var refusal *api.APIError
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, http.StatusServiceUnavailable, refusal.Status)
		require.NotContains(t, err.Error(), "still waiting to start")
		require.ErrorContains(t, err, "the last read failed")
	})
}

// slowDownTransport answers every read with 429 and a one-hour Retry-After.
type slowDownTransport struct{}

func (slowDownTransport) RoundTrip(*http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	response.Header().Set("Retry-After", "3600")
	response.WriteHeader(http.StatusTooManyRequests)
	_, _ = response.WriteString(`{"code":"RATE_LIMITED","message":"slow down"}`)
	return response.Result(), nil
}

func TestWaitForSandbox_aRetryHintLongerThanTheTimeLeftReturnsTheRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a read rate limited for an hour, and ten minutes to wait.
		client := api.New("http://api.example", "fixture", "test")
		client.HTTP.Transport = slowDownTransport{}
		started := time.Now()
		// When
		_, err := WaitForSandbox(t.Context(), client, SandboxWaitOptions{ID: "sbx", Target: "running", Timeout: 10 * time.Minute})
		// Then the refusal itself ends the wait at once, not a timeout.
		var refusal *api.APIError
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, http.StatusTooManyRequests, refusal.Status)
		require.NotEqual(t, cerr.ExitTimeout, cerr.ExitCode(err))
		require.Zero(t, time.Since(started))
	})
}
