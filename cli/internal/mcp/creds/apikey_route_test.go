// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"fmt"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedSandboxRouteHitsNeverExtendTTL(t *testing.T) {
	// Given: repeated mints use a route for at most its original ten minutes.
	clock := newAuthClock()
	var reads, mints atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api-keys/current":
			keyReply(w, `[]`)
		case "/sandboxes/s1":
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy-%d.example.test"}`, reads.Add(1))
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`,
				mints.Add(1), time.Now().Add(time.Hour).Format(time.RFC3339))
		}
	})
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	first, err := provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	clock.add(9 * time.Minute)
	provider.InvalidateSandbox("s1", first.Token)
	second, err := provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	require.Equal(t, first.URL, second.URL)
	clock.add(time.Minute)
	provider.InvalidateSandbox("s1", second.Token)
	// When.
	third, err := provider.Sandbox(t.Context(), "s1")
	// Then.
	require.NoError(t, err)
	require.Equal(t, "https://proxy-2.example.test/s1", third.URL)
	require.Equal(t, int32(2), reads.Load())
}

func TestHostedKeyPermissionRecheckDropsSandboxRoute(t *testing.T) {
	// Given: a key cached the route and private detail under its original scope.
	clock := newAuthClock()
	var narrowed atomic.Bool
	var reads, mints atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api-keys/current":
			if narrowed.Load() {
				keyReply(w, `["read:sandboxes"]`)
			} else {
				keyReply(w, `["read:sandboxes","write:sandboxes"]`)
			}
		case "/sandboxes/s1":
			_, _ = fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy-%d.example.test","labels":{"scope":"%t"}}`,
				reads.Add(1), narrowed.Load())
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`,
				mints.Add(1), time.Now().Add(time.Hour).Format(time.RFC3339))
		}
	})
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	_, err = provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	narrowed.Store(true)
	clock.add(5 * time.Minute)

	// When: a permission recheck precedes the next sandbox call.
	access, err := provider.Sandbox(t.Context(), "s1")

	// Then: the next mint uses freshly resolved routing and private metadata.
	require.NoError(t, err)
	require.Equal(t, "https://proxy-2.example.test/s1", access.URL)
	require.NotNil(t, access.Detail.Labels)
	require.Equal(t, "true", (*access.Detail.Labels)["scope"])
	require.Equal(t, int32(2), reads.Load())
	require.Equal(t, int32(2), mints.Load())
}
