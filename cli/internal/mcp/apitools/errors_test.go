// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestErrorResult_whenAPIRejectsOperation(t *testing.T) {
	cases := []struct {
		status  int
		code    string
		path    string
		message string
		hint    string
	}{
		{401, "UNAUTHORIZED", "/images", "expired", "daytona login"},
		{403, "FORBIDDEN", "/images", "requires write:images", "write:images"},
		{404, "NOT_FOUND", "/sandboxes/missing", "sandbox missing was not found", "sandbox_list"},
		{412, "STALE_NETWORK_POLICY_REVISION", "/sandboxes/id/network-policy", "stale", "read it again and use the new etag"},
		{428, "IF_MATCH_REQUIRED", "/sandboxes/id/network-policy", "missing", "pass if_match"},
		{429, "LIMIT_EXCEEDED", "/sandboxes", "max sandboxes", "sandbox_delete"},
		{429, "LIMIT_EXCEEDED", "/images", "max images", "delete unused images"},
		{429, "LIMIT_EXCEEDED", "/volumes", "max volumes", "admin"},
		{409, "IMAGE_TOO_LARGE", "/images", "size 100 exceeds maximum 50", "smaller image"},
		{429, "RATE_LIMITED", "/images", "slow down", "retry after 7 seconds"},
		{429, "OVERLOADED", "/images", "busy", "retry after 7 seconds"},
		{503, "SERVICE_UNAVAILABLE", "/images", "busy", "retry after 7 seconds"},
		{409, "SANDBOX_TRANSITION_IN_PROGRESS", "/sandboxes/id", "transition is in progress", "retry the delete later"},
	}
	for _, tc := range cases {
		t.Run(tc.code+tc.path, func(t *testing.T) {
			// Given
			limit := ""
			if tc.path == "/images" {
				limit = "max_images"
			}
			err := &upstreamFailure{apiError: &api.APIError{Status: tc.status, Code: tc.code,
				Path: tc.path, Method: http.MethodDelete, Message: tc.message, TraceID: "trace-fixture"},
				retryAfter: "7", limit: limit}

			// When
			result := errorResult(err)

			// Then
			require.True(t, result.IsError)
			require.Equal(t, tc.code, result.Meta["com.daytona/error_code"])
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.Contains(t, text.Text, tc.hint)
			require.Contains(t, text.Text, "trace-fixture")
		})
	}
}

func TestErrorResult_whenProseExceedsBudget(t *testing.T) {
	// Given
	err := &api.APIError{Status: 400, Code: "BAD_REQUEST", Message: strings.Repeat("界", 30000), TraceID: "keep-trace"}

	// When
	result := errorResult(err)

	// Then
	text, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.LessOrEqual(t, utf8.RuneCountInString(text.Text), 10000)
	require.Contains(t, text.Text, "keep-trace")
}

func TestErrorResult_whenCallEnds(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{context.Canceled, "REQUEST_CANCELLED"},
		{context.DeadlineExceeded, "REQUEST_TIMEOUT"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given / When
			result := errorResult(tc.err)
			// Then
			require.Equal(t, tc.code, result.Meta["com.daytona/error_code"])
		})
	}
}

func TestUpstreamError_whenEnvelopeHasRetryHint(t *testing.T) {
	// Given
	resp := &http.Response{StatusCode: 429,
		Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"13"}, "X-Daytona-Trace-Id": {"header-trace"}},
		Body:   io.NopCloser(strings.NewReader(`{"code":"RATE_LIMITED","message":"busy","retry_after_seconds":4,"trace_id":"body-trace"}`))}
	defer resp.Body.Close()

	// When
	err := upstreamError(resp, apiRequest{})

	// Then
	var failure *upstreamFailure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "4", failure.retryAfter)
	require.Equal(t, "header-trace", failure.apiError.TraceID)
}

func TestUpstreamError_whenBodyContainsUndeclaredCredentials(t *testing.T) {
	// Given
	body, err := json.Marshal(map[string]string{"code": "BAD_REQUEST", "message": "invalid", "api_token": "credential-fixture"})
	require.NoError(t, err)
	resp := &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}
	defer resp.Body.Close()

	// When
	result := errorResult(upstreamError(resp, apiRequest{}))

	// Then
	wire, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "credential-fixture")
}

func TestUpstreamError_whenBodyIsNotJSON(t *testing.T) {
	// Given
	resp := &http.Response{StatusCode: 502, Header: http.Header{"Content-Type": {"text/plain"}}, Body: io.NopCloser(strings.NewReader("private gateway text"))}
	defer resp.Body.Close()
	// When
	err := upstreamError(resp, apiRequest{})
	// Then
	var ae *api.APIError
	require.True(t, errors.As(err, &ae))
	require.Equal(t, "Bad Gateway", ae.Message)
}

func TestErrorResult_whenRetryAfterIsHTTPDate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  string
	}{
		{"future", 7 * time.Second, "retry after 7 seconds"},
		{"past", -time.Second, "retry after 0 seconds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				err := &upstreamFailure{apiError: &api.APIError{Status: 429, Code: "RATE_LIMITED"},
					retryAfter: time.Now().Add(tc.delay).UTC().Format(http.TimeFormat)}
				// When
				result := errorResult(err)
				// Then: callers receive the actual remaining retry delay.
				text, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				require.Contains(t, text.Text, tc.want)
			})
		})
	}
}

func TestErrorResult_whenDeleteConflicts(t *testing.T) {
	for _, tc := range []struct {
		code  string
		retry bool
	}{
		{"CONFLICT", false},
		{"SANDBOX_TRANSITION_IN_PROGRESS", true},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given
			err := &api.APIError{Status: http.StatusConflict, Method: http.MethodDelete,
				Path: "/sandboxes/id", Code: tc.code, Message: "delete refused"}
			// When
			result := errorResult(err)
			// Then: only a transient transition conflict recommends repeating a delete.
			require.Equal(t, tc.code, result.Meta["com.daytona/error_code"])
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			if tc.retry {
				require.Contains(t, text.Text, "retry the delete later")
			} else {
				require.NotContains(t, text.Text, "retry")
			}
		})
	}
}
