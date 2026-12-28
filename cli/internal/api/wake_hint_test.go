// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHintFor_wakeCapacityRefusal_showsTheServersRetryHint(t *testing.T) {
	for _, tc := range []struct {
		name, path, retryAfter, want string
		body                         map[string]any
	}{
		{"header", "/sandboxes/s1/start", "30", "no capacity is free to start the sandbox right now — retry in 30s", nil},
		{"body seconds", "/sandboxes/s1/resume", "", "no capacity is free to resume the sandbox right now — retry in 1m30s", map[string]any{"retry_after_seconds": float64(90)}},
		{"body milliseconds", "/sandboxes/s1/start", "30", "no capacity is free to start the sandbox right now — retry in 2s", map[string]any{"retryAfterMs": float64(1500)}},
		{"none", "/sandboxes/s1/resume", "", "no capacity is free to resume the sandbox right now — retry shortly", nil},
		{"invalid header", "/sandboxes/s1/start", "soon", "no capacity is free to start the sandbox right now — retry shortly", nil},
		{"rounds up", "/sandboxes/s1/start", "", "no capacity is free to start the sandbox right now — retry in 2s", map[string]any{"retryAfterMs": float64(1200)}},
		{"at least a second", "/sandboxes/s1/start", "0", "no capacity is free to start the sandbox right now — retry in 1s", nil},
		{"beyond int32 seconds", "/sandboxes/s1/start", "", "no capacity is free to start the sandbox right now — retry in 833333h20m0s", map[string]any{"retry_after_seconds": float64(3e9)}},
		{"beyond int32 header", "/sandboxes/s1/resume", "4000000000", "no capacity is free to resume the sandbox right now — retry in 1111111h6m40s", nil},
		{"beyond a duration", "/sandboxes/s1/start", "", "no capacity is free to start the sandbox right now — retry in 2562047h47m16.854775807s", map[string]any{"retry_after_seconds": float64(1e30)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ae := &APIError{Status: http.StatusServiceUnavailable, Method: http.MethodPost, Path: tc.path, RetryAfter: tc.retryAfter, Body: tc.body}
			require.Equal(t, tc.want, hintFor(ae))
		})
	}
	// Other routes keep their own hints.
	require.NotContains(t, hintFor(&APIError{Status: http.StatusServiceUnavailable, Method: http.MethodPost, Path: "/sandboxes/s1/restart", RetryAfter: "30"}), "no capacity")
}

func TestHintFor_tooManyRequests_showsTheServersRetryHint(t *testing.T) {
	for _, tc := range []struct {
		name, code, retryAfter, want string
		body                         map[string]any
	}{
		{"header", "RATE_LIMITED", "30", "rate limited — retry in 30s", nil},
		{"body milliseconds", "RATE_LIMITED", "30", "rate limited — retry in 2s", map[string]any{"retryAfterMs": float64(1500)}},
		{"body seconds", "OVERLOADED", "", "the service is busy — retry in 9s", map[string]any{"retry_after_seconds": float64(9)}},
		{"overloaded header", "OVERLOADED", "4", "the service is busy — retry in 4s", nil},
		{"no code", "", "5", "rate limited — retry in 5s", nil},
		{"none", "RATE_LIMITED", "", "rate limited — retry shortly", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ae := &APIError{Status: http.StatusTooManyRequests, Code: tc.code, RetryAfter: tc.retryAfter, Body: tc.body}
			require.Equal(t, tc.want, hintFor(ae))
		})
	}
}
