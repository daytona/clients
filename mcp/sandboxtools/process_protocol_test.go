// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func processSession(t *testing.T, daemon *sandboxtest.Daemon) *mcp.ClientSession {
	t.Helper()
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	server := mcp.NewServer(&mcp.Implementation{Name: "process-test", Version: "test"}, nil)
	require.NoError(t, sandboxtools.Register(server, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		callCtx, cancel := context.WithTimeout(ctx, sandboxtools.CallDeadline(
			request.Params.Name, request.Params.Arguments, request.Params.GetProgressToken() != nil,
		))
		defer cancel()
		result := sandboxtools.Run(callCtx, state, sandboxtools.Env{
			SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux,
			Grant: sandboxtools.Grant{Exec: true, FS: true}, Hold: sandboxtools.HoldOn,
		}, request.Params.Name, request.Params.Arguments, sandboxtools.ProgressFor(request, nil))
		t.Cleanup(result.Release)
		return result.Tool, nil
	}, false))
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, serverSession.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "process-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	return session
}

func TestProcessToolsExecuteThroughRegisteredMCPSurface(t *testing.T) {
	for _, tc := range []struct {
		tool       string
		args       json.RawMessage
		structured bool
	}{
		{"sandbox_exec", json.RawMessage(`{"command":"build","wait_seconds":0}`), false},
		{"sandbox_process_list", json.RawMessage(`{}`), true},
		{"sandbox_process_logs", json.RawMessage(`{"process_id":"target"}`), false},
		{"sandbox_process_kill", json.RawMessage(`{"process_id":"target"}`), true},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutProcess(sandboxtest.Process{ID: "target", State: "terminal", Reason: "exited"})
			session := processSession(t, daemon)
			// When
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			// Then
			require.NoError(t, err)
			require.False(t, result.IsError)
			require.Len(t, result.Content, 1)
			require.Equal(t, tc.structured, result.StructuredContent != nil)
			if tc.structured {
				block, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				var textValue, structuredValue any // Wire-shape comparison, not domain data.
				require.NoError(t, json.Unmarshal([]byte(block.Text), &textValue))
				raw, marshalErr := json.Marshal(result.StructuredContent)
				require.NoError(t, marshalErr)
				require.NoError(t, json.Unmarshal(raw, &structuredValue))
				require.Equal(t, textValue, structuredValue)
			}
		})
	}
}

func TestProcessProtocolRejectsInvalidCursorBeforeDaemonRequest(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	session := processSession(t, daemon)
	// When
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "sandbox_process_logs", Arguments: map[string]string{"process_id": "target", "cursor": "foreign"},
	})
	// Then
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Equal(t, "BAD_REQUEST", result.Meta["com.daytona/error_code"])
	require.Empty(t, daemon.Requests())
}
