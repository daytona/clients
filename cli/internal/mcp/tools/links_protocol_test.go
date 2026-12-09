// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

func TestUploadCommandSurvivesCurlMultipartGrammar(t *testing.T) {
	// Given: curl must read the exact local file, not interpret separators.
	name := "-a'\";part,with\\slashes.txt"
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("fixture contents"), 0600))
	received := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		file, _, err := req.FormFile("file")
		if !assert.NoError(t, err) {
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		body, err := io.ReadAll(file)
		assert.NoError(t, err)
		received <- string(body)
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", FileCommand(http.MethodPost, "/remote/"+name, upstream.URL))
	cmd.Dir = dir
	// When.
	output, err := cmd.CombinedOutput()
	// Then.
	require.NoError(t, err, "%s", output)
	select {
	case body := <-received:
		require.Equal(t, "fixture contents", body)
	default:
		t.Fatal("curl did not upload the file")
	}
}

func TestPreviewAccessDoesNotChangePortVisibility(t *testing.T) {
	for _, test := range []struct {
		name, status string
		public       bool
		port         int
	}{
		{"public paused", "paused", true, 3000},
		{"private paused", "paused", false, 3000},
		{"outside listening range", "running", false, 808},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: no toolbox or port-write requests are allowed.
			mints := 0
			expires := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch {
				case req.URL.Path == "/sandboxes/s1":
					assert.NoError(t, json.NewEncoder(w).Encode(gen.Sandbox{Id: "s1", Status: test.status, Class: "linux"}))
				case req.URL.Path == "/sandboxes/s1/ports/3000" || req.URL.Path == "/sandboxes/s1/ports/808":
					assert.Equal(t, http.MethodGet, req.Method)
					assert.NoError(t, json.NewEncoder(w).Encode(gen.SandboxPort{Public: test.public, Url: "https://public.example.test"}))
				case req.Method == http.MethodPost && (req.URL.Path == "/sandboxes/s1/ports/3000/signed-preview-urls" || req.URL.Path == "/sandboxes/s1/ports/808/signed-preview-urls"):
					mints++
					var body gen.CreateSandboxSignedPreviewUrlRequest
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					assert.Equal(t, int64(3600), value(body.ExpiresInSeconds))
					assert.NoError(t, json.NewEncoder(w).Encode(gen.SignedPreviewUrl{Url: "https://signed.example.test", ExpiresAt: expires}))
				default:
					t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_preview_url"], map[string]any{"sandbox": "s1", "port": test.port})
			// Then.
			require.False(t, result.IsError)
			out := projectOutput[previewOutput](t, result.StructuredContent)
			require.Nil(t, out.Listening)
			if test.public {
				require.Equal(t, "public", out.Access)
				require.Nil(t, out.ExpiresAt)
				require.Zero(t, mints)
			} else {
				require.Equal(t, "link", out.Access)
				require.Equal(t, expires, *out.ExpiresAt)
				require.Equal(t, 1, mints)
			}
		})
	}
}

func TestFileLinksPermitGPUAndPersistentStoppedSandboxes(t *testing.T) {
	for _, tool := range []string{"sandbox_upload_url", "sandbox_download_url"} {
		t.Run(tool, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/s1":
					_, _ = io.WriteString(w, `{"id":"s1","class":"gpu","status":"stopped","persistent":true}`)
				case "/sandboxes/s1/files/sign":
					var body gen.SignSandboxFileUrlRequest
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					method := http.MethodGet
					if tool == "sandbox_upload_url" {
						method = http.MethodPost
					}
					assert.Equal(t, method, body.Method)
					assert.Equal(t, "/tmp/data", body.Path)
					assert.NoError(t, json.NewEncoder(w).Encode(gen.SignedFileUrl{Url: "https://files.example.test/signed", ExpiresAt: body.ExpiresAt, Signature: "sig"}))
				default:
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions[tool], map[string]any{"sandbox": "s1", "path": "/tmp/data"})
			// Then.
			require.False(t, result.IsError)
			out := projectOutput[fileLinkOutput](t, result.StructuredContent)
			require.NotEmpty(t, out.Note)
		})
	}
}

func TestFileCommandRequestsBracketsAndBracesLiterally(t *testing.T) {
	// Given: a signed URL with characters curl would otherwise expand as a pattern.
	received := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		received <- req.URL.RawQuery
		_, _ = io.WriteString(w, "contents")
	}))
	defer upstream.Close()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", FileCommand(http.MethodGet, "/remote/out.txt", upstream.URL+"/download?sig=x[1-2]{a,b}"))
	cmd.Dir = t.TempDir()
	// When.
	output, err := cmd.CombinedOutput()
	// Then: one request, carrying the query as given.
	require.NoError(t, err, "%s", output)
	require.Len(t, received, 1)
	require.Contains(t, <-received, "x[1-2]{a,b}")
}
