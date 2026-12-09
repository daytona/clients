// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// OneSandboxResult removes recovery steps that need unlisted project tools.
// Results belong to one request, so their content can be adjusted in place.
func OneSandboxResult(result *mcp.CallToolResult) *mcp.CallToolResult {
	if result.IsError {
		for _, content := range result.Content {
			if text, ok := content.(*mcp.TextContent); ok {
				text.Text = strings.NewReplacer(
					"; call sandbox_list to see the sandboxes you can use", "",
					"delete unused sandboxes (sandbox_list, sandbox_delete) or ask", "ask",
				).Replace(text.Text)
			}
		}
	}
	return result
}
