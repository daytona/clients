// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sandboxRuntime keeps the real credential resolver and proxy transport in the
// test path; intercept changes only the upstream response under investigation.
func sandboxRuntime(t *testing.T, daemon *sandboxtest.Daemon, intercept func(http.ResponseWriter, *http.Request) bool) *Runtime {
	t.Helper()
	proxy := forwardDaemon(t, daemon)
	return testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if intercept != nil && intercept(w, req) {
			return
		}
		switch {
		case req.URL.Path == "/sandboxes/s1":
			_, err := fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/s1/access-token":
			assert.Equal(t, http.MethodPost, req.Method)
			_, err := fmt.Fprintf(w, `{"access_token":"sandbox-fixture","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			assert.NoError(t, err)
		case strings.HasPrefix(req.URL.Path, "/proxy/s1/"):
			assert.Equal(t, "Bearer sandbox-fixture", req.Header.Get("Authorization"))
			proxy.ServeHTTP(w, req)
		default:
			t.Errorf("unexpected upstream request: %s %s", req.Method, req.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
}

func sandboxTestClient(t *testing.T, runtime *Runtime) (*mcp.ClientSession, map[string]*mcp.Tool) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	require.NoError(t, RegisterSandbox(server, runtime))
	return clientForServer(t, server)
}

func sandboxText(result *mcp.CallToolResult) string {
	var text strings.Builder
	for _, content := range result.Content {
		if block, ok := content.(*mcp.TextContent); ok {
			text.WriteString(block.Text)
		}
	}
	return text.String()
}
