// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// lockedOutput collects the server's output for the test to read.
type lockedOutput struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (o *lockedOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buffer.Write(data)
}

func (*lockedOutput) Close() error { return nil }

func (o *lockedOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buffer.String()
}

// runPiped serves input that ends after its last line, as a pipe does, and
// returns the output once the server stops.
func runPiped(t *testing.T, s *mcp.Server, lines ...string) string {
	t.Helper()
	releases := &ResultReleases{}
	defer releases.Close()
	output := &lockedOutput{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	input := io.NopCloser(strings.NewReader(strings.Join(lines, "\n")))
	_ = s.Run(ctx, releases.IOTransport(input, output))
	require.NoError(t, ctx.Err(), "the server did not stop after its input ended")
	return output.String()
}

func slowServer(release <-chan struct{}) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "drain-test", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "slow", InputSchema: map[string]string{"type": "object"}},
		func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			select {
			case <-release:
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "finished"}}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	return s
}

const (
	pipedInitialize  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	pipedInitialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	pipedSlowCall    = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"slow","arguments":{}}}`
)

func TestStdioAnswersRequestsReadBeforeTheInputEnds(t *testing.T) {
	for _, terminated := range []bool{true, false} {
		t.Run(map[bool]string{true: "final line break", false: "no final line break"}[terminated], func(t *testing.T) {
			// Given: a call still running when the input ends.
			release := make(chan struct{})
			time.AfterFunc(200*time.Millisecond, func() { close(release) })
			last := pipedSlowCall
			if terminated {
				last += "\n"
			}
			// When.
			output := runPiped(t, slowServer(release), pipedInitialize, pipedInitialized, last)
			// Then: both requests are answered before the server stops.
			require.Contains(t, output, `"id":1,"result"`)
			require.Contains(t, output, `"id":2,"result"`)
			require.Contains(t, output, "finished")
		})
	}
}

func TestStdioEndsAfterACancelledCallWithoutAnAnswer(t *testing.T) {
	// Given: the client cancels its call, then ends the input.
	release := make(chan struct{})
	defer close(release)
	cancelled := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`
	// When.
	output := runPiped(t, slowServer(release), pipedInitialize, pipedInitialized, pipedSlowCall, cancelled+"\n")
	// Then: the server stops without waiting for the call (runPiped's deadline).
	require.Contains(t, output, `"id":1,"result"`)
	require.NotContains(t, output, "finished")
}

func TestOpenCallsCountsRequestsSplitAcrossReads(t *testing.T) {
	// Given.
	calls := newOpenCalls()
	request := []byte(`{"jsonrpc":"2.0","id":"a","method":"ping"}` + "\n")
	// When: the request arrives in two pieces, and an unrelated notification.
	calls.read(request[:10])
	calls.read(request[10:])
	calls.read([]byte(pipedInitialized + "\n"))
	// Then.
	require.Len(t, calls.open, 1)
	ids, err := responseIDs([]byte(`{"jsonrpc":"2.0","id":"a","result":{}}`))
	require.NoError(t, err)
	calls.answered(ids)
	require.Empty(t, calls.open)
}
