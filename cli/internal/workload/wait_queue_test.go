// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"errors"
	"net/http"
	"net/http/httptest"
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
