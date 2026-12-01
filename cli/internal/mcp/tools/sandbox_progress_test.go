// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func sandboxProgressClient(t *testing.T, runtime *Runtime, events chan<- *mcp.ProgressNotificationParams) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	require.NoError(t, RegisterSandbox(server, runtime))
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ss.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			events <- req.Params
		},
	})
	cs, err := client.Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cs.Close()) })
	return cs
}

func TestSandboxProgressStaysWithConnectionWhenTokensMatch(t *testing.T) {
	// Given: both connections use one token, with distinct preparation durations.
	daemon := sandboxtest.New(t)
	runtimes := make([]*Runtime, 2)
	for index, delay := range []time.Duration{11 * time.Second, 31 * time.Second} {
		runtime := sandboxRuntime(t, daemon, nil)
		_, err := runtime.Credentials.Sandbox(t.Context(), "s1")
		require.NoError(t, err)
		runtime.Credentials = sandboxPreparationCredentials{Credentials: runtime.Credentials, delay: delay}
		runtimes[index] = runtime
	}
	synctest.Test(t, func(t *testing.T) {
		events := []chan *mcp.ProgressNotificationParams{
			make(chan *mcp.ProgressNotificationParams, 8),
			make(chan *mcp.ProgressNotificationParams, 8),
		}
		clients := []*mcp.ClientSession{
			sandboxProgressClient(t, runtimes[0], events[0]),
			sandboxProgressClient(t, runtimes[1], events[1]),
		}
		type reply struct {
			result *mcp.CallToolResult
			err    error
		}
		done := make(chan reply, 2)

		// When.
		for index, client := range clients {
			go func() {
				result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
					Name: "sandbox_write_file", Meta: mcp.Meta{"progressToken": "shared-token"},
					Arguments: map[string]string{"sandbox": "s1", "path": "/workspace/file", "content": "ready"},
				})
				runtimes[index].Pool.CloseIdleConnections()
				done <- reply{result, err}
			}()
		}
		for range clients {
			answer := <-done
			require.NoError(t, answer.err)
			require.False(t, answer.result.IsError, sandboxText(answer.result))
		}
		synctest.Wait()

		// Then: the short call receives one tick, the long call three.
		for index, count := range []int{1, 3} {
			require.Len(t, events[index], count)
			for progress := range count {
				event := <-events[index]
				require.Equal(t, "shared-token", event.ProgressToken)
				require.Equal(t, float64(progress+1), event.Progress)
			}
		}
	})
}
