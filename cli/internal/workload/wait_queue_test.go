// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestParseWake_needsAnIntegerVersion(t *testing.T) {
	for _, body := range []string{``, `{}`, `{"version":null}`, `{"version":"5"}`, `{"version":5.5}`, `not json`} {
		require.Nil(t, ParseWake("start", []byte(body)), body)
	}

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
