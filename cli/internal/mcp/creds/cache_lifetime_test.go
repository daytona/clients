// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAPIKeySandboxTokenRefreshMargins(t *testing.T) {
	for _, lifetime := range []time.Duration{time.Hour, 5 * time.Minute} {
		t.Run(lifetime.String(), func(t *testing.T) {
			// Given: the API grants its own default lifetime; the MCP asks for none.
			expires := time.Now().Add(lifetime).Truncate(time.Second)
			var mints atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/s1":
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
				case "/sandboxes/s1/access-token":
					count := mints.Add(1)
					_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, count, expires.Format(time.RFC3339))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			profile := NewProfile(profileApp(t, server.URL))
			first, err := profile.Sandbox(t.Context(), "s1")
			require.NoError(t, err)
			margin := min(5*time.Minute, lifetime/5)
			// The short-lifetime fifth is measured at receipt, so use a one-second
			// bracket rather than tying the assertion to network scheduling.
			profile.resolver.tokens.now = func() time.Time { return expires.Add(-margin - time.Second) }
			cached, err := profile.Sandbox(t.Context(), "s1")
			require.NoError(t, err)
			require.Equal(t, first.Token, cached.Token)

			// When: the refresh margin has elapsed, without waiting on wall time.
			profile.resolver.tokens.now = func() time.Time { return expires.Add(-margin + time.Second) }
			fresh, err := profile.Sandbox(t.Context(), "s1")

			// Then: a new sandbox token was minted.
			require.NoError(t, err)
			require.Equal(t, "sandbox-2", fresh.Token)
			require.Equal(t, int32(2), mints.Load())
		})
	}
}

func TestForgetSandboxRefreshesRouteAndCredential(t *testing.T) {
	// Given: a cached sandbox has subsequently moved to a new proxy.
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/s1":
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy-%d.example.test"}`, reads.Add(1))
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, reads.Load(), time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	profile := NewProfile(profileApp(t, server.URL))
	first, err := profile.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	profile.ForgetSandbox("s1")

	// When: a post-migration call requests access.
	fresh, err := profile.Sandbox(t.Context(), "s1")

	// Then: both the old host and its token are replaced.
	require.NoError(t, err)
	require.NotEqual(t, first.URL, fresh.URL)
	require.NotEqual(t, first.Token, fresh.Token)
	require.Equal(t, "https://proxy-2.example.test/s1", fresh.URL)
}
