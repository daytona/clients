// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxExecZeroWaitUsesClassWorkingDirectoryAndReturnsRunningProcess(t *testing.T) {
	for _, tc := range []struct {
		class string
		build string
		cwd   string
	}{
		{"linux", "2026-10-10T00:00:00Z", "/workspace"},
		{"linux", "2026-10-08T00:00:00Z", "/workspace"},
		{"macos", "2026-10-10T00:00:00Z", "/root"},
	} {
		t.Run(tc.class+"/"+tc.build, func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			daemon.SetInfo(sandboxtest.Info{WorkDir: "/workspace", UserHomeDir: "/root", BuildTime: tc.build})
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				if req.URL.Path != "/sandboxes/s1" {
					return false
				}
				_, err := fmt.Fprintf(w, `{"id":"s1","class":%q,"status":"running","toolbox_proxy_url":"http://%s/proxy"}`, tc.class, req.Host)
				assert.NoError(t, err)
				return true
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
				"sandbox": "s1", "command": "echo activity", "wait_seconds": 0,
			})

			// Then.
			require.False(t, result.IsError, sandboxText(result))
			process, exists := daemon.Process("process-1")
			require.True(t, exists)
			require.Equal(t, "running", process.State)
			require.Equal(t, tc.cwd, process.Cwd)
			require.Contains(t, sandboxText(result), "process_id: "+process.ID)
			for _, request := range daemon.Requests() {
				if request.Method == http.MethodPost && request.Path == "/processes" {
					require.Equal(t, "1", request.Query.Get("waitMs"))
				}
				require.NotEqual(t, "/processes/process-1/wait", request.Path)
			}
		})
	}
}

func TestSandboxProcessKillSignalsDaemonOnce(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	runtime := sandboxRuntime(t, daemon, nil)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_process_kill"], map[string]any{
		"sandbox": "s1", "process_id": id, "force": true,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	process, exists := daemon.Process(id)
	require.True(t, exists)
	require.Equal(t, "terminal", process.State)
	require.Equal(t, "SIGKILL", process.Signal)
	signals := 0
	for _, request := range daemon.Requests() {
		if request.Method == http.MethodPost && request.Path == "/processes/"+id+"/signals" {
			signals++
		}
	}
	require.Equal(t, 1, signals)
}
