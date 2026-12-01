// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

type directoryFixture struct {
	runtime    *Runtime
	authStatus int
}

func newDirectoryFixture(t *testing.T, info http.HandlerFunc) *directoryFixture {
	t.Helper()
	fixture := &directoryFixture{}
	fixture.runtime = testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			if fixture.authStatus != 0 {
				w.WriteHeader(fixture.authStatus)
				_, _ = io.WriteString(w, `{"code":"FORBIDDEN"}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"http://%s/proxy"}`, req.Host)
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"directory-fixture","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/proxy/s1/info":
			info(w, req)
		case "/sandboxes/s1/files/sign":
			var body gen.SignSandboxFileUrlRequest
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			assert.NoError(t, json.NewEncoder(w).Encode(gen.SignedFileUrl{
				Url: "https://files.example.test" + body.Path, ExpiresAt: body.ExpiresAt, Signature: "sig",
			}))
		default:
			t.Errorf("unexpected request: %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	return fixture
}

func expireDirectory(t *testing.T, runtime *Runtime) {
	t.Helper()
	entry, ok := runtime.Workdirs.Get("s1")
	require.True(t, ok)
	runtime.Workdirs.Set("s1", entry, time.Now().Add(-time.Second))
}

func TestWorkingDirectoryCacheReusesAndRefreshesExpiredEntry(t *testing.T) {
	// Given: the guest changes its directory after the first read.
	reads := 0
	fixture := newDirectoryFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		reads++
		_, _ = fmt.Fprintf(w, `{"workDir":"/workspace%d"}`, reads)
	})
	client, definitions := projectClient(t, fixture.runtime)
	call := func() *mcp.CallToolResult {
		return callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
	}
	// When: two calls share metadata; an expired cache entry causes a fresh read.
	first, second := call(), call()
	expireDirectory(t, fixture.runtime)
	third := call()
	// Then.
	require.False(t, first.IsError)
	require.False(t, second.IsError)
	require.False(t, third.IsError)
	require.Equal(t, "https://files.example.test/workspace1/file", projectOutput[fileLinkOutput](t, first.StructuredContent).URL)
	require.Equal(t, "https://files.example.test/workspace1/file", projectOutput[fileLinkOutput](t, second.StructuredContent).URL)
	require.Equal(t, "https://files.example.test/workspace2/file", projectOutput[fileLinkOutput](t, third.StructuredContent).URL)
	require.Equal(t, 2, reads)
}

func TestWorkingDirectoryFailedRefreshDoesNotServeStaleDirectory(t *testing.T) {
	// Given: expiry is followed by one guest failure, then recovery.
	reads := 0
	fixture := newDirectoryFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		reads++
		if reads == 2 {
			w.WriteHeader(500)
			return
		}
		_, _ = fmt.Fprintf(w, `{"workDir":"/workspace%d"}`, reads)
	})
	client, definitions := projectClient(t, fixture.runtime)
	call := func() *mcp.CallToolResult {
		return callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
	}
	ready := call()
	require.False(t, ready.IsError)
	expireDirectory(t, fixture.runtime)
	// When: failed refresh is briefly cached, never replaced by stale success.
	failed, cachedFailure := call(), call()
	expireDirectory(t, fixture.runtime)
	recovered := call()
	// Then.
	require.True(t, failed.IsError)
	require.True(t, cachedFailure.IsError)
	require.False(t, recovered.IsError)
	require.Equal(t, "https://files.example.test/workspace3/file", projectOutput[fileLinkOutput](t, recovered.StructuredContent).URL)
	require.Equal(t, 3, reads)
}

func TestWorkingDirectoryCachingDistinguishesGuestAndProxyFailures(t *testing.T) {
	for _, test := range []struct {
		name, body    string
		status, reads int
	}{
		{"malformed guest JSON", `{`, 200, 1},
		{"guest control path", `{"workDir":"/bad\npath"}`, 200, 1},
		{"guest HTTP error", `{"source":"DAYTONA_TOOLBOX","code":"INTERNAL_ERROR"}`, 500, 1},
		{"proxy unavailable", `{"source":"DAYTONA_PROXY","code":"SERVICE_UNAVAILABLE"}`, 503, 2},
		{"guest unauthorized", `{"code":"UNAUTHORIZED"}`, 401, 2},
		{"guest forbidden", `{"code":"FORBIDDEN"}`, 403, 2},
		{"proxy forbidden", `{"source":"DAYTONA_PROXY","code":"FORBIDDEN"}`, 403, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given.
			reads := 0
			fixture := newDirectoryFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				reads++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			})
			client, definitions := projectClient(t, fixture.runtime)
			// When.
			for range 2 {
				result := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
				require.True(t, result.IsError)
			}
			// Then.
			require.Equal(t, test.reads, reads)
		})
	}
}

func TestWorkingDirectoryCachedValueStillRequiresAPIAuthorization(t *testing.T) {
	// Given: metadata was cached before sandbox access was revoked.
	fixture := newDirectoryFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"workDir":"/workspace"}`)
	})
	client, definitions := projectClient(t, fixture.runtime)
	first := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
	require.False(t, first.IsError)
	fixture.authStatus = 403
	// When.
	result := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "FORBIDDEN", result.Meta["com.daytona/error_code"])
}

func TestWorkingDirectoryCancellationIsNotCached(t *testing.T) {
	// Given: cancel the first info read only after it reaches the guest.
	started := make(chan struct{})
	reads := 0
	fixture := newDirectoryFixture(t, func(w http.ResponseWriter, req *http.Request) {
		reads++
		if reads == 1 {
			close(started)
			<-req.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"workDir":"/recovered"}`)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan *mcp.CallToolResult, 1)
	go func() {
		result, _, err := fixture.runtime.fileURL(ctx, fileLinkInput{Sandbox: "s1", Path: "file"}, http.MethodGet)
		assert.NoError(t, err)
		done <- result
	}()
	<-started
	// When.
	cancel()
	require.True(t, (<-done).IsError)
	client, definitions := projectClient(t, fixture.runtime)
	recovered := callProject(t, client, definitions["sandbox_download_url"], map[string]any{"sandbox": "s1", "path": "file"})
	// Then.
	require.False(t, recovered.IsError)
	require.Equal(t, 2, reads)
}
