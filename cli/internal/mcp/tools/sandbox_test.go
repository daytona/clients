// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxWriteResumesOnlyAPIPausedSandbox(t *testing.T) {
	for _, status := range []string{"paused", "running"} {
		t.Run(status, func(t *testing.T) {
			// Given: the proxy (or a guest spoofing it) refuses the first upload.
			writes, resumes, mints := 0, 0, 0
			daemon := sandboxtest.New(t)
			proxy := forwardDaemon(t, daemon)
			running := status == "running"
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/s1":
					state := status
					if running {
						state = "running"
					}
					_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":%q,"region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, state, req.Host)
				case "/sandboxes/s1/resume":
					resumes++
					running = true
					w.WriteHeader(202)
				case "/sandboxes/s1/access-token":
					mints++
					_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, mints, time.Now().Add(time.Hour).Format(time.RFC3339))
				case "/proxy/s1/files/upload":
					writes++
					assert.True(t, strings.HasPrefix(req.Header.Get("Authorization"), "Bearer sandbox-"))
					if writes == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(409)
						_, _ = io.WriteString(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING","message":"paused"}`)
						return
					}
					proxy.ServeHTTP(w, req)
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			runtime.Workdirs.Set("s1", WorkingDirectory{Path: "/before-resume"}, time.Now().Add(time.Hour))
			server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			require.NoError(t, RegisterSandbox(server, runtime))
			client, definitions := clientForServer(t, server)
			// When.
			result := callProject(t, client, definitions["sandbox_write_file"], map[string]any{"sandbox": "s1", "path": "/tmp/file", "content": "hello"})
			// Then.
			_, directoryCached := runtime.Workdirs.Get("s1")
			require.Equal(t, status == "running", directoryCached)
			if status == "paused" {
				require.False(t, result.IsError)
				require.Equal(t, 1, resumes)
				require.Equal(t, 2, writes)
				require.Equal(t, 2, mints)
				require.Equal(t, "hello", string(daemon.File("/tmp/file")))
			} else {
				require.True(t, result.IsError)
				require.Zero(t, resumes)
				require.Equal(t, 1, writes)
			}
		})
	}
}

func TestSandboxWriteNeverReplaysUnknownDelivery(t *testing.T) {
	// Given.
	writes := 0
	daemon := sandboxtest.New(t)
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"http://%s/proxy"}`, req.Host)
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/proxy/s1/files/upload":
			writes++
			response, err := daemonRequest(req.Context(), daemon, req)
			if assert.NoError(t, err) {
				response.Body.Close()
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"source":"DAYTONA_PROXY","code":"BAD_GATEWAY","message":"upstream disconnected after delivery"}`)
		default:
			t.Errorf("unexpected side effect: %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	require.NoError(t, RegisterSandbox(server, runtime))
	client, definitions := clientForServer(t, server)
	// When.
	result := callProject(t, client, definitions["sandbox_write_file"], map[string]any{"sandbox": "s1", "path": "/tmp/file", "content": "hello"})
	// Then.
	require.True(t, result.IsError)
	require.Equal(t, 1, writes)
	require.Equal(t, "hello", string(daemon.File("/tmp/file")))
}

func TestSandboxWriteRemintsOnceForProxyUnauthorized(t *testing.T) {
	// Given.
	writes, mints := 0, 0
	daemon := sandboxtest.New(t)
	proxy := forwardDaemon(t, daemon)
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"http://%s/proxy"}`, req.Host)
		case "/sandboxes/s1/access-token":
			mints++
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, mints, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/proxy/s1/files/upload":
			writes++
			if writes == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(401)
				_, _ = io.WriteString(w, `{"source":"DAYTONA_PROXY","code":"UNAUTHORIZED"}`)
				return
			}
			assert.Equal(t, "Bearer sandbox-2", req.Header.Get("Authorization"))
			proxy.ServeHTTP(w, req)
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	require.NoError(t, RegisterSandbox(server, runtime))
	client, definitions := clientForServer(t, server)
	// When.
	result := callProject(t, client, definitions["sandbox_write_file"], map[string]any{"sandbox": "s1", "path": "/tmp/file", "content": "hello"})
	// Then.
	require.False(t, result.IsError)
	require.Equal(t, 2, mints)
	require.Equal(t, 2, writes)
	require.Equal(t, "hello", string(daemon.File("/tmp/file")))
	body, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	require.NotContains(t, string(body), "sandbox-")
}
