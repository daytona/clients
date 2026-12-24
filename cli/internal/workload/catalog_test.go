// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
)

// catalogAPI answers /regions with an error that repeats the request's bearer
// while failing is set, and with a catalog otherwise.
func catalogAPI(t *testing.T, failing *atomic.Bool, calls *atomic.Int32, arrived chan<- struct{}, release <-chan struct{}) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if arrived != nil {
			arrived <- struct{}{}
		}
		if release != nil {
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		if failing.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, `{"code":"BAD_GATEWAY","message":%q}`, "saw "+req.Header.Get("Authorization"))
			return
		}
		_, _ = io.WriteString(w, `{"regions":[{"id":"us","name":"US"}]}`)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestCatalogCacheGivesNoCallerAnotherCallersFailure(t *testing.T) {
	// Given: one organization's cache, shared by two callers with different
	// keys, and an upstream whose failure repeats the key it was sent.
	var failing atomic.Bool
	var calls atomic.Int32
	failing.Store(true)
	server := catalogAPI(t, &failing, &calls, nil, nil)
	cache := NewCatalogCache()
	// When: the first caller's fetch fails, then the second caller fetches.
	_, first := cache.Fetch(t.Context(), api.New(server.URL, "dtn_first_key", "test"))
	_, second := cache.Fetch(t.Context(), api.New(server.URL, "dtn_second_key", "test"))
	// Then: each failure is the caller's own fetch, and holds only its own key.
	require.ErrorContains(t, first, "dtn_first_key")
	require.ErrorContains(t, second, "dtn_second_key")
	require.NotContains(t, second.Error(), "dtn_first_key")
	require.Equal(t, int32(2), calls.Load())
	// When: the upstream recovers.
	failing.Store(false)
	catalog, err := cache.Fetch(t.Context(), api.New(server.URL, "dtn_second_key", "test"))
	// Then: the success is kept and shared.
	require.NoError(t, err)
	require.Len(t, catalog.Regions, 1)
	again, err := cache.Fetch(t.Context(), api.New(server.URL, "dtn_first_key", "test"))
	require.NoError(t, err)
	require.Same(t, catalog, again)
	require.Equal(t, int32(3), calls.Load())
}

func TestCatalogCacheWaiterFetchesForItselfAfterAConcurrentFailure(t *testing.T) {
	// Given: the first caller's fetch is in flight and will fail with its key.
	var failing atomic.Bool
	var calls atomic.Int32
	failing.Store(true)
	arrived, release := make(chan struct{}, 4), make(chan struct{})
	server := catalogAPI(t, &failing, &calls, arrived, release)
	cache := NewCatalogCache()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { _, errs[0] = cache.Fetch(t.Context(), api.New(server.URL, "dtn_first_key", "test")) })
	<-arrived
	// When: the second caller fetches meanwhile, and the first fetch fails.
	wg.Go(func() { _, errs[1] = cache.Fetch(t.Context(), api.New(server.URL, "dtn_second_key", "test")) })
	close(release)
	wg.Wait()
	// Then: the second caller made its own request and saw only its own key.
	require.ErrorContains(t, errs[0], "dtn_first_key")
	require.ErrorContains(t, errs[1], "dtn_second_key")
	require.NotContains(t, errs[1].Error(), "dtn_first_key")
	require.Equal(t, int32(2), calls.Load())
}

func TestCatalogCacheDoesNotKeepACancelledCallersFailure(t *testing.T) {
	// Given: the first caller's context is already cancelled.
	var failing atomic.Bool
	var calls atomic.Int32
	server := catalogAPI(t, &failing, &calls, nil, nil)
	cache := NewCatalogCache()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	// When
	_, first := cache.Fetch(cancelled, api.New(server.URL, "dtn_first_key", "test"))
	catalog, second := cache.Fetch(t.Context(), api.New(server.URL, "dtn_second_key", "test"))
	// Then: the cancellation stays the first caller's.
	require.ErrorIs(t, first, context.Canceled)
	require.NoError(t, second)
	require.Len(t, catalog.Regions, 1)
}
