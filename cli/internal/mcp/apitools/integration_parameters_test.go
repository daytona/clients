// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeRefusesUnsafePathParametersBeforeDependencies(t *testing.T) {
	for _, value := range []string{"", " ", "   ", "\u00a0\u2003", ".", "..", "a%b", "a?b", "a#b", "a\nb", "a\x7fb"} {
		t.Run(url.QueryEscape(value), func(t *testing.T) {
			// Given
			deps := &runtimeDeps{kind: "api_key"}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": "get_volume", "path_params": map[string]string{"id": value}}})
			// Then
			require.Contains(t, runtimeError(t, result, "BAD_REQUEST"), "id")
			require.Zero(t, deps.apiCalls.Load())
			require.Zero(t, deps.resolveCalls.Load())
		})
	}
}

func TestRuntimeEscapesScalarPathParameters(t *testing.T) {
	for _, value := range []any{"data space", "数据", "one/two", 42, true} {
		t.Run(url.QueryEscape(fmt.Sprint(value)), func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 404, body: `{"code":"NOT_FOUND","message":"missing","source":"DAYTONA_API"}`}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key"})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": "get_volume", "path_params": map[string]any{"id": value}}})
			// Then
			runtimeError(t, result, "NOT_FOUND")
			requests := upstream.requests()
			require.Len(t, requests, 1)
			text := fmt.Sprint(value)
			require.Equal(t, "/volumes/"+url.PathEscape(text), requests[0].request.URL.EscapedPath())
		})
	}
}

func TestRuntimeRejectsUnknownAndMistypedParameters(t *testing.T) {
	for _, tc := range []struct {
		name, operation, parameter string
		path, query                map[string]any
	}{
		{"unknown_path", "get_volume", "extra", map[string]any{"id": "data", "extra": "x"}, nil},
		{"missing_path", "get_volume", "id", nil, nil},
		{"unknown_query", "list_images", "extra", nil, map[string]any{"extra": 1}},
		{"integer_as_string", "list_images", "limit", nil, map[string]any{"limit": "2"}},
		{"integer_fraction", "list_images", "limit", nil, map[string]any{"limit": 1.5}},
		{"boolean_as_string", "list_images", "anonymous", nil, map[string]any{"anonymous": "true"}},
		{"scalar_as_array", "list_images", "name", nil, map[string]any{"name": []string{"x"}}},
		{"array_as_scalar", "search_images", "status", nil, map[string]any{"status": "ready"}},
		{"array_wrong_item", "search_images", "status", nil, map[string]any{"status": []int{1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			deps := &runtimeDeps{kind: "api_key"}
			session := runtimeSession(t, deps)
			args := map[string]any{"operation": tc.operation}
			if tc.path != nil {
				args["path_params"] = tc.path
			}
			if tc.query != nil {
				args["query_params"] = tc.query
			}
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read", Arguments: args})
			// Then
			require.Contains(t, runtimeError(t, result, "BAD_REQUEST"), tc.parameter)
			require.Zero(t, deps.apiCalls.Load())
			require.Zero(t, deps.resolveCalls.Load())
		})
	}
}

func TestRuntimeSerializesQueryArraysAndScalars(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 200, body: `{"images":[],"total":0,"total_relation":"eq"}`}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key"})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": "search_images", "query_params": map[string]any{
			"status": []string{"ready", "pending"}, "class": []string{"linux", "macos"},
			"anonymous": true, "limit": 7, "q": "data & files",
		}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	require.Equal(t, url.Values{"status": {"ready,pending"}, "class": {"linux,macos"},
		"anonymous": {"true"}, "limit": {"7"}, "q": {"data & files"}}, requests[0].request.URL.Query())
}
