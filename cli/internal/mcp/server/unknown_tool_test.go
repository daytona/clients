// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestCallingAToolTheConnectionDoesNotListAnswersAnError(t *testing.T) {
	for name, tc := range map[string]struct {
		sandbox, tool string
	}{
		"project tools without writes": {"", "daytona_api_write"},
		"one sandbox":                  {"s1", "daytona_api_search"},
		"misspelled":                   {"", "sandbox_lsit"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given: a connection that does not list the tool.
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/sandboxes/s1" {
					_ = json.NewEncoder(w).Encode(map[string]string{"id": "s1", "class": "linux", "status": "started"})
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer upstream.Close()
			releases := &ResultReleases{}
			defer releases.Close()
			client := modeClient(t, New(Options{Credentials: modeProfile(t, upstream.URL), Sandbox: tc.sandbox,
				Version: "test", Transport: Stdio, Results: releases}))
			// When
			_, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: map[string]any{}})
			// Then: the call fails with a protocol error, and the server keeps
			// answering.
			require.Error(t, err)
			tools, err := client.ListTools(t.Context(), nil)
			require.NoError(t, err)
			require.NotEmpty(t, tools.Tools)
		})
	}
}

func TestRecoverAnswersAPanickingHandlerWithAnInternalError(t *testing.T) {
	// Given: a server whose only tool panics.
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "boom"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		panic("handler bug")
	})
	s.AddReceivingMiddleware(Recover)
	client := modeClient(t, s)
	for range 2 {
		// When
		_, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "boom", Arguments: map[string]any{}})
		// Then: an internal error, every time; the process is still serving.
		var rpc *jsonrpc.Error
		require.ErrorAs(t, err, &rpc)
		require.EqualValues(t, jsonrpc.CodeInternalError, rpc.Code)
	}
}

func TestRecoverLogsOnlyAnMCPMethodName(t *testing.T) {
	for method, want := range map[string]string{
		"tools/call":                     "tools/call",
		"notifications/initialized":      "notifications/initialized",
		"tools/call?key=dtn" + "_secret": "other",
		"":                               "other",
	} {
		require.Equal(t, want, logMethod(method), method)
	}
}
