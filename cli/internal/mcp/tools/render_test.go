// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
)

func TestProjectErrorMapping(t *testing.T) {
	for _, test := range []struct {
		name, code string
		err        error
		tokens     []string
	}{
		{"unauthorized", "UNAUTHORIZED", &api.APIError{Status: 401}, []string{"daytona login", "OAuth"}},
		{"permission body", "FORBIDDEN", &api.APIError{Status: 403, Body: map[string]any{"permission": "write:sandboxes"}}, []string{"write:sandboxes"}},
		{"sandbox missing", "NOT_FOUND", &api.APIError{Status: 404, Path: "/sandboxes/s1"}, []string{"s1", "sandbox_list"}},
		{"delete transition", "SANDBOX_TRANSITION_IN_PROGRESS", &api.APIError{Status: 409, Code: "SANDBOX_TRANSITION_IN_PROGRESS", Method: http.MethodDelete, Message: "fork in progress"}, []string{"fork in progress", "retry"}},
		{"sandbox limit", "LIMIT_EXCEEDED", &api.APIError{Status: 429, Code: "LIMIT_EXCEEDED", Body: map[string]any{"limit": "max_sandboxes"}}, []string{"max_sandboxes", "sandbox_list", "sandbox_delete"}},
		{"image limit", "LIMIT_EXCEEDED", &api.APIError{Status: 429, Code: "LIMIT_EXCEEDED", Body: map[string]any{"limit": "max_images"}}, []string{"max_images", "images"}},
		{"other limit", "LIMIT_EXCEEDED", &api.APIError{Status: 429, Code: "LIMIT_EXCEEDED", Body: map[string]any{"limit": "max_volumes"}}, []string{"max_volumes", "admin"}},
		{"image size", "IMAGE_TOO_LARGE", &api.APIError{Status: 409, Code: "IMAGE_TOO_LARGE", Body: map[string]any{"bytes": float64(2048), "max_bytes": float64(1024)}}, []string{"2048", "1024", "smaller image"}},
		{"retry body", "OVERLOADED", &api.APIError{Status: 429, Code: "OVERLOADED", RetryAfter: "9", Body: map[string]any{"retry_after_seconds": float64(3)}}, []string{"3 seconds"}},
		{"retry header", "RATE_LIMITED", &api.APIError{Status: 429, Code: "RATE_LIMITED", RetryAfter: "7"}, []string{"7 seconds"}},
		{"unknown throttle", "CUSTOM_THROTTLE", &api.APIError{Status: 429, Code: "CUSTOM_THROTTLE", RetryAfter: "11"}, []string{"11 seconds"}},
		{"bare throttle", "TOO_MANY_REQUESTS", &api.APIError{Status: 429, RetryAfter: "13"}, []string{"13 seconds"}},
		{"proxy busy", "SERVICE_UNAVAILABLE", &sandboxtools.OutcomeError{Status: 503, Code: "SERVICE_UNAVAILABLE", Delivery: sandboxtools.NotDelivered}, []string{"retry"}},
		{"proxy unauthorized", "UNAUTHORIZED", &sandboxtools.OutcomeError{Status: 401, Code: "UNAUTHORIZED", Message: "rejected (trace proxy-trace)"}, []string{"daytona login", "proxy-trace"}},
		{"body limit", "PAYLOAD_TOO_LARGE", sandboxtools.ErrBodyLimit, []string{"smaller"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given / When.
			result := ErrorResult(test.err)
			// Then.
			require.True(t, result.IsError)
			require.Equal(t, test.code, result.Meta["com.daytona/error_code"])
			text := result.Content[0].(*mcp.TextContent).Text
			for _, token := range test.tokens {
				require.Contains(t, text, token)
			}
		})
	}
}

func TestProjectErrorBudgetRetainsHintAndTrace(t *testing.T) {
	// Given: the upstream message alone exceeds the error budget.
	err := &api.APIError{Status: 429, Code: "LIMIT_EXCEEDED", Message: strings.Repeat("界", ErrorBudget*2),
		TraceID: "trace-fixture", Body: map[string]any{"limit": "sandboxes"}}
	// When.
	result := ErrorResult(err)
	// Then.
	text := result.Content[0].(*mcp.TextContent).Text
	require.LessOrEqual(t, utf8.RuneCountInString(text), ErrorBudget)
	require.Contains(t, text, "LIMIT_EXCEEDED")
	require.Contains(t, text, "sandbox_delete")
	require.Contains(t, text, "trace-fixture")
}

func TestProjectUnknownErrorDoesNotInventTrustedCode(t *testing.T) {
	// Given.
	err := errors.New("guest-shaped FORBIDDEN")
	// When.
	result := ErrorResult(err)
	// Then.
	require.Empty(t, result.Meta["com.daytona/error_code"])
}

func TestNoteKeepsErrorWithinBudget(t *testing.T) {
	// Given: a maximal error text.
	result := ErrorResult(&ToolError{Code: "BINARY_FILE", Message: strings.Repeat("界", ErrorBudget)})
	// When.
	note(result, "Download it with sandbox_download_url.")
	// Then.
	require.LessOrEqual(t, utf8.RuneCountInString(result.Content[0].(*mcp.TextContent).Text), ErrorBudget)
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "sandbox_download_url")
	require.True(t, result.IsError)
	require.Nil(t, result.StructuredContent)
}

func TestBoundedJSONAccountsForBothRepresentations(t *testing.T) {
	for _, test := range []struct {
		name, text string
		refused    bool
	}{
		{"CJK within", strings.Repeat("界", 19000), false},
		{"CJK over", strings.Repeat("界", 21000), true},
		{"HTML escaped", strings.Repeat("<>&", 2000), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given / When.
			result, _, err := boundedJSON(struct {
				Text string `json:"text"`
			}{Text: test.text})
			// Then.
			require.NoError(t, err)
			if test.refused {
				require.True(t, result.IsError)
				require.Equal(t, "RESULT_TOO_LARGE", result.Meta["com.daytona/error_code"])
			} else {
				require.Nil(t, result)
			}
		})
	}
}
