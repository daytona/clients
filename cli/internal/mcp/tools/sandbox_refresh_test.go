// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxRefreshesMovedProxyBeforeReplayingUndeliveredWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"second unauthorized", http.StatusUnauthorized, "UNAUTHORIZED"},
		{"unknown sandbox", http.StatusNotFound, "NOT_FOUND"},
		{"dial failure", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			var staleCalls, reads, mints atomic.Int32
			stale := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				staleCalls.Add(1)
				assert.Equal(t, "Bearer sandbox-fixture", req.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, err := fmt.Fprintf(w, `{"source":"DAYTONA_PROXY","code":%q}`, tc.code)
				assert.NoError(t, err)
			}))
			t.Cleanup(stale.Close)
			if tc.status == 0 {
				stale.Close()
			}
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch req.URL.Path {
				case "/sandboxes/s1":
					base := "http://" + req.Host + "/proxy"
					if reads.Add(1) == 1 {
						base = stale.URL + "/old-proxy"
					}
					_, err := fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":%q}`, base)
					assert.NoError(t, err)
					return true
				case "/sandboxes/s1/access-token":
					mints.Add(1)
				}
				return false
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_write_file"], map[string]any{
				"sandbox": "s1", "path": "/workspace/file", "content": "one write",
			})

			// Then.
			require.False(t, result.IsError, sandboxText(result))
			require.Equal(t, "one write", string(daemon.File("/workspace/file")))
			require.Equal(t, int32(3), reads.Load())
			switch tc.status {
			case http.StatusUnauthorized:
				require.Equal(t, int32(2), staleCalls.Load())
				require.Equal(t, int32(3), mints.Load())
			case http.StatusNotFound:
				require.Equal(t, int32(1), staleCalls.Load())
				require.Equal(t, int32(2), mints.Load())
			default:
				require.Zero(t, staleCalls.Load())
				require.Equal(t, int32(2), mints.Load())
			}
			require.Len(t, daemon.Requests(), 1)
		})
	}
}

func TestSandboxStopsAfterFreshTokenAndUnchangedRouteAreRefused(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	var attempts, reads, mints atomic.Int32
	runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
		switch req.URL.Path {
		case "/sandboxes/s1":
			reads.Add(1)
		case "/sandboxes/s1/access-token":
			mints.Add(1)
		case "/proxy/s1/files/upload":
			attempts.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"UNAUTHORIZED"}`)
			assert.NoError(t, err)
			return true
		}
		return false
	})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_write_file"], map[string]any{
		"sandbox": "s1", "path": "/workspace/file", "content": "must not arrive",
	})

	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "UNAUTHORIZED", result.Meta["com.daytona/error_code"])
	require.Equal(t, int32(2), attempts.Load())
	require.Equal(t, int32(2), reads.Load())
	require.Equal(t, int32(2), mints.Load())
	require.Empty(t, daemon.Requests())
}

func TestSandboxReadDoesNotRecoverWhenProxyDeliveryIsUnknown(t *testing.T) {
	for _, code := range []string{"CONNECTION_FAILED", "SANDBOX_NOT_RUNNING"} {
		t.Run(code, func(t *testing.T) {
			// Given: a read reached the daemon before a proxy transport error.
			daemon := sandboxtest.New(t)
			daemon.PutFile("/workspace/file", []byte("delivered read"))
			var reads, mints, attempts atomic.Int32
			runtime := sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
				switch req.URL.Path {
				case "/sandboxes/s1":
					reads.Add(1)
				case "/sandboxes/s1/access-token":
					mints.Add(1)
				case "/proxy/s1/files/download":
					attempts.Add(1)
					response, err := daemonRequest(req.Context(), daemon, req)
					if assert.NoError(t, err) {
						assert.NoError(t, response.Body.Close())
					}
					w.WriteHeader(http.StatusBadGateway)
					_, err = fmt.Fprintf(w, `{"source":"DAYTONA_PROXY","code":%q}`, code)
					assert.NoError(t, err)
					return true
				}
				return false
			})
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_read_file"], map[string]any{
				"sandbox": "s1", "path": "/workspace/file",
			})

			// Then: neither route refresh nor lifecycle recovery is attempted.
			require.True(t, result.IsError)
			require.Equal(t, int32(1), attempts.Load())
			require.Equal(t, int32(1), reads.Load())
			require.Equal(t, int32(1), mints.Load())
			require.Len(t, daemon.Requests(), 1)
		})
	}
}
