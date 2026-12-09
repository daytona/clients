// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxClientCancellationEndsDaemonWaitAndLeavesProcessRunning(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	waiting, stopped := make(chan struct{}), make(chan struct{})
	daemon.Handle("GET /processes/"+id+"/wait", func(_ http.ResponseWriter, req *http.Request) {
		close(waiting)
		<-req.Context().Done()
		close(stopped)
	})
	runtime := sandboxRuntime(t, daemon, func(_ http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != "/proxy/s1/processes/"+id+"/wait" {
			return false
		}
		response, err := daemonRequest(req.Context(), daemon, req)
		if response != nil {
			assert.NoError(t, response.Body.Close())
		}
		assert.Error(t, err)
		assert.ErrorIs(t, req.Context().Err(), context.Canceled)
		return true
	})
	client, _ := sandboxTestClient(t, runtime)
	callCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	callDone := make(chan error, 1)
	go func() {
		_, err := client.CallTool(callCtx, &mcp.CallToolParams{
			Name: "sandbox_process_logs", Arguments: map[string]any{
				"sandbox": "s1", "process_id": id, "wait_seconds": 600,
			},
		})
		callDone <- err
	}()
	select {
	case <-waiting:
	case err := <-callDone:
		t.Fatalf("call ended before reaching daemon wait: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("call did not reach daemon wait")
	}

	// When.
	cancel()

	// Then.
	select {
	case err := <-callDone:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("client call ignored cancellation")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("daemon wait outlived the cancelled MCP call")
	}
	process, found := daemon.Process(id)
	require.True(t, found)
	require.Equal(t, "running", process.State)
	for _, request := range daemon.Requests() {
		require.NotEqual(t, http.MethodPost, request.Method)
	}
}

func TestSandboxWaitEndsBeforeTheSandboxTokenExpires(t *testing.T) {
	// Given: a running process, and a sandbox token that expires in about
	// seven seconds.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != "/sandboxes/s1/access-token" {
			return false
		}
		_, err := fmt.Fprintf(w, `{"access_token":"sandbox-fixture","expires_at":%q}`, time.Now().Add(7*time.Second).Format(time.RFC3339))
		assert.NoError(t, err)
		return true
	})
	client, definitions := sandboxTestClient(t, runtime)
	started := time.Now()

	// When: the call asks to wait 30 seconds.
	result := callProject(t, client, definitions["sandbox_process_logs"], map[string]any{
		"sandbox": "s1", "process_id": id, "wait_seconds": 30,
	})

	// Then: the wait ended five seconds before the token's expiry, and the
	// call handed the running process over.
	require.False(t, result.IsError, sandboxText(result))
	require.Contains(t, sandboxText(result), "status: running\n")
	require.Less(t, time.Since(started), 7*time.Second)
}
