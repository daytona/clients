// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRegister_whenRegistryIsIncompleteExposesNoPartialList(t *testing.T) {
	// Given: completeness changes automatically as implementations are added.
	definitions := Definitions(false)
	complete := true
	for _, tool := range definitions {
		complete = complete && handlers[tool.Name] != nil
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "registration-test", Version: "test"}, nil)
	state := NewState(StateConfig{})
	defer state.Close()
	// When
	err := Register(server, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result := Run(ctx, state, Env{}, req.Params.Name, req.Params.Arguments, nil)
		defer result.Release()
		return result.Tool, nil
	}, false)
	// Then
	wantTools := 0
	if complete {
		require.NoError(t, err)
		wantTools = len(definitions)
	} else {
		require.ErrorIs(t, err, ErrMissingHandler)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, serverSession.Close()) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "registration-client", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, session.Close()) }()
	listed, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, wantTools)
}
