// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeSandboxCreatesSendFreshIdempotencyKeyPerCall(t *testing.T) {
	for _, tc := range []struct {
		operation string
		path      map[string]string
		body      string
		reply     string
	}{
		{"create_sandbox", nil, `{"region_id":"us"}`, runtimeCreated},
		{"create_sandbox_from_snapshot", nil, `{"snapshot":"after-setup"}`, runtimeCreated},
		{"create_macos_sandbox", nil, `{"image":"base-macos","reservation":"res_fixture"}`, runtimeCreated},
		{"create_gpu_sandbox", nil, `{"image":"cuda","gpu":1}`, runtimeCreated},
		{"fork_sandbox", map[string]string{"sandbox_id": "sbx_source"}, `{}`,
			`{"id":"sbx_fork","forked_from":"sbx_source","status":"pending","toolbox_proxy_url":"https://tools.example.test"}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: tc.reply}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), regional: upstream.client(), kind: "api_key", writes: true})
			arguments := map[string]any{"operation": tc.operation, "body": json.RawMessage(tc.body)}
			if tc.path != nil {
				arguments["path_params"] = tc.path
			}
			// When: two independent calls.
			for range 2 {
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write", Arguments: arguments})
				require.False(t, result.IsError, "%v", result.Content)
			}
			// Then
			requests := upstream.requests()
			require.Len(t, requests, 2)
			first := requests[0].request.Header.Get("Idempotency-Key")
			second := requests[1].request.Header.Get("Idempotency-Key")
			_, err := uuid.Parse(first)
			require.NoError(t, err, "key %q", first)
			_, err = uuid.Parse(second)
			require.NoError(t, err, "key %q", second)
			require.NotEqual(t, first, second)
		})
	}
}

func TestRuntimeCreateNullBodyIdempotencyKeyGetsHeader(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When: null is no key to the platform.
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": json.RawMessage(`{"idempotency_key":null}`)}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	_, err := uuid.Parse(requests[0].request.Header.Get("Idempotency-Key"))
	require.NoError(t, err)
}

func TestHintedToolErrorNamesKeyOnce(t *testing.T) {
	// Given: a transport failure after the create was sent.
	call := apiRequest{createKey: true, sent: true, idempotencyKey: "fixture-key"}
	cause := &toolError{Code: "CONNECTION_ERROR", Message: "API request failed"}
	// When
	result := errorResult(&hintedError{err: cause, hint: call.retryKeyHint(cause)})
	// Then
	text, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Equal(t, "CONNECTION_ERROR", result.Meta["com.daytona/error_code"])
	require.Equal(t, 1, strings.Count(text.Text, `"fixture-key"`), text.Text)
}

func TestRuntimeCreateKeepsBodyIdempotencyKey(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{"idempotency_key": "mine"}}})
	// Then: the body's key alone, so the header can never disagree with it.
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	require.Empty(t, requests[0].request.Header.Values("Idempotency-Key"))
	body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[0].body))
	require.JSONEq(t, `"mine"`, string(body["idempotency_key"]))
}

func TestRuntimeCreateLifetimeFallbackSendsNewIdempotencyKey(t *testing.T) {
	// Given
	calls := 0
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		calls++
		if calls == 1 {
			return runtimeReply{status: 400, body: `{"code":"BAD_REQUEST","message":"timeout_seconds exceeds organization maximum","source":"DAYTONA_API"}`}
		}
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 2)
	// The changed request gets its own key: the refused one created nothing,
	// and the platform binds a key to one request.
	first := requests[0].request.Header.Get("Idempotency-Key")
	second := requests[1].request.Header.Get("Idempotency-Key")
	_, err := uuid.Parse(first)
	require.NoError(t, err, "key %q", first)
	_, err = uuid.Parse(second)
	require.NoError(t, err, "key %q", second)
	require.NotEqual(t, first, second)
}

func TestRuntimeCreateFailureNamesKeyOnlyWhenCreateMayExist(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		hinted bool
	}{
		{"server_error", 503, true},
		{"request_timeout", 408, true},
		{"refused", 409, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: tc.status, body: `{"code":"FIXTURE","message":"failed","source":"DAYTONA_API"}`}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
			// Then
			require.True(t, result.IsError)
			requests := upstream.requests()
			require.Len(t, requests, 1)
			key := requests[0].request.Header.Get("Idempotency-Key")
			text := runtimeError(t, result, "FIXTURE")
			require.Equal(t, tc.hinted, strings.Contains(text, `idempotency_key "`+key+`"`), text)
		})
	}
}
