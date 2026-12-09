// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxResumeAndExecShareCallerDeadlineReserve(t *testing.T) {
	// Given: a caller with six seconds left has at most one second for waits.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{State: "terminal"})
	process, exists := daemon.Process(id)
	require.True(t, exists)
	var createHold, sandboxHold atomic.Int64
	daemon.Handle("POST /processes", func(w http.ResponseWriter, req *http.Request) {
		hold, err := strconv.ParseInt(req.URL.Query().Get("waitMs"), 10, 64)
		assert.NoError(t, err)
		createHold.Store(hold)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		assert.NoError(t, json.NewEncoder(w).Encode(processDTO(process)))
	})
	var resumed atomic.Bool
	runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/sandboxes/s1":
			status := "paused"
			if resumed.Load() {
				status = "running"
			}
			if req.URL.Query().Get("wait") == "running" {
				hold, err := strconv.ParseInt(req.URL.Query().Get("timeout_ms"), 10, 64)
				assert.NoError(t, err)
				sandboxHold.Store(hold)
			}
			_, err := fmt.Fprintf(w, `{"id":"s1","class":"linux","status":%q,"toolbox_proxy_url":"http://%s/proxy"}`, status, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/s1/resume":
			assert.Equal(t, http.MethodPost, req.Method)
			resumed.Store(true)
			w.WriteHeader(http.StatusAccepted)
		case strings.HasPrefix(req.URL.Path, "/proxy/s1/") && !resumed.Load():
			w.WriteHeader(http.StatusConflict)
			_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
			assert.NoError(t, err)
		default:
			return false
		}
		return true
	})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()

	// When: call the same handler with a shorter enclosing deadline.
	result, err := runtime.callSandbox(ctx, &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{
			Name: "sandbox_exec", Arguments: json.RawMessage(`{"sandbox":"s1","command":"echo ready","wait_seconds":30}`),
		},
	})

	// Then: neither phase resets the deadline or consumes the five-second reserve.
	require.NoError(t, err)
	require.False(t, result.IsError, sandboxText(result))
	require.Positive(t, sandboxHold.Load())
	require.LessOrEqual(t, sandboxHold.Load(), int64(1000))
	require.Positive(t, createHold.Load())
	require.LessOrEqual(t, createHold.Load(), sandboxHold.Load())
	require.Contains(t, sandboxText(result), "process_id: "+id)
}

// processDTO is the toolbox's ProcessDto for a fake-daemon record: the record
// plus the required truncatedHead, as every daemon sends it.
func processDTO(record sandboxtest.Process) any {
	return struct {
		sandboxtest.Process
		TruncatedHead bool `json:"truncatedHead"`
	}{Process: record}
}
