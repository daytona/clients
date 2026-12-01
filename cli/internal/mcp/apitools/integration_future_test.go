// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func runtimeFixtureSession(t *testing.T, e executor, budget time.Duration) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "contract-fixture", Version: "1"}, nil)
	register(server, tool("daytona_api_read", "Read fixture", true),
		func(ctx context.Context, req *mcp.CallToolRequest, in ReadInput) (*mcp.CallToolResult, Response, error) {
			ctx, cancel := context.WithTimeout(ctx, budget)
			defer cancel()
			return e.read(ctx, req, in)
		})
	register(server, tool("daytona_api_write", "Write fixture", false),
		func(ctx context.Context, req *mcp.CallToolRequest, in WriteInput) (*mcp.CallToolResult, Response, error) {
			ctx, cancel := context.WithTimeout(ctx, budget)
			defer cancel()
			return e.write(ctx, req, in)
		})
	return connectRuntimeServer(t, server)
}

func TestRuntimeFutureGPUCreatesUseTransportPurchaseBoundary(t *testing.T) {
	for _, operation := range []string{"create_gpu_sandbox", "create_gpu_sandbox_from_snapshot"} {
		for _, hosted := range []bool{false, true} {
			t.Run(operation+"/"+strconv.FormatBool(hosted), func(t *testing.T) {
				// Given: a future operation with today's sandbox-create wire contract.
				op, exists := apiindex.Lookup("create_sandbox")
				require.True(t, exists)
				op.ID = operation
				upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
					return runtimeReply{status: 202, body: runtimeCreated}
				})
				deps := &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, hosted: hosted}
				session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{op}}, 45*time.Second)
				// When
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
					Arguments: map[string]any{"operation": operation, "body": map[string]any{}}})
				// Then
				if hosted {
					require.Contains(t, runtimeError(t, result, "UNSUPPORTED_OPERATION"), "daytona mcp")
					require.Empty(t, upstream.requests())
					require.Zero(t, deps.apiCalls.Load())
					require.Zero(t, deps.limitCalls.Load())
					return
				}
				require.False(t, result.IsError)
				requests := upstream.requests()
				require.Len(t, requests, 1)
				body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[0].body))
				require.JSONEq(t, `{"timeout_seconds":14400,"on_timeout":"delete","idle_expiry_seconds":1800,"on_idle_timeout":"delete"}`,
					string(body["lifecycle_policy"]))
			})
		}
	}
}

func TestRuntimeFutureRequiredIdempotencyHeaderIsFreshPerCall(t *testing.T) {
	// Given: the published create contract plus a newly required header.
	op, exists := apiindex.Lookup("create_sandbox")
	require.True(t, exists)
	op.ID = "create_header_fixture"
	op.Parameters = append(append([]apiindex.Parameter(nil), op.Parameters...), apiindex.Parameter{
		Name: "Idempotency-Key", In: "header", Required: true, Schema: &apiindex.Schema{Type: "string"},
	})
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	deps := &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true}
	session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{op}}, 45*time.Second)
	// When: two independent calls, not a replay.
	for range 2 {
		result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
			Arguments: map[string]any{"operation": op.ID, "body": map[string]any{}}})
		require.False(t, result.IsError)
	}
	// Then
	requests := upstream.requests()
	require.Len(t, requests, 2)
	first := requests[0].request.Header.Get("Idempotency-Key")
	second := requests[1].request.Header.Get("Idempotency-Key")
	_, err := uuid.Parse(first)
	require.NoError(t, err)
	_, err = uuid.Parse(second)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}

func TestRuntimeServerWaitClampsToRemainingContextReserve(t *testing.T) {
	// Given
	op, exists := apiindex.Lookup("get_image")
	require.True(t, exists)
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 404, body: `{"code":"NOT_FOUND","message":"missing","source":"DAYTONA_API"}`}
	})
	deps := &runtimeDeps{home: upstream.client(), kind: "api_key"}
	session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{op}}, 8*time.Second)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": "get_image", "path_params": map[string]string{"id": "img_fixture"},
			"query_params": map[string]any{"wait": "ready", "timeout_ms": 60000}}})
	// Then
	runtimeError(t, result, "NOT_FOUND")
	requests := upstream.requests()
	require.Len(t, requests, 1)
	millis, err := strconv.Atoi(requests[0].request.URL.Query().Get("timeout_ms"))
	require.NoError(t, err)
	require.Positive(t, millis)
	require.LessOrEqual(t, millis, 3000)
}

func TestRuntimeCreateWaitClampsToRemainingContextReserve(t *testing.T) {
	// Given
	op, exists := apiindex.Lookup("create_sandbox")
	require.True(t, exists)
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	deps := &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true}
	session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{op}}, 8*time.Second)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{"wait_seconds": 60}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	var body struct {
		Wait int64 `json:"wait_seconds"`
	}
	require.NoError(t, json.Unmarshal(requests[0].body, &body))
	require.GreaterOrEqual(t, body.Wait, int64(0))
	require.LessOrEqual(t, body.Wait, int64(3))
	require.NotEmpty(t, runtimeDecode[Response](t, result.StructuredContent).Notes)
}

func TestRuntimeCreatePreservesImmediateNegativeWait(t *testing.T) {
	// Given: the contract permits a negative hold, which returns immediately.
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]int{"wait_seconds": -1}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	var body struct {
		Wait int64 `json:"wait_seconds"`
	}
	require.NoError(t, json.Unmarshal(requests[0].body, &body))
	require.Equal(t, int64(-1), body.Wait)
}
