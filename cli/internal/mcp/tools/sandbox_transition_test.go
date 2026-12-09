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
	"github.com/stretchr/testify/require"
)

func TestMutatingToolRecoversWhenSandboxIsPausingOrStopping(t *testing.T) {
	for _, transition := range []struct{ moving, settled, action string }{
		{"pausing", "paused", "resume"}, {"stopping", "stopped", "start"},
	} {
		t.Run(transition.moving, func(t *testing.T) {
			// Given: a concurrent lifecycle request is completing.
			daemon := sandboxtest.New(t)
			var reads, actions atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch req.URL.Path {
				case "/sandboxes/s1":
					state := transition.moving
					if reads.Add(1) > 2 {
						state = transition.settled
					}
					if actions.Load() > 0 {
						state = "running"
					}
					_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":%q,"toolbox_proxy_url":"http://%s/proxy"}`, state, req.Host)
				case "/sandboxes/s1/" + transition.action:
					actions.Add(1)
					w.WriteHeader(http.StatusAccepted)
				default:
					if strings.HasPrefix(req.URL.Path, "/proxy/s1/") && actions.Load() == 0 {
						w.WriteHeader(http.StatusConflict)
						_, _ = fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
						return true
					}
					return false
				}
				return true
			})
			client, definitions := sandboxTestClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{"sandbox": "s1", "command": "run", "wait_seconds": 0})
			// Then: the transition finishes, then the same start/resume recovery runs.
			require.False(t, result.IsError, sandboxText(result))
			require.Contains(t, sandboxText(result), "process_id:")
			require.Equal(t, int32(1), actions.Load())
		})
	}
}
