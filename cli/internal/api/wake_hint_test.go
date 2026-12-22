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
	} {
		t.Run(tc.name, func(t *testing.T) {
			ae := &APIError{Status: http.StatusServiceUnavailable, Method: http.MethodPost, Path: tc.path, RetryAfter: tc.retryAfter, Body: tc.body}
			require.Equal(t, tc.want, hintFor(ae))
		})
	}
	// Other routes keep their own hints.
	require.NotContains(t, hintFor(&APIError{Status: http.StatusServiceUnavailable, Method: http.MethodPost, Path: "/sandboxes/s1/restart", RetryAfter: "30"}), "no capacity")
}
