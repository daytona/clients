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

func TestMutatingToolWarnsWhenResponseIsLostAfterDelivery(t *testing.T) {
	for _, tool := range []struct {
		name, route, check string
		args               map[string]any
	}{
		{"sandbox_exec", "/processes", "sandbox_process_list", map[string]any{"sandbox": "s1", "command": "run", "wait_seconds": 0}},
		{"sandbox_write_file", "/files/upload", "sandbox_read_file", map[string]any{"sandbox": "s1", "path": "/file", "content": "data"}},
	} {
		for _, status := range []int{503, 502, 0} {
			t.Run(fmt.Sprintf("%s/%d", tool.name, status), func(t *testing.T) {
				// Given: the daemon acts, but the proxy cannot return the result.
				daemon := sandboxtest.New(t)
				var deliveries atomic.Int32
				runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
					if req.URL.Path != "/proxy/s1"+tool.route || req.Method == http.MethodGet {
						return false
					}
					deliveries.Add(1)
					response, err := daemonRequest(req.Context(), daemon, req)
					if assert.NoError(t, err) {
						assert.NoError(t, response.Body.Close())
					}
					if status == 0 {
						conn, _, err := w.(http.Hijacker).Hijack()
						if assert.NoError(t, err) {
							assert.NoError(t, conn.Close())
						}
						return true
					}
					w.WriteHeader(status)
					code := "BAD_GATEWAY"
					if status == 503 {
						code = "SERVICE_UNAVAILABLE"
					}
					_, _ = fmt.Fprintf(w, `{"source":"DAYTONA_PROXY","code":%q}`, code)
					return true
				})
				client, definitions := sandboxTestClient(t, runtime)
				// When.
				result := callProject(t, client, definitions[tool.name], tool.args)
				// Then: no replay, and recovery advice acknowledges the uncertain mutation.
				require.True(t, result.IsError)
				require.Equal(t, int32(1), deliveries.Load())
				require.Contains(t, sandboxText(result), "may have reached")
				require.Contains(t, sandboxText(result), tool.check)
				require.False(t, strings.Contains(sandboxText(result), "retry shortly"))
			})
		}
	}
}
