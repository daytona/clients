// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadyCommandKeepsUntrustedValuesLiteral(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			// Given: a real shell and a curl replacement that records its argv.
			dir := t.TempDir()
			curl := filepath.Join(dir, "curl")
			require.NoError(t, os.WriteFile(curl, []byte("#!/bin/sh\nprintf '%s\\000' \"$@\"\n"), 0700))
			url := "https://proxy.example/a$(printf injected)`printf bad`;#?q=x"
			name := "/remote/a\";file,with $(x) `y` #.txt"
			command := FileCommand(method, name, url)
			sh := exec.CommandContext(t.Context(), "sh", "-c", command)
			sh.Env = append(os.Environ(), "PATH="+dir)
			// When.
			output, err := sh.Output()
			// Then: substitutions and separators stayed inside one argument.
			require.NoError(t, err)
			args := strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00")
			require.Equal(t, url, args[len(args)-1])
			if method == http.MethodGet {
				require.Equal(t, []string{"-gfsSL", "-o", filepath.Base(name), url}, args)
			} else {
				form := `file=@"a\";file,with $(x) ` + "`y`" + ` #.txt"`
				require.Equal(t, []string{"-gfsS", "-F", form, url}, args)
			}
		})
	}
}

func TestDownloadPausedAbsolutePathDoesNotTouchToolbox(t *testing.T) {
	// Given.
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"paused","region_id":"region"}`)
		case "/sandboxes/s1/files/sign":
			var request gen.SignSandboxFileUrlRequest
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&request))
			assert.Equal(t, "/tmp/data.bin", request.Path)
			assert.Equal(t, "GET", request.Method)
			assert.WithinDuration(t, time.Now().Add(900*time.Second), request.ExpiresAt, 2*time.Second)
			_ = json.NewEncoder(w).Encode(gen.SignedFileUrl{Url: "https://download.example/signed", ExpiresAt: request.ExpiresAt, Path: request.Path, Method: request.Method, Signature: "sig"})
		default:
			t.Errorf("unexpected request, possibly waking a paused sandbox: %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "/tmp/data.bin"})
	// Then.
	require.False(t, result.IsError)
}

func TestDownloadPausedRelativePathAndWindowsAreRefused(t *testing.T) {
	for _, test := range []struct{ name, class, path, tool string }{
		{"paused relative download", "linux", "data.txt", "sandbox_download_url"},
		{"paused relative upload", "linux", "data.txt", "sandbox_upload_url"},
		{"windows download", "windows", "C:/data.txt", "sandbox_download_url"},
		{"windows upload", "windows", "C:/data.txt", "sandbox_upload_url"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: the API exposes metadata only; any mint/sign is a failure.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/sandboxes/s1" {
					t.Errorf("unexpected side effect: %s", req.URL.Path)
					w.WriteHeader(500)
					return
				}
				_, _ = io.WriteString(w, `{"id":"s1","class":"`+test.class+`","status":"paused"}`)
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions[test.tool], map[string]any{"sandbox": "s1", "path": test.path})
			// Then.
			require.True(t, result.IsError)
		})
	}
}
