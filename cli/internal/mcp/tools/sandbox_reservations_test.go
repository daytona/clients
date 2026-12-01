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

func TestSandboxMacStartSearchesLaterReservationPagesAndStopsOnCursorCycle(t *testing.T) {
	for _, cycle := range []bool{false, true} {
		t.Run(fmt.Sprintf("cursor_cycle=%t", cycle), func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			var starts, pages atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case req.URL.Path == "/sandboxes/s1":
					status := "stopped"
					if starts.Load() > 0 {
						status = "running"
					}
					_, err := fmt.Fprintf(w, `{"id":"s1","class":"macos","status":%q,"region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, status, req.Host)
					assert.NoError(t, err)
				case req.URL.Path == "/reservations":
					page := pages.Add(1)
					if page > 2 {
						t.Error("reservation cursor cycle was not stopped")
						w.WriteHeader(http.StatusBadRequest)
						return true
					}
					if page == 1 {
						assert.Empty(t, req.URL.Query().Get("cursor"))
					} else {
						assert.Equal(t, "next-page", req.URL.Query().Get("cursor"))
					}
					body := `{"reservations":[{"region_id":"elsewhere","status":"active"}],"next_cursor":"next-page"}`
					if page == 2 && !cycle {
						body = `{"reservations":[{"region_id":"r","status":"active"}]}`
					}
					_, err := fmt.Fprint(w, body)
					assert.NoError(t, err)
				case req.URL.Path == "/sandboxes/s1/start":
					assert.Equal(t, http.MethodPost, req.Method)
					starts.Add(1)
					w.WriteHeader(http.StatusAccepted)
				case strings.HasPrefix(req.URL.Path, "/proxy/s1/") && starts.Load() == 0:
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
			require.Equal(t, cycle, result.IsError, sandboxText(result))
			require.Equal(t, int32(2), pages.Load())
			if cycle {
				require.Zero(t, starts.Load())
				require.Equal(t, "FORBIDDEN", result.Meta["com.daytona/error_code"])
				require.Empty(t, daemon.Requests())
			} else {
				require.Equal(t, int32(1), starts.Load())
				require.Contains(t, sandboxText(result), "process_id:")
			}
		})
	}
}
