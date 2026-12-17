// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestMCPStdioServesToolsThroughCLI(t *testing.T) {
	for _, command := range [][]string{{"mcp"}, {"mcp", "start"}} {
		t.Run(strings.Join(command, "_"), func(t *testing.T) {
			// Given: the public command, connected over actual stdio streams.
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			input, send := io.Pipe()
			receive, output := io.Pipe()
			defer input.Close()
			defer send.Close()
			defer receive.Close()
			defer output.Close()
			var stderr bytes.Buffer
			root := NewRoot(output, &stderr)
			root.SetIn(input)
			root.SetArgs(append([]string{"--api-key", "test"}, command...))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- root.ExecuteContext(ctx) }()
			client := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "1"}, nil)
			session, err := client.Connect(ctx, &mcp.IOTransport{Reader: receive, Writer: send}, nil)
			require.NoError(t, err)
			defer session.Close()

			// When: discover the project tools and use API search without a network call.
			list, err := session.ListTools(ctx, nil)
			require.NoError(t, err)
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "daytona_api_search", Arguments: map[string]string{"query": "list images"}})
			require.NoError(t, err)
			require.NoError(t, session.Close())
			require.NoError(t, <-done)

			// Then: stdout is valid protocol, writes stay opt-in, alias notice stays on stderr.
			require.Len(t, list.Tools, 16)
			require.False(t, result.IsError)
			require.NotNil(t, result.StructuredContent)
			if len(command) == 2 {
				require.Contains(t, stderr.String(), "deprecated")
			} else {
				require.Empty(t, stderr.String())
			}
		})
	}
}

func TestMCPHelpGivesSetupWithoutLoadingCredentials(t *testing.T) {
	// Given.
	var stdout, stderr bytes.Buffer
	root := NewRoot(&stdout, &stderr)
	root.SetArgs([]string{"mcp", "--help"})
	// When.
	err := root.ExecuteContext(t.Context())
	// Then.
	require.NoError(t, err)
	require.Contains(t, stdout.String(), "https://mcp.daytona.com/mcp")
	require.Contains(t, stdout.String(), "--sandbox")
	require.Empty(t, stderr.String())
}

func TestMCPLegacyConfigurationCommandsRefuseToEditFiles(t *testing.T) {
	for _, name := range []string{"init", "config"} {
		t.Run(name, func(t *testing.T) {
			// Given.
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			var stdout, stderr bytes.Buffer
			root := NewRoot(&stdout, &stderr)
			root.SetArgs([]string{"mcp", name})
			// When.
			err := root.ExecuteContext(t.Context())
			// Then.
			require.Error(t, err)
			require.Contains(t, err.Error(), "https://mcp.daytona.com/mcp")
			require.Empty(t, stdout.String())
		})
	}
}

func TestMCPStdioKeepsConfigurationErrorInsideProtocol(t *testing.T) {
	for _, scenario := range []struct {
		name string
		args []string
	}{
		{"incompatible_flags", []string{"--api-key", "test", "mcp", "--api-writes", "--sandbox", "s1"}},
		{"no_api_with_api_writes", []string{"--api-key", "test", "mcp", "--no-api", "--api-writes"}},
		{"no_api_with_sandbox", []string{"--api-key", "test", "mcp", "--no-api", "--sandbox", "s1"}},
		{"missing_credentials", []string{"mcp"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			// Given: pipe transport, so the response is observed before EOF closes it.
			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			for _, name := range []string{"DAYTONA_API_KEY", "DAYTONA_PROFILE", "DAYTONA_PROJECT", "DAYTONA_ORG"} {
				t.Setenv(name, "")
			}
			var stderr bytes.Buffer
			inputReader, inputWriter := io.Pipe()
			outputReader, outputWriter := io.Pipe()
			defer inputReader.Close()
			defer inputWriter.Close()
			defer outputReader.Close()
			defer outputWriter.Close()
			root := NewRoot(outputWriter, &stderr)
			root.SetIn(inputReader)
			root.SetArgs(scenario.args)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- root.ExecuteContext(ctx) }()
			writeDone := make(chan error, 1)
			go func() {
				_, err := io.WriteString(inputWriter, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`+"\n")
				writeDone <- err
			}()
			// When.
			var result struct {
				Error struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			err := json.NewDecoder(outputReader).Decode(&result)
			// Then.
			require.NoError(t, err)
			require.Equal(t, -31001, result.Error.Code)
			require.NoError(t, <-writeDone)
			cancel()
			inputWriter.Close()
			<-done
			require.Empty(t, strings.TrimSpace(stderr.String()))
		})
	}
}

func TestMCPRejectsInvalidPrivateDialCIDRBeforeNetwork(t *testing.T) {
	for _, value := range []string{"invalid", "0.0.0.0/0", "::/0", "8.8.8.0/24", "10.0.0.0/7", "::ffff:8.8.8.0/120", "64:ff9b::808:800/120"} {
		for _, command := range [][]string{{"mcp"}, {"mcp", "serve"}} {
			t.Run(strings.Join(command, " ")+" "+value, func(t *testing.T) {
				// Given.
				t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
				requested := false
				upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requested = true }))
				defer upstream.Close()
				var stdout, stderr bytes.Buffer
				root := NewRoot(&stdout, &stderr)
				args := append([]string{"--api-url", upstream.URL}, command...)
				if len(command) == 1 {
					args = append([]string{"--api-key", "k"}, args...) // serve takes no local credential
				}
				root.SetArgs(append(args, "--allow-private-dial", value))
				// When.
				err := root.ExecuteContext(t.Context())
				// Then.
				require.ErrorContains(t, err, "--allow-private-dial")
				require.False(t, requested)
				require.Empty(t, stdout.String())
			})
		}
	}
}
