// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/sdk-go/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const publicHTTPToolbox = "http://192.0.2.1/toolbox"

func TestAPISuppliedURLAllowed(t *testing.T) {
	const httpsAPI = "https://api.example"
	cases := []struct {
		url, apiURL string
		want        bool
	}{
		{"https://proxy.app.daytona.io/toolbox", httpsAPI, true},
		{"HTTPS://proxy.example/toolbox", httpsAPI, true},
		{"https://bücher.example/toolbox", httpsAPI, true},
		{"https://www.bücher.de/p", httpsAPI, true},
		{"https://sub.例え.jp/p", httpsAPI, true},
		{"https://storage.пример.рф/p", httpsAPI, true},
		{"https://例え。jp/p", httpsAPI, true},
		{"https://例え．jp/p", httpsAPI, true},
		{"http://www.bücher.de/p", "http://api.internal", true},
		{"https://xn--bcher-kva.example/toolbox", httpsAPI, true},
		{"http://bücher.example/toolbox", httpsAPI, false},
		{"http://127.0.0.1:4000/toolbox", httpsAPI, true},
		{"http://localhost:4000/toolbox", httpsAPI, true},
		{"http://LOCALHOST/toolbox", httpsAPI, true},
		{"http://[::1]:4000/toolbox", httpsAPI, true},
		{"http://192.0.2.1/toolbox", "http://api.internal:3000/api", true},
		{"http://192.0.2.1/toolbox", httpsAPI, false},
		{"http://192.0.2.1/toolbox", "", false},
		{"http://127.1/toolbox", httpsAPI, false},
		{"http://localhost.example.com/toolbox", httpsAPI, false},
		{"http://127.0.0.1@192.0.2.1/toolbox", httpsAPI, false},
		{`http://127.0.0.2:4000\@127.0.0.1/toolbox`, httpsAPI, false},
		{`http://evil.example\@127.0.0.1/toolbox`, httpsAPI, false},
		{`http://127.0.0.1\@evil.example/toolbox`, httpsAPI, false},
		{`https://evil.example\@proxy.example/toolbox`, httpsAPI, false},
		{`http://127.0.0.1:4000/tool\box`, httpsAPI, false},
		{`http://evil.example\@127.0.0.1/toolbox`, "http://api.internal", false},
		{"ws://proxy.example/toolbox", httpsAPI, false},
		{"ftp://proxy.example/toolbox", httpsAPI, false},
		{" https://proxy.example/toolbox", httpsAPI, false},
		{"https://proxy.example/tool\nbox", httpsAPI, false},
		{"https:///toolbox", httpsAPI, false},
		{"https://user@/toolbox", httpsAPI, false},
		{"https://:443/toolbox", httpsAPI, false},
		{"http:/toolbox", "http://api.internal", false},
		{"https://proxy.example/tool\tbox", httpsAPI, false},
		{"https://proxy.example/tool\x7fbox", httpsAPI, false},
		{"https://proxy.example/toolbox ", httpsAPI, false},
		{"/toolbox", httpsAPI, false},
		{"", httpsAPI, false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, apiSuppliedURLAllowed(tc.url, tc.apiURL), "%q under %q", tc.url, tc.apiURL)
	}
}

// signingKeyRequests counts signing-key requests to every urlRulesAPI server.
var signingKeyRequests atomic.Int32

// urlRulesAPI serves GET /sandbox/{id} with toolboxProxyURL and the signing
// key, for a client whose configured API URL is https.
func urlRulesAPI(t *testing.T, toolboxProxyURL *atomic.Value) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/signing-key") {
			signingKeyRequests.Add(1)
			writeJSONResponse(t, w, http.StatusOK, "signing-key")
			return
		}
		payload := testSandboxPayload("sb-1", "sandbox-one", apiclient.SANDBOXSTATE_STARTED)
		payload["toolboxProxyUrl"] = toolboxProxyURL.Load().(string)
		writeJSONResponse(t, w, http.StatusOK, payload)
	}))
	t.Cleanup(server.Close)
	client := createTestClientWithServer(t, server)
	client.apiURL = "https://app.daytona.example/api"
	return client
}

func assertRefused(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.Contains(t, err.Error(), refusedToolboxURL)
	assert.NotContains(t, err.Error(), "192.0.2.1")
	assert.NotContains(t, err.Error(), "test-api-key")
}

func TestPlainHTTPToolboxURLIsRefusedBeforeAnyRequest(t *testing.T) {
	proxy := &atomic.Value{}
	proxy.Store(publicHTTPToolbox)
	client := urlRulesAPI(t, proxy)
	// Nothing listens at the documentation address: a call that tried to reach it would time out.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	sandbox, err := client.Get(ctx, "sb-1")
	require.NoError(t, err)
	// The handle and its metadata stay usable.
	assert.Equal(t, "sb-1", sandbox.ID)

	_, err = sandbox.FileSystem.ListFiles(ctx, "/")
	assertRefused(t, err)
	_, err = sandbox.Process.GetSession(ctx, "session")
	assertRefused(t, err)
	_, err = sandbox.FileSystem.DownloadFileStream(ctx, "/file.txt")
	assertRefused(t, err)
	assertRefused(t, sandbox.Process.GetSessionCommandLogsStream(ctx, "session", "command", make(chan string, 1), make(chan string, 1)))
	_, err = sandbox.Process.ConnectPty(ctx, "session")
	assertRefused(t, err)
	before := signingKeyRequests.Load()
	_, err = sandbox.DownloadURL(ctx, "/file.txt", nil)
	assertRefused(t, err)
	_, err = sandbox.UploadURL(ctx, "/file.txt", nil)
	assertRefused(t, err)
	assert.Equal(t, before, signingKeyRequests.Load(), "refused before the signing key is requested")
	require.NoError(t, ctx.Err())
}

func TestLoopbackToolboxURLIsUsedWithTheCredential(t *testing.T) {
	var authorization atomic.Value
	toolboxServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization.Store(r.Header.Get("Authorization"))
		writeJSONResponse(t, w, http.StatusOK, []any{})
	}))
	defer toolboxServer.Close()
	proxy := &atomic.Value{}
	proxy.Store(toolboxServer.URL + "/toolbox")
	sandbox, err := urlRulesAPI(t, proxy).Get(context.Background(), "sb-1")
	require.NoError(t, err)

	files, err := sandbox.FileSystem.ListFiles(context.Background(), "/")
	require.NoError(t, err)
	assert.Empty(t, files)
	assert.Equal(t, "Bearer test-api-key", authorization.Load())
}

func TestHTTPSAndHTTPAPIToolboxURLsAreAccepted(t *testing.T) {
	proxy := &atomic.Value{}
	proxy.Store("https://proxy.example/toolbox")
	client := urlRulesAPI(t, proxy)
	sandbox, err := client.Get(context.Background(), "sb-1")
	require.NoError(t, err)
	signed, err := sandbox.DownloadURL(context.Background(), "/f", nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(signed, "https://proxy.example/toolbox/sb-1/"))

	proxy.Store(publicHTTPToolbox)
	client.apiURL = "http://api.internal/api"
	sandbox, err = client.Get(context.Background(), "sb-1")
	require.NoError(t, err)
	signed, err = sandbox.DownloadURL(context.Background(), "/f", nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(signed, publicHTTPToolbox+"/sb-1/"))
}

func TestToolboxURLChangedToPlainHTTPOnRefreshIsRefused(t *testing.T) {
	var calls atomic.Int32
	toolboxServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeJSONResponse(t, w, http.StatusOK, []any{})
	}))
	defer toolboxServer.Close()
	proxy := &atomic.Value{}
	proxy.Store(toolboxServer.URL + "/toolbox")
	sandbox, err := urlRulesAPI(t, proxy).Get(context.Background(), "sb-1")
	require.NoError(t, err)
	_, err = sandbox.FileSystem.ListFiles(context.Background(), "/")
	require.NoError(t, err)

	proxy.Store(publicHTTPToolbox)
	require.NoError(t, sandbox.RefreshData(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = sandbox.FileSystem.ListFiles(ctx, "/")

	assertRefused(t, err)
	assert.Equal(t, int32(1), calls.Load())
}

// redirectingServer answers every request with a redirect to target.
func redirectingServer(t *testing.T, target string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, target, http.StatusFound)
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func TestAPIRequestsFollowNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	elsewhereServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb-1", "x", apiclient.SANDBOXSTATE_STARTED))
	}))
	defer elsewhereServer.Close()
	api, calls := redirectingServer(t, elsewhereServer.URL+"/elsewhere")

	client, err := NewClientWithConfig(&types.DaytonaConfig{APIKey: "test-api-key", APIUrl: api.URL + "/api", Target: "us"})
	require.NoError(t, err)
	_, err = client.Get(context.Background(), "sb-1")

	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, int32(0), elsewhere.Load())
}

func TestToolboxRequestsFollowNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	elsewhereServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		writeJSONResponse(t, w, http.StatusOK, []any{})
	}))
	defer elsewhereServer.Close()
	toolboxServer, calls := redirectingServer(t, elsewhereServer.URL+"/elsewhere")
	proxy := &atomic.Value{}
	proxy.Store(toolboxServer.URL + "/toolbox")
	client := urlRulesAPI(t, proxy)
	client.httpClient.CheckRedirect = buildHTTPClient(nil).CheckRedirect
	sandbox, err := client.Get(context.Background(), "sb-1")
	require.NoError(t, err)

	_, err = sandbox.FileSystem.ListFiles(context.Background(), "/")

	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, int32(0), elsewhere.Load())
}

func TestCallerHTTPClientCopyFollowsNoRedirect(t *testing.T) {
	caller := &http.Client{Timeout: time.Minute}

	built := buildHTTPClient(&types.DaytonaConfig{HTTPClient: caller})

	require.NotNil(t, built.CheckRedirect)
	assert.ErrorIs(t, built.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	assert.Nil(t, caller.CheckRedirect, "the caller's client is not changed")
}
