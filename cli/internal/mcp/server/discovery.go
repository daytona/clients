// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Project-tool discovery describes output envelopes, not the full nested API
// models. AddTool retains its complete derived schema for output validation.
// Inputs and the shared module's published definitions remain unchanged.
func discoveryTools(list *mcp.ListToolsResult) *mcp.ListToolsResult {
	out := *list
	out.Tools = make([]*mcp.Tool, 0, len(list.Tools))
	for _, tool := range list.Tools {
		switch tool.Name {
		case "sandbox_create", "sandbox_list", "sandbox_delete",
			"sandbox_preview_url", "sandbox_upload_url", "sandbox_download_url",
			"daytona_api_search", "daytona_api_read", "daytona_api_write":
			if schema, ok := tool.OutputSchema.(*jsonschema.Schema); ok {
				envelope := &jsonschema.Schema{Type: schema.Type, Required: schema.Required}
				copy := *tool
				copy.OutputSchema = envelope
				out.Tools = append(out.Tools, &copy)
				continue
			}
		}
		out.Tools = append(out.Tools, tool)
	}
	return &out
}
