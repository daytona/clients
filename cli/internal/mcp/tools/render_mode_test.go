// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestOneSandboxErrorsDoNotRouteToUnlistedProjectTools(t *testing.T) {
	for _, cause := range []*api.APIError{
		{Status: http.StatusNotFound, Code: "NOT_FOUND", Path: "/sandboxes/s1"},
		{Status: http.StatusTooManyRequests, Code: "LIMIT_EXCEEDED", Body: map[string]any{"limit": "max_sandboxes"}},
	} {
		t.Run(cause.Code, func(t *testing.T) {
			// Given.
			result := ErrorResult(cause)
			// When.
			result = OneSandboxResult(result)
			// Then: only the routing-bearing tool names are checked, not prose.
			require.Equal(t, cause.Code, result.Meta["com.daytona/error_code"])
			for _, content := range result.Content {
				if text, ok := content.(*mcp.TextContent); ok {
					require.NotContains(t, text.Text, "sandbox_list")
					require.NotContains(t, text.Text, "sandbox_delete")
				}
			}
		})
	}
}
