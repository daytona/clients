// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

var updateContract = flag.Bool("update", false, "update the tool contract golden")

type contractEnvelope struct {
	Tools         []*mcp.Tool               `json:"tools"`
	ErrorCodes    []CodeDescription         `json:"error_codes"`
	JSONRPCErrors []JSONRPCErrorDescription `json:"jsonrpc_errors"`
}

func contractSession(t *testing.T, withSandbox bool) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	state := NewState(StateConfig{})
	server := mcp.NewServer(&mcp.Implementation{Name: "contract-server", Version: "test"}, &mcp.ServerOptions{
		SetCacheable: func(_ context.Context, _ mcp.Request, cache *mcp.Cacheable) {
			cache.TTLMs, cache.CacheScope = 60000, "private"
		},
	})
	for _, tool := range Definitions(withSandbox) {
		server.AddTool(tool, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result := Run(ctx, state, Env{Grant: Grant{Exec: true, FS: true}},
				request.Params.Name, request.Params.Arguments, nil)
			defer result.Release()
			return result.Tool, nil
		})
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, serverSession.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "contract-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	return session
}

func TestContractGolden(t *testing.T) {
	// Given: real SDK discovery of every tool, plus the server-owned code lists.
	session := contractSession(t, false)
	listed, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	envelope := contractEnvelope{Tools: listed.Tools, ErrorCodes: ErrorCodes(), JSONRPCErrors: JSONRPCErrors()}
	// When
	actual, err := json.MarshalIndent(envelope, "", "  ")
	require.NoError(t, err)
	actual = append(actual, '\n')
	// Then
	const path = "testdata/tools.json"
	if *updateContract {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, actual, 0o644))
		return
	}
	expected, err := os.ReadFile(path)
	require.NoError(t, err, "generate with go test ./sandboxtools -run TestContractGolden -update")
	require.JSONEq(t, string(expected), string(actual), "review the contract change, then regenerate with -update")
}

func TestContractToolBudget(t *testing.T) {
	var sandboxCharacters int
	for _, tt := range []struct {
		name        string
		withSandbox bool
		budget      int
	}{{"sandbox", false, 14000}, {"project", true, 15000}} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			session := contractSession(t, tt.withSandbox)
			// When
			listed, err := session.ListTools(t.Context(), nil)
			require.NoError(t, err)
			encoded, err := json.Marshal(listed)
			require.NoError(t, err)
			// Then: measure the complete compact result, not only descriptions.
			require.Len(t, listed.Tools, 8)
			require.Empty(t, listed.NextCursor)
			characters := utf8.RuneCount(encoded)
			require.LessOrEqual(t, characters, tt.budget)
			if tt.withSandbox {
				require.Less(t, characters-sandboxCharacters, 1000, "sandbox input overhead")
			} else {
				sandboxCharacters = characters
			}
			t.Logf("tools/list: %d characters (budget %d)", characters, tt.budget)
		})
	}
}
