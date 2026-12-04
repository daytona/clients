// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestExec_whenCancelledFinishedCommandRemainsDiscoverable(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.PutProcess(sandboxtest.Process{ID: "older", ShellCommand: "old", State: "terminal"})
	created := make(chan string, 1)
	serverCancelled := make(chan struct{})
	fixture.daemon.Handle("POST /processes", func(_ http.ResponseWriter, r *http.Request) {
		var process sandboxtest.Process
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&process)) {
			return
		}
		id := fixture.daemon.PutProcess(process)
		created <- id
		<-r.Context().Done()
		close(serverCancelled)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan sandboxtools.Result, 1)
	// When
	go func() {
		finished <- fixture.run(ctx, execToolInput{Command: "long-running-work", WaitSeconds: 90})
	}()
	id := <-created
	cancel()
	result := <-finished
	<-serverCancelled
	fixture.daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
	list := sandboxtools.Run(t.Context(), fixture.state, fixture.env, "sandbox_process_list", json.RawMessage(`{}`), nil)
	t.Cleanup(list.Release)
	// Then
	require.Equal(t, "REQUEST_CANCELLED", result.Code)
	require.True(t, result.Delivered)
	require.False(t, list.Tool.IsError, fileResultText(t, list))
	raw, err := json.Marshal(list.Tool.StructuredContent)
	require.NoError(t, err)
	var output struct {
		Processes []struct {
			ID     string `json:"process_id"`
			Status string `json:"status"`
		} `json:"processes"`
	}
	require.NoError(t, json.Unmarshal(raw, &output))
	require.Len(t, output.Processes, 2)
	require.Equal(t, id, output.Processes[0].ID)
	require.Equal(t, "exited", output.Processes[0].Status)
	for _, request := range fixture.daemon.Requests() {
		require.False(t, strings.HasSuffix(request.Path, "/signals"))
		require.NotEqual(t, http.MethodDelete, request.Method)
	}
}
