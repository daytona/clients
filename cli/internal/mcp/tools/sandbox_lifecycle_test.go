// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxExecStartsMacOnlyWithLiveRegionalReservation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		reservations string
		status       int
		allowed      bool
	}{
		{"active", `[{"region_id":"r","status":"active"}]`, 200, true},
		{"pending charge", `[{"region_id":"r","status":"pending_charge"}]`, 200, true},
		{"pending mac", `[{"region_id":"r","status":"pending_mac"}]`, 200, true},
		{"none", `[]`, 200, false},
		{"other region", `[{"region_id":"other","status":"active"}]`, 200, false},
		{"ended", `[{"region_id":"r","status":"ended"}]`, 200, false},
		{"unreadable", `[]`, 403, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			var running atomic.Bool
			var starts, reservations atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/sandboxes/s1":
					status := "stopped"
					if running.Load() {
						status = "running"
					}
					_, err := fmt.Fprintf(w, `{"id":"s1","class":"macos","status":%q,"region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, status, req.Host)
					assert.NoError(t, err)
				case req.URL.Path == "/reservations":
					reservations.Add(1)
					w.WriteHeader(tc.status)
					_, err := fmt.Fprintf(w, `{"reservations":%s}`, tc.reservations)
					assert.NoError(t, err)
				case req.URL.Path == "/sandboxes/s1/start":
					assert.Equal(t, http.MethodPost, req.Method)
					starts.Add(1)
					running.Store(true)
					w.WriteHeader(http.StatusAccepted)
				case strings.HasPrefix(req.URL.Path, "/proxy/s1/") && !running.Load():
					w.WriteHeader(http.StatusConflict)
					_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
					assert.NoError(t, err)
				default:
					return false
				}
				return true
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
				"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
			})

			// Then.
			require.Equal(t, !tc.allowed, result.IsError, sandboxText(result))
			require.Equal(t, int32(1), reservations.Load())
			if tc.allowed {
				require.Equal(t, int32(1), starts.Load())
				require.Contains(t, sandboxText(result), "process_id:")
			} else {
				require.Zero(t, starts.Load())
				require.Empty(t, daemon.Requests())
				require.Equal(t, "FORBIDDEN", result.Meta["com.daytona/error_code"])
			}
		})
	}
}

func TestSandboxExecResumesPausedMacWithoutReservationRead(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	var running atomic.Bool
	var resumes, mints atomic.Int32
	runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/sandboxes/s1":
			status := "paused"
			if running.Load() {
				status = "running"
			}
			_, err := fmt.Fprintf(w, `{"id":"s1","class":"macos","status":%q,"region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, status, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/s1/resume":
			assert.Equal(t, http.MethodPost, req.Method)
			resumes.Add(1)
			running.Store(true)
			w.WriteHeader(http.StatusAccepted)
		case req.URL.Path == "/sandboxes/s1/access-token":
			mints.Add(1)
			return false
		case strings.HasPrefix(req.URL.Path, "/proxy/s1/") && !running.Load():
			w.WriteHeader(http.StatusConflict)
			_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
			assert.NoError(t, err)
		default:
			return false
		}
		return true
	})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo resumed", "wait_seconds": 0,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, int32(1), resumes.Load())
	require.Equal(t, int32(2), mints.Load())
	require.Contains(t, sandboxText(result), "process_id:")
}

func TestSandboxReadOnlyToolsDoNotResumePausedSandbox(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"sandbox_process_list", map[string]any{"sandbox": "s1"}},
		{"sandbox_process_logs", map[string]any{"sandbox": "s1", "process_id": "process-1"}},
		{"sandbox_read_file", map[string]any{"sandbox": "s1", "path": "/workspace/file"}},
		{"sandbox_list_files", map[string]any{"sandbox": "s1", "path": "/workspace"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			var reads atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/sandboxes/s1":
					reads.Add(1)
					_, err := fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"paused","toolbox_proxy_url":"http://%s/proxy"}`, req.Host)
					assert.NoError(t, err)
				case strings.HasPrefix(req.URL.Path, "/proxy/s1/"):
					w.WriteHeader(http.StatusConflict)
					_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
					assert.NoError(t, err)
				default:
					return false
				}
				return true
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions[tc.tool], tc.args)

			// Then.
			require.True(t, result.IsError)
			require.Equal(t, "SANDBOX_NOT_RUNNING", result.Meta["com.daytona/error_code"])
			require.Equal(t, int32(2), reads.Load())
			require.Empty(t, daemon.Requests())
		})
	}
}

func TestSandboxRelativePathsOnPausedSandbox(t *testing.T) {
	for _, tc := range []struct {
		tool    string
		args    map[string]any
		resumed bool
	}{
		{"sandbox_write_file", map[string]any{"sandbox": "s1", "path": "notes.txt", "content": "hi"}, true},
		{"sandbox_exec", map[string]any{"sandbox": "s1", "command": "pwd", "cwd": "sub", "wait_seconds": 0}, true},
		{"sandbox_read_file", map[string]any{"sandbox": "s1", "path": "notes.txt"}, false},
		{"sandbox_list_files", map[string]any{"sandbox": "s1", "path": "src"}, false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Given: a paused Linux sandbox whose proxy answers SANDBOX_NOT_RUNNING
			// until it is resumed.
			daemon := sandboxtest.New(t)
			daemon.PutFile("/workspace/sub/keep", nil)
			var running atomic.Bool
			var resumes atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/sandboxes/s1":
					status := "paused"
					if running.Load() {
						status = "running"
					}
					_, err := fmt.Fprintf(w, `{"id":"s1","class":"linux","status":%q,"toolbox_proxy_url":"http://%s/proxy"}`, status, req.Host)
					assert.NoError(t, err)
				case req.URL.Path == "/sandboxes/s1/resume":
					resumes.Add(1)
					running.Store(true)
					w.WriteHeader(http.StatusAccepted)
				case strings.HasPrefix(req.URL.Path, "/proxy/s1/") && !running.Load():
					w.WriteHeader(http.StatusConflict)
					_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
					assert.NoError(t, err)
				default:
					return false
				}
				return true
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When: the tool is given a relative path or working directory.
			result := callProject(t, client, definitions[tc.tool], tc.args)

			// Then: a mutating tool resumes the sandbox and runs against the
			// working directory; a read-only one reports the state, as it does
			// for an absolute path.
			if tc.resumed {
				require.False(t, result.IsError, sandboxText(result))
				require.Equal(t, int32(1), resumes.Load())
				switch tc.tool {
				case "sandbox_write_file":
					require.Equal(t, []byte("hi"), daemon.File("/workspace/notes.txt"))
				case "sandbox_exec":
					id, _, _ := strings.Cut(strings.TrimPrefix(sandboxText(result), "process_id: "), "\n")
					process, found := daemon.Process(id)
					require.True(t, found, sandboxText(result))
					require.Equal(t, "/workspace/sub", process.Cwd)
				}
				return
			}
			require.True(t, result.IsError)
			require.Equal(t, "SANDBOX_NOT_RUNNING", result.Meta["com.daytona/error_code"], sandboxText(result))
			require.Zero(t, resumes.Load())
		})
	}
}
