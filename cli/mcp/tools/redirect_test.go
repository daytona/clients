// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/daytona/clients/cli/config"
	"github.com/mark3labs/mcp-go/mcp"
)

// The MCP sandbox tools reach the toolbox through the same client as the CLI;
// a redirect from the toolbox fails the tool call and is not followed.
func TestSandboxToolsDoNotFollowToolboxRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var mu sync.Mutex
			var followed []string
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/sandbox/sbx123":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": "sbx123", "organizationId": "org", "name": "sbx", "user": "daytona",
						"env": map[string]string{}, "labels": map[string]string{}, "public": false,
						"networkBlockAll": false, "kvm": false, "target": "us", "cpu": 1, "gpu": 0, "memory": 1, "disk": 3,
						"state": "started", "toolboxProxyUrl": server.URL + "/toolbox",
					})
				case strings.HasPrefix(r.URL.Path, "/toolbox/sbx123/"):
					w.Header().Set("Location", "/toolbox/other/capture")
					w.WriteHeader(status)
				default:
					mu.Lock()
					followed = append(followed, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[]`))
				}
			}))
			t.Cleanup(server.Close)

			t.Setenv("DAYTONA_CONFIG_DIR", t.TempDir())
			t.Setenv(config.DAYTONA_API_URL_ENV_VAR, server.URL+"/api")
			t.Setenv(config.DAYTONA_API_KEY_ENV_VAR, "test-api-key")

			id := "sbx123"
			result, err := ListFiles(context.Background(), mcp.CallToolRequest{}, ListFilesArgs{Id: &id})
			if err != nil {
				t.Fatalf("ListFiles() error = %v", err)
			}
			if result == nil || !result.IsError {
				t.Fatalf("ListFiles() = %+v, want an error result", result)
			}
			raw, _ := json.Marshal(result)
			if !strings.Contains(string(raw), fmt.Sprint(status)) {
				t.Fatalf("result %s does not name status %d", raw, status)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(followed) != 0 {
				t.Fatalf("redirect was followed: %q", followed)
			}
		})
	}
}
