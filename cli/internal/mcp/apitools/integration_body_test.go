// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeWrite_whenRequiredBodyIsMissing(t *testing.T) {
	// Given
	deps := &runtimeDeps{kind: "api_key", writes: true}
	session := runtimeSession(t, deps)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_image"}})
	// Then: invalid input is refused before credential or API resolution.
	runtimeError(t, result, "BAD_REQUEST")
	require.Zero(t, deps.apiCalls.Load())
	require.Zero(t, deps.resolveCalls.Load())
}

func TestRuntimeSearch_whenRequestBodyIsRequired(t *testing.T) {
	// Given
	session := runtimeSession(t, &runtimeDeps{kind: "api_key"})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
		Arguments: map[string]any{"query": "create image", "limit": 10}})
	// Then: clients can distinguish required bodies from optional ones.
	require.False(t, result.IsError)
	output := runtimeDecode[struct {
		Operations []struct {
			ID       string `json:"operation"`
			Required bool   `json:"request_body_required"`
		} `json:"operations"`
	}](t, result.StructuredContent)
	for _, op := range output.Operations {
		if op.ID == "create_image" {
			require.True(t, op.Required)
			return
		}
	}
	t.Fatal("create_image absent")
}
