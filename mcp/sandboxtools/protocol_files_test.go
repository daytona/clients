// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func fileSession(t *testing.T, daemon *sandboxtest.Daemon) *mcp.ClientSession {
	t.Helper()
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	server := mcp.NewServer(&mcp.Implementation{Name: "file-test", Version: "test"}, &mcp.ServerOptions{
		SetCacheable: func(_ context.Context, _ mcp.Request, cache *mcp.Cacheable) {
			cache.CacheScope, cache.TTLMs = "private", 60000
		},
	})
	for _, tool := range sandboxtools.Definitions(false) {
		if !sandboxtools.ToolNeeds(tool.Name).FS {
			continue
		}
		server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			callCtx, cancel := context.WithTimeout(ctx, sandboxtools.CallDeadline(req.Params.Name, req.Params.Arguments, false))
			defer cancel()
			result := sandboxtools.Run(callCtx, state, sandboxtools.Env{
				SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux, Grant: sandboxtools.Grant{FS: true},
			}, req.Params.Name, req.Params.Arguments, nil)
			// The tests below produce no images. Release still models caller ownership.
			t.Cleanup(result.Release)
			return result.Tool, nil
		})
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, serverSession.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "file-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	return session
}

func TestFileProtocol_whenToolsExecuteOverMCP(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"sandbox_read_file", map[string]any{"path": "/app/file"}},
		{"sandbox_write_file", map[string]any{"path": "/app/file", "content": "written"}},
		{"sandbox_edit_file", map[string]any{"path": "/app/file", "old_text": "original", "new_text": "edited"}},
		{"sandbox_list_files", map[string]any{"path": "/app"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/file", []byte("original\n"))
			session := fileSession(t, daemon)
			// When
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			// Then
			require.NoError(t, err)
			require.False(t, result.IsError)
			require.Len(t, result.Content, 1)
			for _, tool := range sandboxtools.Definitions(false) {
				if tool.Name == tc.tool && tool.OutputSchema != nil {
					schema, ok := tool.OutputSchema.(*jsonschema.Schema)
					require.True(t, ok)
					resolved, resolveErr := schema.Resolve(nil)
					require.NoError(t, resolveErr)
					encoded, encodeErr := json.Marshal(result.StructuredContent)
					require.NoError(t, encodeErr)
					var value any // Schema validation boundary, including SDK json.Number decoding.
					require.NoError(t, json.Unmarshal(encoded, &value))
					require.NoError(t, resolved.Validate(value))
				}
			}
		})
	}
}

func TestFileProtocol_whenArgumentsFailSchema(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	session := fileSession(t, daemon)
	// When
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "sandbox_read_file", Arguments: map[string]any{"path": "/app/file", "offset": 0},
	})
	// Then
	require.NoError(t, err, "invalid arguments are tool errors, not protocol errors")
	require.True(t, result.IsError)
	require.Empty(t, daemon.Requests())
	require.Equal(t, "BAD_REQUEST", result.Meta["com.daytona/error_code"])
}

func TestFileProtocol_whenDiscoveryIsCredentialScoped(t *testing.T) {
	// Given
	session := fileSession(t, sandboxtest.New(t))
	// When
	listed, err := session.ListTools(t.Context(), nil)
	// Then
	require.NoError(t, err)
	require.Len(t, listed.Tools, 4)
	require.Equal(t, "private", listed.CacheScope)
	require.Equal(t, 60000, listed.TTLMs)
}
