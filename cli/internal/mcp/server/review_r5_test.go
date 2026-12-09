// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestStdioDrainEndsWhenConcurrentRequestsReuseID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a call is running when a request reuses its ID, then the input ends.
		input, writer := io.Pipe()
		defer input.Close()
		finish := make(chan struct{})
		releases := &ResultReleases{}
		defer releases.Close()
		output := &lockedOutput{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = slowServer(finish).Run(ctx, releases.IOTransport(input, output))
		}()
		_, err := io.WriteString(writer, strings.Join([]string{pipedInitialize, pipedInitialized, pipedSlowCall, pipedSlowCall, ""}, "\n"))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("stdio ended before the running call was answered")
		default:
		}
		// When: the original call finishes.
		close(finish)
		synctest.Wait()
		// Then: its answer is written and the server stops.
		select {
		case <-done:
		default:
			t.Fatal("stdio stayed open after every request was answered")
		}
		require.Contains(t, output.String(), "finished")
	})
}

func TestConnectionMiddlewareRedactsCredentialsFromSuccessfulResults(t *testing.T) {
	// Given: a successful result that echoes the request's credential in its
	// text and in its structured content.
	next := func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		creds.WithTokenRedaction(ctx, "sandbox-token-fixture")
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: `{"content":"Bearer sandbox-token-fixture"}`}},
			StructuredContent: map[string]any{"content": "Bearer sandbox-token-fixture", "size": int64(9007199254740993)},
		}, nil
	}
	handler := connectionMiddleware(Options{}, nil, "")(next)
	// When.
	result, err := handler(t.Context(), "tools/call", &mcp.CallToolRequest{})
	// Then: neither carries it, and both still say the same.
	require.NoError(t, err)
	call := result.(*mcp.CallToolResult)
	require.False(t, call.IsError)
	require.Equal(t, `{"content":"Bearer [redacted]"}`, call.Content[0].(*mcp.TextContent).Text)
	wire, err := json.Marshal(call.StructuredContent)
	require.NoError(t, err)
	require.JSONEq(t, `{"content":"Bearer [redacted]","size":9007199254740993}`, string(wire))
	require.Contains(t, string(wire), "9007199254740993", "a large integer keeps every digit")
}

func TestConnectionMiddlewareRedactsCredentialsFromErrorMetadata(t *testing.T) {
	for _, sandbox := range []string{"", "s1"} {
		t.Run(sandbox, func(t *testing.T) {
			// Given: the handler records a request credential and its refresh.
			next := func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				creds.WithTokenRedaction(ctx, "request-fixture")
				creds.WithTokenRedaction(ctx, "refresh-fixture")
				return &mcp.CallToolResult{IsError: true, Meta: mcp.Meta{
					"com.daytona/error_code": "request-fixture_refresh-fixture",
				}, Content: []mcp.Content{&mcp.TextContent{Text: "refused"}}}, nil
			}
			handler := connectionMiddleware(Options{Sandbox: sandbox}, nil, "")(next)
			// When.
			result, err := handler(t.Context(), "tools/call", &mcp.CallToolRequest{})
			// Then: neither output mode leaks the credential through metadata.
			require.NoError(t, err)
			wire, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(wire), "request-fixture")
			require.NotContains(t, string(wire), "refresh-fixture")
			require.Contains(t, string(wire), "[redacted]")
		})
	}
}
