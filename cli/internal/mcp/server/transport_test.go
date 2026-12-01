// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestLegacyBatchHoldsResultsUntilEntireBatchIsWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a legacy client batches a quick and a blocked call.
		releases := &ResultReleases{}
		defer releases.Close()
		s := mcp.NewServer(&mcp.Implementation{Name: "batch-test", Version: "1"}, nil)
		quickReady, slowReady, proceed := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var released atomic.Int64
		s.AddTool(&mcp.Tool{Name: "hold", InputSchema: map[string]string{"type": "object"}},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args struct {
					Slow bool `json:"slow"`
				}
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return nil, err
				}
				if args.Slow {
					close(slowReady)
					select {
					case <-proceed:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				releases.Hold(req.ID, func() { released.Add(1) })
				if !args.Slow {
					close(quickReady)
				}
				return &mcp.CallToolResult{}, nil
			})
		in, out := connectStdio(t, s, releases)
		_, err := io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`+"\n")
		require.NoError(t, err)
		decoder := json.NewDecoder(out)
		var initialized json.RawMessage
		require.NoError(t, decoder.Decode(&initialized))
		_, err = io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
		require.NoError(t, err)
		_, err = io.WriteString(in, `[{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hold","arguments":{}}},{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hold","arguments":{"slow":true}}}]`+"\n")
		require.NoError(t, err)
		<-quickReady
		<-slowReady
		synctest.Wait()
		require.Zero(t, released.Load(), "the SDK buffered the first response, but sent nothing")

		// When: the last call finishes and the actual batch reaches the client.
		close(proceed)
		var batch []json.RawMessage
		require.NoError(t, decoder.Decode(&batch))
		synctest.Wait()

		// Then.
		require.Len(t, batch, 2)
		require.EqualValues(t, 2, released.Load())
	})
}

func TestModernStdioRetainsSDKBatchRejection(t *testing.T) {
	// Given: successful negotiation of a revision without JSON-RPC batches.
	releases := &ResultReleases{}
	defer releases.Close()
	s := mcp.NewServer(&mcp.Implementation{Name: "modern-test", Version: "1"}, nil)
	in, out := connectStdio(t, s, releases)
	_, err := io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`+"\n")
	require.NoError(t, err)
	decoder := json.NewDecoder(out)
	var response json.RawMessage
	require.NoError(t, decoder.Decode(&response))

	// When.
	_, err = io.WriteString(in, `[{"jsonrpc":"2.0","id":2,"method":"ping"}]`+"\n")
	require.NoError(t, err)

	// Then: the native connection rejects the batch rather than answering it.
	require.Error(t, decoder.Decode(&response))
}

func TestStdioWireLimitIncludesRequestEnvelope(t *testing.T) {
	for _, size := range []int{1 << 20, 4 << 20} {
		t.Run(map[int]string{1 << 20: "one_MiB_payload", 4 << 20: "four_MiB_payload"}[size], func(t *testing.T) {
			// Given: the transport bounds the whole request, not only its payload.
			releases := &ResultReleases{}
			defer releases.Close()
			s := mcp.NewServer(&mcp.Implementation{Name: "limit-test", Version: "1"}, nil)
			s.AddTool(&mcp.Tool{Name: "accept", InputSchema: map[string]string{"type": "object"}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{}, nil
				})
			in, out := connectStdio(t, s, releases)
			_, err := io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`+"\n")
			require.NoError(t, err)
			decoder := json.NewDecoder(out)
			var response json.RawMessage
			require.NoError(t, decoder.Decode(&response))
			_, err = io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
			require.NoError(t, err)

			// When: send a complete request containing the payload.
			_, writeErr := io.WriteString(in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"accept","arguments":{"content":"`+strings.Repeat("x", size)+`"}}}`+"\n")
			readErr := decoder.Decode(&response)

			// Then: a one-MiB payload fits; four MiB plus its envelope is refused.
			if size == 1<<20 {
				require.NoError(t, writeErr)
				require.NoError(t, readErr)
				require.Contains(t, string(response), `"result"`)
			} else {
				require.Error(t, readErr)
			}
		})
	}
}

func TestResponseIDsPreserveNumericPrecisionAndIgnoreNotifications(t *testing.T) {
	// Given.
	wire := []byte(`[{"jsonrpc":"2.0","id":9007199254740993,"result":{}},{"jsonrpc":"2.0","id":"9007199254740993","result":{}},{"jsonrpc":"2.0","method":"notifications/progress","params":{}}]`)
	// When.
	ids, err := responseIDs(wire)
	// Then.
	require.NoError(t, err)
	require.Len(t, ids, 2)
	require.Equal(t, int64(9007199254740993), ids[0].Raw())
	require.Equal(t, "9007199254740993", ids[1].Raw())
}

func connectStdio(t *testing.T, s *mcp.Server, releases *ResultReleases) (*io.PipeWriter, *io.PipeReader) {
	t.Helper()
	input, send := io.Pipe()
	receive, output := io.Pipe()
	session, err := s.Connect(t.Context(), releases.IOTransport(input, output), nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, send.Close())
		require.NoError(t, receive.Close())
		// Protocol-rejection tests intentionally end the connection with an error.
		session.Close()
	})
	return send, receive
}
