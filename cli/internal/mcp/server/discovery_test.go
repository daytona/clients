// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestOutputEnvelopeDiscoveryRetainsNestedResultValidation(t *testing.T) {
	// Given: a typed handler whose output violates its full nested schema.
	s := mcp.NewServer(&mcp.Implementation{Name: "envelope-test", Version: "1"}, nil)
	schema := &jsonschema.Schema{Type: "object", Required: []string{"items"},
		Properties: map[string]*jsonschema.Schema{
			"items": {Type: "array", Items: &jsonschema.Schema{Type: "object", Required: []string{"id"},
				Properties: map[string]*jsonschema.Schema{"id": {Type: "string"}}}},
		}}
	mcp.AddTool(s, &mcp.Tool{Name: "sandbox_create", OutputSchema: schema},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string][]int, error) {
			return nil, map[string][]int{"items": {1}}, nil
		})
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if listed, ok := result.(*mcp.ListToolsResult); ok && err == nil {
				return discoveryTools(listed), nil
			}
			return result, err
		}
	})
	client := modeClient(t, s)
	list, err := client.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, list.Tools, 1)

	// When: discovery has already returned the concise envelope.
	_, err = client.CallTool(t.Context(), &mcp.CallToolParams{Name: "sandbox_create", Arguments: struct{}{}})

	// Then: the full internal nested schema still refuses the malformed output.
	require.Error(t, err)
	require.Equal(t, "object", schema.Properties["items"].Items.Type)
}
