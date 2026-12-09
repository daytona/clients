// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeConditionalWriteUsesReadETag(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
		status, etag := 200, `"revision-7"`
		if r.Method == http.MethodPut {
			status, etag = 202, `"revision-8"`
		}
		return runtimeReply{status: status, body: `{"desired_revision":7}`,
			headers: http.Header{"Etag": {etag}}}
	})
	session := runtimeSession(t, &runtimeDeps{regional: upstream.client(), kind: "api_key", writes: true})
	read := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": "get_sandbox_network_policy",
			"path_params": map[string]string{"sandbox_id": "sbx_fixture"}}})
	require.False(t, read.IsError)
	readResponse := runtimeDecode[Response](t, read.StructuredContent)
	require.Equal(t, `"revision-7"`, readResponse.ETag)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "set_sandbox_network_policy", "if_match": readResponse.ETag,
			"path_params": map[string]string{"sandbox_id": "sbx_fixture"}, "body": map[string]bool{"block_all": true}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 2)
	require.Equal(t, `"revision-7"`, requests[1].request.Header.Get("If-Match"))
	require.Equal(t, `"revision-8"`, runtimeDecode[Response](t, result.StructuredContent).ETag)
}

func TestRuntimeConditionalErrorsGiveRecoveryAndKeepCode(t *testing.T) {
	for _, tc := range []struct {
		name, match, code, message string
		status, sends              int
	}{
		{"stale", `"revision-1"`, "STALE_NETWORK_POLICY_REVISION", "the resource changed since you read it; read it again and use the new etag", 412, 1},
		{"upstream_missing", `"revision-1"`, "IF_MATCH_REQUIRED", "pass if_match", 428, 1},
		{"local_missing", "", "IF_MATCH_REQUIRED", "pass if_match", 428, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				data, err := json.Marshal(map[string]string{"code": tc.code, "message": "rejected", "source": "DAYTONA_API"})
				if err != nil {
					t.Error(err)
				}
				return runtimeReply{status: tc.status, body: string(data)}
			})
			session := runtimeSession(t, &runtimeDeps{regional: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "set_sandbox_network_policy", "if_match": tc.match,
					"path_params": map[string]string{"sandbox_id": "sbx_fixture"}, "body": map[string]bool{"block_all": true}}})
			// Then
			require.Contains(t, runtimeError(t, result, tc.code), tc.message)
			require.Len(t, upstream.requests(), tc.sends)
		})
	}
}

func TestRuntimeSandboxOperationUsesResolvedRegionalClient(t *testing.T) {
	// Given
	home := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 200, body: `{"desired_revision":0}`}
	})
	regional := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 200, body: `{"desired_revision":9}`}
	})
	deps := &runtimeDeps{home: home.client(), regional: regional.client(), kind: "api_key"}
	session := runtimeSession(t, deps)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": "get_sandbox_network_policy",
			"path_params": map[string]string{"sandbox_id": "sbx_fixture"}}})
	// Then
	require.False(t, result.IsError)
	require.Empty(t, home.requests())
	require.Len(t, regional.requests(), 1)
	require.Equal(t, int64(1), deps.resolveCalls.Load())
	require.Zero(t, deps.apiCalls.Load())
}

func TestRuntimeWriteDoesNotFollowRedirectOrReplayServerFailure(t *testing.T) {
	for _, status := range []int{302, 307, 500, 502, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given
			target := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: runtimeCreated}
			})
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: status,
					body:    `{"code":"SERVICE_UNAVAILABLE","message":"request failed","source":"DAYTONA_API"}`,
					headers: http.Header{"Location": {target.server.URL + "/sandboxes"}}}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
			// Then
			runtimeError(t, result, "SERVICE_UNAVAILABLE")
			require.Len(t, upstream.requests(), 1)
			require.Empty(t, target.requests())
		})
	}
}
