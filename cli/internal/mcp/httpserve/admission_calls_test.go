// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDiscoveryRemainsAvailableWhenTwoCredentialsHoldFullCallBudgets(t *testing.T) {
	// Given: each credential holds its 32 calls in the upstream API.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	started := make(chan struct{}, 64)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api-keys/current" {
			keyAPI(w, r)
			return
		}
		started <- struct{}{}
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"sandboxes":[]}`)
	}))
	defer upstream.Close()
	defer release()
	config := testConfig(upstream.URL)
	transport := newHTTPTransport()
	transport.MaxConnsPerHost = 0 // Isolate admission from transport queuing.
	config.Transport = transport
	handler, err := New(ctx, config)
	require.NoError(t, err)
	defer handler.Close()
	type reply struct {
		status int
		body   string
	}
	done := make(chan reply, 64)
	for _, credential := range []string{"a", "b"} {
		for range 32 {
			go func() {
				request := protocolRequest("https://mcp.example/mcp", "tools/call", "2026-07-28").WithContext(ctx)
				request.Header.Set("Authorization", "Bearer dtn_"+credential)
				request.Header.Set("Mcp-Name", "sandbox_list")
				request.Body = io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sandbox_list","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}}}`))
				request.ContentLength = -1
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request)
				done <- reply{status: recorder.Code, body: recorder.Body.String()}
			}()
		}
	}
	for range 64 {
		select {
		case <-started:
		case response := <-done:
			t.Fatalf("tool call completed before reaching upstream: HTTP %d %s", response.status, response.body)
		case <-ctx.Done():
			t.Fatal("tool calls did not reach upstream")
		}
	}
	for _, method := range []string{"tools/list", "initialize"} {
		t.Run(method, func(t *testing.T) {
			version := "2026-07-28"
			if method == "initialize" {
				version = "2025-11-25" // Newer revisions use server/discover instead.
			}
			request := protocolRequest("https://mcp.example/mcp", method, version).WithContext(ctx)
			request.Header.Set("Authorization", "Bearer dtn_c")
			recorder := httptest.NewRecorder()
			// When: an unrelated credential discovers the server.
			handler.ServeHTTP(recorder, request)
			// Then: active tool calls do not consume decoding admission.
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.NotContains(t, string(rpcBody(t, recorder)), `"error"`)
		})
	}
	release()
	for range 64 {
		select {
		case response := <-done:
			require.Equal(t, http.StatusOK, response.status, response.body)
		case <-ctx.Done():
			t.Fatal("tool calls did not drain")
		}
	}
}
