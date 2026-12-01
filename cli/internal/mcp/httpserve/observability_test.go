// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestTraceTransportCollectsSuccessfulResponsesPerCall(t *testing.T) {
	// Given.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Daytona-Trace-ID", r.URL.Query().Get("id"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	client := upstream.Client()
	client.Transport = TraceTransport{Base: client.Transport}
	first, traces := withTraces(t.Context())
	second, other := withTraces(t.Context())
	// When.
	for _, input := range []struct {
		ctx context.Context
		id  string
	}{
		{first, "trace-123"}, {second, "fedc-5678"}, {first, "trace-123"}, {first, strings.Repeat("x", 129)},
	} {
		req, err := http.NewRequestWithContext(input.ctx, http.MethodGet, upstream.URL+"?id="+input.id, nil)
		require.NoError(t, err)
		response, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}
	// Then.
	require.Equal(t, []string{"trace-123"}, traces.snapshot())
	require.Equal(t, []string{"fedc-5678"}, other.snapshot())
}

func TestToolObserverLogsOnlySelectedMetadata(t *testing.T) {
	// Given.
	var logs bytes.Buffer
	metrics := newMetrics()
	observer := &callObserver{
		active: make(map[[32]byte]int), metrics: metrics,
		logger: slog.New(slog.NewJSONHandler(&logs, nil)), now: time.Now,
	}
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "private-output"}}}, nil
	}
	handler := observer.middleware(callIdentity{caller: "192.0.2.5", userAgent: "malicious-client-secret"})(next)
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Name:      "sandbox_exec",
		Arguments: []byte(`{"sandbox":"sandbox-123","command":"private-command","env":{"TOKEN":"private-token"}}`),
	}}
	// When.
	_, err := handler(t.Context(), "tools/call", request)
	// Then.
	require.NoError(t, err)
	require.Contains(t, logs.String(), `"sandbox_id":"sandbox-123"`)
	for _, secret := range []string{"private-output", "private-command", "private-token", "malicious-client-secret"} {
		require.NotContains(t, logs.String(), secret)
		require.NotContains(t, metrics.text(), secret)
	}
	require.Contains(t, metrics.text(), `tool="sandbox_exec",outcome="success",client="other"`)
}

func TestToolObserverExcludesAuthenticationTraces(t *testing.T) {
	// Given: authentication already collected an upstream trace on this HTTP request.
	ctx, authentication := withTraces(t.Context())
	authentication.ids = []string{"auth-trace"}
	var logs bytes.Buffer
	observer := &callObserver{active: make(map[[32]byte]int), metrics: newMetrics(),
		logger: slog.New(slog.NewJSONHandler(&logs, nil)), now: time.Now}
	handler := observer.middleware(callIdentity{})(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		traces, ok := ctx.Value(traceKey{}).(*callTraces)
		require.True(t, ok)
		traces.mu.Lock()
		traces.ids = append(traces.ids, "tool-trace")
		traces.mu.Unlock()
		return &mcp.CallToolResult{}, nil
	})
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_list"}}
	// When.
	_, err := handler(ctx, "tools/call", request)
	// Then.
	require.NoError(t, err)
	require.Contains(t, logs.String(), `"trace_ids":["tool-trace"]`)
	require.NotContains(t, logs.String(), "auth-trace")
	require.Equal(t, []string{"auth-trace"}, authentication.snapshot())
}

func TestCredentialLimitRejectsThirtyThirdCallAndReleasesOnCompletion(t *testing.T) {
	// Given.
	observer := &callObserver{
		active: make(map[[32]byte]int), metrics: newMetrics(),
		logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), now: time.Now,
	}
	entered := make(chan struct{}, 32)
	finish := make(chan struct{})
	done := make(chan struct{}, 32)
	handler := observer.middleware(callIdentity{})(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		entered <- struct{}{}
		<-finish
		return &mcp.CallToolResult{}, nil
	})
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_list"}}
	for range 32 {
		go func() {
			defer func() { done <- struct{}{} }()
			_, err := handler(t.Context(), "tools/call", request)
			if err != nil {
				t.Error(err)
			}
		}()
	}
	for range 32 {
		<-entered
	}
	// When.
	result, err := handler(t.Context(), "tools/call", request)
	close(finish)
	for range 32 {
		<-done
	}
	// Then.
	require.NoError(t, err)
	call, ok := result.(*mcp.CallToolResult)
	require.True(t, ok)
	require.True(t, call.IsError)
	require.Equal(t, "RATE_LIMITED", call.Meta["com.daytona/error_code"])
	require.Empty(t, observer.active)
	require.Contains(t, observer.metrics.text(), `outcome="error"`)
}

func TestMetricsUsesPrometheusHistogramAndFixedLabels(t *testing.T) {
	// Given.
	metrics := newMetrics()
	metrics.call(callLabels{"sandbox_list", "success", "codex"}, 250*time.Millisecond)
	metrics.check("api_key", "success")
	metrics.cache("api_key", true)
	recorder := httptest.NewRecorder()
	// When.
	metrics.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	// Then.
	require.Equal(t, "text/plain; version=0.0.4; charset=utf-8", recorder.Header().Get("Content-Type"))
	for _, line := range []string{
		`daytona_mcp_tool_duration_seconds_bucket{tool="sandbox_list",outcome="success",client="codex",le="0.1"} 0`,
		`daytona_mcp_tool_duration_seconds_bucket{tool="sandbox_list",outcome="success",client="codex",le="0.5"} 1`,
		`daytona_mcp_tool_duration_seconds_sum{tool="sandbox_list",outcome="success",client="codex"} 0.25`,
		`daytona_mcp_cache_requests_total{cache="api_key",result="hit"} 1`,
	} {
		require.True(t, strings.Contains(recorder.Body.String(), line), line)
	}
}
