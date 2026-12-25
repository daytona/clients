// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

const pendingStopped = `{"id":"sbx","status":"stopped","version":5,"start_pending":true}`

// answerReads answers the n-th read (from 1) with answer(n, w); it records
// when each read arrived.
func answerReads(t *testing.T, answer func(n int32, w http.ResponseWriter)) (*api.Client, *[]time.Time) {
	t.Helper()
	var mu sync.Mutex
	var arrivals []time.Time
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		answer(reads.Add(1), w)
	}))
	t.Cleanup(srv.Close)
	return api.New(srv.URL, "fixture", "test"), &arrivals
}

func fencedStart(timeout time.Duration) SandboxWaitOptions {
	return SandboxWaitOptions{
		ID: "sbx", Target: "running", Timeout: timeout, AllowInitialStopped: true,
		Wake: &Wake{Operation: "start", Fence: 5},
	}
}

func TestWaitForSandbox_whileAFencedStartIsPending_readsASecondOrTwoApart(t *testing.T) {
	// Given a start that stays pending at stopped, which the server answers
	// at once.
	client, arrivals := answerReads(t, func(_ int32, w http.ResponseWriter) {
		_, _ = w.Write([]byte(pendingStopped))
	})
	// When the wait runs for four seconds: reads at 0, 1 s and 3 s, with a
	// second of margin either side of the third and of the timeout.
	_, err := WaitForSandbox(t.Context(), client, fencedStart(4*time.Second))
	// Then it times out still waiting, having read a second, then two apart,
	// not every 200 ms. The spacing runs from when each read was sent, and
	// arrivals carry the request's own latency, hence the tolerance.
	const tolerance = 50 * time.Millisecond
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "is still waiting to start")
	require.Len(t, *arrivals, 3)
	require.GreaterOrEqual(t, (*arrivals)[1].Sub((*arrivals)[0]), PendingPollIntervals[0]-tolerance)
	require.GreaterOrEqual(t, (*arrivals)[2].Sub((*arrivals)[1]), PendingPollIntervals[1]-tolerance)
}

func TestWaitForSandbox_whenAReadFailsTransiently_readsAgainWithinTheTimeout(t *testing.T) {
	for name, fail := range map[string]func(w http.ResponseWriter){
		"503 with Retry-After": func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"SERVICE_UNAVAILABLE","message":"busy"}`))
		},
		"429 with a retry hint": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"RATE_LIMITED","message":"slow down","retryAfterMs":10}`))
		},
		"connection lost": func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			require.NoError(t, err)
			require.NoError(t, conn.Close())
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a pending start whose second read fails transiently, and
			// which then comes up.
			client, arrivals := answerReads(t, func(n int32, w http.ResponseWriter) {
				switch n {
				case 1:
					_, _ = w.Write([]byte(pendingStopped))
				case 2:
					fail(w)
				default:
					_, _ = w.Write([]byte(`{"id":"sbx","status":"running","version":7,"start_pending":false}`))
				}
			})
			// When
			detail, err := WaitForSandbox(t.Context(), client, fencedStart(time.Minute))
			// Then the failure did not end the wait.
			require.NoError(t, err)
			require.Equal(t, "running", string(detail.V.Status))
			require.Len(t, *arrivals, 3)
		})
	}
}

func TestWaitForSandbox_whenReadsKeepFailingTransiently_timesOutWithTheLastFailure(t *testing.T) {
	// Given reads that are refused until the timeout.
	client, _ := answerReads(t, func(_ int32, w http.ResponseWriter) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	// When
	_, err := WaitForSandbox(t.Context(), client, fencedStart(300*time.Millisecond))
	// Then the wait ran out its timeout with the failed read, and no read
	// said the start is queued.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "the last read failed")
	require.NotContains(t, err.Error(), "is still waiting to start")
}

func TestWaitForSandbox_whenReadsFailWithRetryAfterZero_readsNoFasterThanTheBackoff(t *testing.T) {
	// Given reads the server refuses with a 503 and Retry-After: 0.
	client, arrivals := answerReads(t, func(_ int32, w http.ResponseWriter) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	// When the wait runs for two and a half seconds.
	_, err := WaitForSandbox(t.Context(), client, fencedStart(2500*time.Millisecond))
	// Then the reads came 1 s, then 2 s apart, not back to back.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.Equal(t, 2, len(*arrivals))
}

func TestWaitForSandbox_whenAReadFailsOtherwise_endsTheWait(t *testing.T) {
	for name, fail := range map[string]func(w http.ResponseWriter){
		"403": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"FORBIDDEN","message":"no"}`))
		},
		"429 LIMIT_EXCEEDED": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"LIMIT_EXCEEDED","message":"limit"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			client, arrivals := answerReads(t, func(_ int32, w http.ResponseWriter) { fail(w) })
			// When
			_, err := WaitForSandbox(t.Context(), client, fencedStart(time.Minute))
			// Then
			var refusal *api.APIError
			require.True(t, errors.As(err, &refusal))
			require.Len(t, *arrivals, 1)
		})
	}
}

func TestWakePending(t *testing.T) {
	wake := &Wake{Operation: "start", Fence: 5}

	require.True(t, WakePending(gen.Sandbox{StartPending: new(true)}, nil))
	require.False(t, WakePending(gen.Sandbox{StartPending: new(false)}, nil))
	require.False(t, WakePending(gen.Sandbox{}, nil))
	require.True(t, WakePending(gen.Sandbox{Version: new(int64(4)), StartPending: new(false)}, wake), "a read from before the wake")
	require.True(t, WakePending(gen.Sandbox{}, wake), "a read without a version")
	require.False(t, WakePending(gen.Sandbox{Version: new(int64(5)), StartPending: new(false)}, wake))
}

func TestTransientRead(t *testing.T) {
	refusal := func(status int, code, retryAfter string) error {
		return cerr.Wrap(cerr.ExitFailure, &api.APIError{Status: status, Code: code, RetryAfter: retryAfter}, "refused")
	}
	delay, transient := api.TransientRead(refusal(http.StatusServiceUnavailable, "", "3"), time.Second)
	require.True(t, transient)
	require.Equal(t, 3*time.Second, delay)
	delay, transient = api.TransientRead(refusal(http.StatusTooManyRequests, "RATE_LIMITED", ""), time.Second)
	require.True(t, transient)
	require.Equal(t, time.Second, delay)
	delay, transient = api.TransientRead(refusal(http.StatusServiceUnavailable, "", "0"), time.Second)
	require.True(t, transient)
	require.Equal(t, time.Second, delay, "a zero hint waits the fallback")
	_, transient = api.TransientRead(refusal(http.StatusTooManyRequests, api.CodeLimitExceeded, ""), time.Second)
	require.False(t, transient)
	_, transient = api.TransientRead(refusal(http.StatusInternalServerError, "", ""), time.Second)
	require.False(t, transient)
	_, transient = api.TransientRead(errors.New("decode failed"), time.Second)
	require.False(t, transient)
	require.Equal(t, 8*time.Second, transientReadBackoff(4))
	require.Equal(t, 10*time.Second, transientReadBackoff(9))
}
