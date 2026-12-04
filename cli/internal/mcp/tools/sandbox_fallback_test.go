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

func TestSandboxDaemonMissingRouteDoesNotRefreshProxy(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	daemon.Handle("GET /processes", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, err := fmt.Fprint(w, `{"source":"DAYTONA_DAEMON","code":"NOT_FOUND","message":"route not found"}`)
		assert.NoError(t, err)
	})
	var reads, mints atomic.Int32
	runtime := sandboxRuntime(t, daemon, func(_ http.ResponseWriter, req *http.Request) bool {
		switch req.URL.Path {
		case "/sandboxes/s1":
			reads.Add(1)
		case "/sandboxes/s1/access-token":
			mints.Add(1)
		}
		return false
	})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_process_list"], map[string]any{"sandbox": "s1"})

	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "OLDER_DAEMON", result.Meta["com.daytona/error_code"])
	require.Equal(t, int32(1), reads.Load())
	require.Equal(t, int32(1), mints.Load())
}

func TestSandboxWriteFallsBackWhenOldDaemonRefusesAtomicQuery(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	daemon.SetAtomicFailure(http.StatusBadRequest, "BAD_REQUEST")
	daemon.PutFile("/workspace/file", []byte("before"))
	daemon.LinkFile("/workspace/file", "/workspace/link")
	runtime := sandboxRuntime(t, daemon, nil)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_write_file"], map[string]any{
		"sandbox": "s1", "path": "/workspace/file", "content": "after",
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, "after", string(daemon.File("/workspace/link")))
	object, ok := result.StructuredContent.(map[string]any)
	require.True(t, ok)
	require.Equal(t, false, object["atomic"])
	requests := daemon.Requests()
	require.Len(t, requests, 2)
	require.Equal(t, "true", requests[0].Query.Get("atomic"))
	require.False(t, requests[1].Query.Has("atomic"))
}

func TestSandboxExecDoesNotReplayAfterProcessCreation(t *testing.T) {
	for _, failure := range []string{"create response lost", "later unauthorized", "later not found"} {
		t.Run(failure, func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			var creates, mints, refusals atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/sandboxes/s1/access-token":
					mints.Add(1)
				case req.URL.Path == "/proxy/s1/processes" && req.Method == http.MethodPost:
					creates.Add(1)
					if failure == "create response lost" {
						response, err := daemonRequest(req.Context(), daemon, req)
						if assert.NoError(t, err) {
							assert.NoError(t, response.Body.Close())
						}
						w.WriteHeader(http.StatusBadGateway)
						_, err = fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"BAD_GATEWAY"}`)
						assert.NoError(t, err)
						return true
					}
				case creates.Load() > 0 && strings.HasPrefix(req.URL.Path, "/proxy/s1/processes/"):
					refusals.Add(1)
					status, code := http.StatusUnauthorized, "UNAUTHORIZED"
					if failure == "later not found" {
						status, code = http.StatusNotFound, "NOT_FOUND"
					}
					w.WriteHeader(status)
					_, err := fmt.Fprintf(w, `{"source":"DAYTONA_PROXY","code":%q}`, code)
					assert.NoError(t, err)
					return true
				}
				return false
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
				"sandbox": "s1", "command": "echo once", "wait_seconds": 0,
			})

			// Then.
			require.Equal(t, int32(1), creates.Load(), sandboxText(result))
			require.Equal(t, int32(1), mints.Load())
			process, exists := daemon.Process("process-1")
			require.True(t, exists)
			require.Equal(t, "running", process.State)
			if failure == "create response lost" {
				require.True(t, result.IsError)
			} else {
				require.Positive(t, refusals.Load(), "fixture must exercise a post-create refusal")
				require.True(t, result.IsError)
			}
		})
	}
}
