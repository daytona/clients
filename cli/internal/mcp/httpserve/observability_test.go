// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		{first, "4bf92f3577b34da6a3ce929d0e0e4736"}, {second, "00f067aa0ba902b7a3ce929d0e0e4736"},
		{first, "4bf92f3577b34da6a3ce929d0e0e4736"}, {first, strings.Repeat("a", 65)},
	} {
		req, err := http.NewRequestWithContext(input.ctx, http.MethodGet, upstream.URL+"?id="+input.id, nil)
		require.NoError(t, err)
		response, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}
	// Then.
	require.Equal(t, []string{"4bf92f3577b34da6a3ce929d0e0e4736"}, traces.snapshot())
	require.Equal(t, []string{"00f067aa0ba902b7a3ce929d0e0e4736"}, other.snapshot())
}

func TestToolCallLogNeverHoldsACredentialAnUpstreamEchoes(t *testing.T) {
	// Given: upstreams that echo credentials as their trace ID, and one that
	// sends an ordinary trace ID.
	// Built at run time, so the secret scan does not read them as credentials.
	hexBearer := strings.Repeat("0123456789abcdef", 3)
	echoes := []string{"dtn" + "_fixture", "eyJ" + "hbGciOiJSUzI1NiJ9.e30.c2lnbmF0dXJl", hexBearer, "4bf92f3577b34da6a3ce929d0e0e4736"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Daytona-Trace-ID", r.URL.Query().Get("id"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	client := upstream.Client()
	client.Transport = TraceTransport{Base: client.Transport}
	var logs bytes.Buffer
	observer := &callObserver{active: make(map[[32]byte]int), metrics: newMetrics(),
		logger: slog.New(slog.NewJSONHandler(&logs, nil)), now: time.Now}
	handler := observer.middleware(callIdentity{})(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		for _, id := range echoes {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL+"?id="+url.QueryEscape(id), nil)
			require.NoError(t, err)
			// The hex-shaped credential is this request's own bearer.
			req.Header.Set("Authorization", "Bearer "+hexBearer)
			response, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
		}
		return &mcp.CallToolResult{}, nil
	})
	// When.
	_, err := handler(t.Context(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_list"}})
	// Then: only the trace ID reaches the log.
	require.NoError(t, err)
	require.Contains(t, logs.String(), `"trace_ids":["4bf92f3577b34da6a3ce929d0e0e4736"]`)
	require.NotContains(t, logs.String(), echoes[0])
	require.NotContains(t, logs.String(), "eyJ")
	require.NotContains(t, logs.String(), hexBearer)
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

func TestCallOutcomeGivesAToolFailureABoundedCode(t *testing.T) {
	failure := func(meta mcp.Meta) *mcp.CallToolResult { return &mcp.CallToolResult{IsError: true, Meta: meta} }
	for name, tc := range map[string]struct {
		result *mcp.CallToolResult
		code   string
	}{
		"coded":         {failure(mcp.Meta{"com.daytona/error_code": "NOT_FOUND"}), "NOT_FOUND"},
		"no code":       {failure(nil), "UNKNOWN"},
		"empty code":    {failure(mcp.Meta{"com.daytona/error_code": ""}), "UNKNOWN"},
		"not a code":    {failure(mcp.Meta{"com.daytona/error_code": "lower-case"}), "UNKNOWN"},
		"too long code": {failure(mcp.Meta{"com.daytona/error_code": strings.Repeat("A", 129)}), "UNKNOWN"},
	} {
		t.Run(name, func(t *testing.T) {
			// When.
			outcome, code := callOutcome(tc.result, nil)
			// Then.
			require.Equal(t, "error", outcome)
			require.Equal(t, tc.code, code)
		})
	}
}

func TestCallOutcomeTellsATimeoutFromACancellation(t *testing.T) {
	for name, tc := range map[string]struct {
		err           error
		outcome, code string
	}{
		"deadline":         {context.DeadlineExceeded, "error", "REQUEST_TIMEOUT"},
		"wrapped deadline": {fmt.Errorf("call: %w", context.DeadlineExceeded), "error", "REQUEST_TIMEOUT"},
		"cancelled":        {context.Canceled, "cancelled", "REQUEST_CANCELLED"},
	} {
		t.Run(name, func(t *testing.T) {
			// When.
			outcome, code := callOutcome(nil, tc.err)
			// Then.
			require.Equal(t, tc.outcome, outcome)
			require.Equal(t, tc.code, code)
		})
	}
}
