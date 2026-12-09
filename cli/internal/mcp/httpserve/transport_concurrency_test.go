// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAPITransportDoesNotQueueAcrossCredentialCallBudgets(t *testing.T) {
	// Given: a plain HTTP/1.1 API holds responses across credential budgets.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started := make(chan struct{}, 64)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-finish:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	defer release()
	transport := newHTTPTransport()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	done := make(chan error, 64)
	// When.
	for range 64 {
		go func() {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
			if err == nil {
				var response *http.Response
				response, err = client.Do(request)
				if err == nil {
					err = response.Body.Close()
				}
			}
			done <- err
		}()
	}
	// Then: all calls reach the API without waiting for another response.
	for range 64 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("API transport queued calls behind its connection cap")
		}
	}
	release()
	for range 64 {
		require.NoError(t, <-done)
	}
}
