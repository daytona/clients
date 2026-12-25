// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeSearchRanksIntentFirst(t *testing.T) {
	for _, tc := range []struct{ query, operation string }{
		{"extend a sandbox's lifetime", "update_sandbox_lifecycle_policy"},
		{"make a port public", "set_sandbox_port"},
		{"list images", "search_images"},
		{"mount a volume", "create_sandbox"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			// Given
			session := runtimeSession(t, &runtimeDeps{kind: "api_key"})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
				Arguments: map[string]any{"query": tc.query, "limit": 1}})
			// Then
			require.False(t, result.IsError)
			output := runtimeDecode[SearchOutput](t, result.StructuredContent)
			require.Len(t, output.Operations, 1)
			require.Equal(t, tc.operation, output.Operations[0].Operation)
		})
	}
}

func TestRuntimeSearchFiltersCredential(t *testing.T) {
	for _, kind := range []string{"api_key", "oauth", "profile"} {
		t.Run(kind, func(t *testing.T) {
			// Given
			session := runtimeSession(t, &runtimeDeps{kind: kind})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
				Arguments: map[string]any{"query": "get current api key", "limit": 10}})
			// Then
			require.False(t, result.IsError)
			output := runtimeDecode[SearchOutput](t, result.StructuredContent)
			found := false
			for _, operation := range output.Operations {
				found = found || operation.Operation == "get_current_api_key"
			}
			require.Equal(t, kind == "api_key", found)
		})
	}
}

func TestRuntimeReadRefusesAPIKeyOnlyOperationForSignIn(t *testing.T) {
	for _, kind := range []string{"oauth", "profile"} {
		t.Run(kind, func(t *testing.T) {
			// Given
			deps := &runtimeDeps{kind: kind}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": "get_current_api_key"}})
			// Then
			runtimeError(t, result, "BAD_REQUEST")
			require.Zero(t, deps.apiCalls.Load())
		})
	}
}

func TestRuntimeToolsListStableAnnotations(t *testing.T) {
	for _, writes := range []bool{false, true} {
		t.Run(map[bool]string{false: "read_only", true: "writes"}[writes], func(t *testing.T) {
			// Given
			session := runtimeSession(t, &runtimeDeps{kind: "api_key", writes: writes})
			// When
			result, err := session.ListTools(t.Context(), nil)
			// Then
			require.NoError(t, err)
			expected := []string{"daytona_api_search", "daytona_api_read"}
			if writes {
				expected = append(expected, "daytona_api_write")
			}
			var names []string
			for _, tool := range result.Tools {
				names = append(names, tool.Name)
				write := tool.Name == "daytona_api_write"
				require.NotNil(t, tool.Annotations)
				require.Equal(t, !write, tool.Annotations.ReadOnlyHint)
				require.NotNil(t, tool.Annotations.DestructiveHint)
				require.Equal(t, write, *tool.Annotations.DestructiveHint)
				require.False(t, tool.Annotations.IdempotentHint)
				require.NotNil(t, tool.Annotations.OpenWorldHint)
				require.Equal(t, write, *tool.Annotations.OpenWorldHint)
			}
			require.ElementsMatch(t, expected, names)
		})
	}
}

func TestRuntimeSearchMarksUnavailableWrite(t *testing.T) {
	// Given
	session := runtimeSession(t, &runtimeDeps{kind: "api_key"})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
		Arguments: map[string]any{"query": "mount a volume", "limit": 1}})
	// Then
	require.False(t, result.IsError)
	output := runtimeDecode[SearchOutput](t, result.StructuredContent)
	require.Len(t, output.Operations, 1)
	require.Equal(t, "daytona_api_write", output.Operations[0].Tool)
	require.False(t, output.Operations[0].Available)
}

func TestRuntimeRefusesExcludedOperationsBeforeDependencies(t *testing.T) {
	for _, tc := range []struct{ operation, pointer string }{
		{"delete_sandbox", "sandbox_delete"},
		{"get_sandbox_usage", "retired"},
		{"list_sandboxes", "sandbox_list"},
		{"search_sandboxes", "sandbox_list"},
		{"create_reservation", "daytona reservation create"},
		{"create_reservations_bulk", "daytona reservation create"},
		{"create_reservation_renewal", "daytona reservation create"},
		{"mint_sandbox_access_token", ""},
		{"create_sandbox_preview_url", ""},
		{"create_sandbox_signed_preview_url", ""},
		{"sign_sandbox_file_url", ""},
		{"mint_sandbox_event_ticket", ""},
		{"set_secret", ""},
		{"set_registry", ""},
		{"create_build_context_upload", ""},
		{"complete_build_context_upload", ""},
		{"unknown_operation", "daytona_api_search"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			// Given
			deps := &runtimeDeps{kind: "api_key", writes: true}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": tc.operation}})
			// Then
			code := "UNSUPPORTED_OPERATION"
			if tc.operation == "unknown_operation" {
				code = "BAD_REQUEST"
			}
			message := runtimeError(t, result, code)
			if tc.pointer != "" {
				require.Contains(t, message, tc.pointer)
			}
			require.Zero(t, deps.apiCalls.Load())
			require.Zero(t, deps.resolveCalls.Load())
			require.Zero(t, deps.limitCalls.Load())
		})
	}
}

func TestRuntimeRefusesOperationOnWrongTool(t *testing.T) {
	for _, tc := range []struct{ tool, operation, pointer string }{
		{"daytona_api_read", "create_sandbox", "daytona_api_write"},
		{"daytona_api_write", "list_images", "daytona_api_read"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Given
			deps := &runtimeDeps{kind: "api_key", writes: true}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: tc.tool,
				Arguments: map[string]any{"operation": tc.operation}})
			// Then
			require.Contains(t, runtimeError(t, result, "BAD_REQUEST"), tc.pointer)
			require.Zero(t, deps.apiCalls.Load())
			require.Zero(t, deps.resolveCalls.Load())
		})
	}
}
