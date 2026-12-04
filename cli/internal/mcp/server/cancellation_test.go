// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestModernStdioReleasesLateCancelledResultWithoutSendingIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a result finishes after peer cancellation, before its response.
		releases := &ResultReleases{}
		defer releases.Close()
		started, handled := make(chan struct{}), make(chan struct{})
		var released atomic.Int64
		s := mcp.NewServer(&mcp.Implementation{Name: "cancel-test", Version: "1"}, nil)
		s.AddTool(&mcp.Tool{Name: "hold", InputSchema: map[string]string{"type": "object"}},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				close(started)
				<-ctx.Done()
				abandon := releases.Hold(req.ID, func() { released.Add(1) })
				context.AfterFunc(ctx, abandon)
				close(handled)
				return &mcp.CallToolResult{}, nil
			})
		in, out := connectStdio(t, s, releases)
		const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}`
		_, err := io.WriteString(in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{`+meta+`,"name":"hold","arguments":{}}}`+"\n")
		require.NoError(t, err)
		<-started

		// When.
		_, err = io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`+"\n")
		require.NoError(t, err)
		<-handled
		synctest.Wait()
		_, err = io.WriteString(in, `{"jsonrpc":"2.0","id":3,"method":"ping","params":{`+meta+`}}`+"\n")
		require.NoError(t, err)
		var next struct {
			ID int `json:"id"`
		}
		require.NoError(t, json.NewDecoder(out).Decode(&next))

		// Then: the next response is ping, not the abandoned tools/call.
		require.Equal(t, 3, next.ID)
		require.EqualValues(t, 1, released.Load())
	})
}
