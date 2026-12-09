// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestErrorResultUsesGenericRetryWhenHeaderIsInvalid(t *testing.T) {
	for _, header := range []string{"+Inf", "Inf", "Infinity", "NaN", "-Inf", "-1", "invalid"} {
		t.Run(header, func(t *testing.T) {
			// Given.
			resp := &http.Response{StatusCode: http.StatusTooManyRequests,
				Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {header}},
				Body:   io.NopCloser(strings.NewReader(`{"code":"RATE_LIMITED","message":"busy"}`))}
			defer resp.Body.Close()
			// When.
			result := errorResult(upstreamError(resp, apiRequest{}))
			// Then.
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.Equal(t, "RATE_LIMITED: Daytona is busy; retry shortly", text.Text)
		})
	}
}
