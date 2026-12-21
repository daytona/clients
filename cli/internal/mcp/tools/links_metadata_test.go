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

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

func TestFileLinkRelativePathsAgreeWithSandboxWorkingDirectory(t *testing.T) {
	for _, test := range []struct{ name, class, workdir, home, want string }{
		{"Linux image", "linux", "/workspace", "/home/user", "/workspace/file"},
		{"Linux root", "linux", "/", "/home/user", "/home/user/file"},
		{"Linux root home", "linux", "/root", "/home/user", "/home/user/file"},
		{"macOS launch directory", "macos", "/daemon", "/Users/user", "/Users/user/file"},
		{"missing home", "linux", "/", "", ""},
		{"relative directory", "linux", "relative", "/home/user", ""},
		{"control directory", "linux", "/workspace\nother", "/home/user", ""},
		{"format directory", "linux", "/workspace\u200b", "/home/user", ""},
		{"long directory", "linux", "/" + strings.Repeat("界", 256), "/home/user", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: a running guest controls /info, but never its trusted class.
			signs := 0
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/s1":
					_, _ = fmt.Fprintf(w, `{"id":"s1","class":%q,"status":"running","toolbox_proxy_url":"http://%s/proxy"}`, test.class, req.Host)
				case "/sandboxes/s1/access-token":
					_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-fixture","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
				case "/proxy/s1/info":
					assert.Equal(t, "Bearer sandbox-fixture", req.Header.Get("Authorization"))
					assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"workDir": test.workdir, "userHomeDir": test.home}))
				case "/sandboxes/s1/files/sign":
					signs++
					var body gen.SignSandboxFileUrlRequest
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					assert.Equal(t, test.want, body.Path)
					assert.NoError(t, json.NewEncoder(w).Encode(gen.SignedFileUrl{Url: "https://files.example.test/signed", ExpiresAt: body.ExpiresAt, Signature: "sig"}))
				default:
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
			// Then.
			require.Equal(t, test.want == "", result.IsError)
			if test.want == "" {
				require.Zero(t, signs)
			} else {
				require.Equal(t, 1, signs)
			}
		})
	}
}

func TestFileLinkRejectsUnsafePathBeforeRequests(t *testing.T) {
	// The schema refuses an oversized path. The handler refuses the characters,
	// with a message that names every kind it refuses.
	refused := "BAD_REQUEST: path must be nonempty, at most 4096 characters, " +
		"with no control, format or line-break characters"
	for _, tool := range []string{"sandbox_download_url", "sandbox_upload_url"} {
		for _, tt := range []struct{ path, message string }{
			{"/bad\npath", refused}, {"/bad\u200bpath", refused}, {"/bad\u2028path", refused}, {"/bad\u2029path", refused},
			{"/" + strings.Repeat("界", 4096), ""},
		} {
			t.Run(fmt.Sprintf("%s/%q", tool, tt.path[:min(len(tt.path), 30)]), func(t *testing.T) {
				// Given.
				runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				})
				client, definitions := projectClient(t, runtime)
				// When.
				result := callProject(t, client, definitions[tool], map[string]any{"sandbox": "s1", "path": tt.path})
				// Then.
				require.True(t, result.IsError)
				if tt.message != "" {
					require.Equal(t, tt.message, result.Content[0].(*mcp.TextContent).Text)
				}
			})
		}
	}
}

func TestPreviewReportsListeningFromToolbox(t *testing.T) {
	for _, listening := range []bool{true, false} {
		t.Run(fmt.Sprint(listening), func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/s1":
					_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"http://%s/proxy"}`, req.Host)
				case "/sandboxes/s1/ports/3000":
					_, _ = io.WriteString(w, `{"port":3000,"public":true,"url":"https://app.example.test"}`)
				case "/sandboxes/s1/access-token":
					_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-fixture","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
				case "/proxy/s1/port/3000/in-use":
					assert.Equal(t, "Bearer sandbox-fixture", req.Header.Get("Authorization"))
					assert.NoError(t, json.NewEncoder(w).Encode(map[string]bool{"isInUse": listening}))
				default:
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_preview_url"], map[string]any{"sandbox": "s1", "port": 3000})
			// Then.
			require.False(t, result.IsError)
			out := projectOutput[previewOutput](t, result.StructuredContent)
			require.NotNil(t, out.Listening)
			require.Equal(t, listening, *out.Listening)
		})
	}
}
