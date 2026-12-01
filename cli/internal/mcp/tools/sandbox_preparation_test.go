// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sandboxPreparationCredentials struct {
	creds.Credentials
	delay time.Duration
}

func (c sandboxPreparationCredentials) Sandbox(ctx context.Context, id string) (creds.SandboxAccess, error) {
	timer := time.NewTimer(c.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return creds.SandboxAccess{}, ctx.Err()
	case <-timer.C:
		return c.Credentials.Sandbox(ctx, id)
	}
}

func TestSandboxExecPreparationSpendsSharedWaitBudget(t *testing.T) {
	for _, preparation := range []time.Duration{28 * time.Second, 39 * time.Second} {
		t.Run(preparation.String(), func(t *testing.T) {
			// Given: wire peers are outside the fake-time bubble; only preparation
			// advances its clock. The command remains running after handoff.
			daemon := sandboxtest.New(t)
			id := daemon.PutProcess(sandboxtest.Process{})
			process, exists := daemon.Process(id)
			require.True(t, exists)
			var hold atomic.Int64
			daemon.Handle("POST /processes", func(w http.ResponseWriter, req *http.Request) {
				milliseconds, err := strconv.ParseInt(req.URL.Query().Get("waitMs"), 10, 64)
				assert.NoError(t, err)
				hold.Store(milliseconds)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				assert.NoError(t, json.NewEncoder(w).Encode(processDTO(process)))
			})
			runtime := sandboxRuntime(t, daemon, nil)
			_, err := runtime.Credentials.Sandbox(t.Context(), "s1")
			require.NoError(t, err)
			runtime.Credentials = sandboxPreparationCredentials{Credentials: runtime.Credentials, delay: preparation}

			synctest.Test(t, func(t *testing.T) {
				// Every transport goroutine created in the bubble must leave it.
				defer runtime.State.Close()
				defer runtime.Pool.CloseIdleConnections()
				started := time.Now()

				// When.
				result, err := runtime.callSandbox(t.Context(), &mcp.CallToolRequest{
					Params: &mcp.CallToolParamsRaw{
						Name: "sandbox_exec", Arguments: json.RawMessage(`{"sandbox":"s1","command":"run","wait_seconds":40}`),
					},
				})

				// Then.
				require.NoError(t, err)
				require.False(t, result.IsError, sandboxText(result))
				require.Contains(t, sandboxText(result), "process_id: "+id)
				require.Equal(t, (40*time.Second - preparation).Milliseconds(), hold.Load())
				require.LessOrEqual(t, time.Since(started), 45*time.Second)
			})
		})
	}
}
