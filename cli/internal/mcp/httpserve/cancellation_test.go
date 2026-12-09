// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModernHTTPDisconnectCancelsUpstreamToolRequest(t *testing.T) {
	// Given.
	entered, stopped := make(chan struct{}), make(chan struct{})
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api-keys/current" {
			keyAPI(w, request)
			return
		}
		close(entered)
		<-request.Context().Done()
		close(stopped)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), toolRequest("https://mcp.example/mcp", "sandbox_list", `{}`).WithContext(ctx))
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("HTTP call ended before reaching upstream")
	}
	// When.
	cancel()
	// Then.
	<-stopped
	<-done
	require.ErrorIs(t, ctx.Err(), context.Canceled)
}
