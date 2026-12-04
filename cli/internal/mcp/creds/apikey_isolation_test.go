// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedKeyCachedCredentialsKeepCurrentRequestCaller(t *testing.T) {
	// Given: two callers share one cached key check and sandbox token.
	clock := newAuthClock()
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api-keys/current":
			keyReply(w, `["read:secrets"]`)
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	})
	var mu sync.Mutex
	var addresses []netip.Addr
	var agents []string
	a.options.APITransport = callerCaptureTransport(&mu, &addresses, &agents)
	firstCaller := netip.MustParseAddr("203.0.113.1")
	secondCaller := netip.MustParseAddr("203.0.113.2")
	first, _, err := a.Authenticate(WithClientIdentity(t.Context(), "first/1"), AuthenticationRequest{Bearer: "dtn_shared", Caller: firstCaller})
	require.NoError(t, err)
	_, err = first.Sandbox(WithClientIdentity(t.Context(), "first/1"), "s1")
	require.NoError(t, err)
	mu.Lock()
	addresses, agents = nil, nil
	mu.Unlock()
	// When: another request rechecks, remints and makes an ordinary API call.
	second, _, err := a.Authenticate(WithClientIdentity(t.Context(), "second/2"), AuthenticationRequest{Bearer: "dtn_shared", Caller: secondCaller})
	require.NoError(t, err)
	second.ForgetSandbox("s1")
	clock.add(5 * time.Minute)
	_, err = second.Sandbox(WithClientIdentity(t.Context(), "second/2"), "s1")
	require.NoError(t, err)
	client, err := second.API(WithClientIdentity(t.Context(), "second/2"))
	require.NoError(t, err)
	require.NoError(t, client.Do(WithClientIdentity(t.Context(), "second/2"), "GET", "/probe", nil, nil, nil))
	// Then.
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, addresses)
	for i, address := range addresses {
		require.Equal(t, secondCaller, address)
		require.Contains(t, agents[i], "(second/2)")
	}
}

func callerCaptureTransport(mu *sync.Mutex, addresses *[]netip.Addr, agents *[]string) func(string) http.RoundTripper {
	return func(string) http.RoundTripper {
		return authRoundTrip(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			*addresses = append(*addresses, CallerAddress(r.Context()))
			*agents = append(*agents, r.Header.Get("User-Agent"))
			mu.Unlock()
			return http.DefaultTransport.RoundTrip(r)
		})
	}
}

func TestHostedKeyPermissionRecheckDropsSandboxToken(t *testing.T) {
	// Given.
	clock := newAuthClock()
	var permissions atomic.Value
	permissions.Store(`["read:secrets","write:sandboxes"]`)
	var mints atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api-keys/current":
			keyReply(w, permissions.Load().(string))
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			if permissions.Load().(string) == `[]` {
				w.WriteHeader(403)
				return
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, mints.Add(1), time.Now().Add(time.Hour).Format(time.RFC3339))
		}
	})
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	_, err = provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	permissions.Store(`[]`)
	clock.add(5 * time.Minute)
	// When.
	_, err = provider.Sandbox(t.Context(), "s1")
	// Then: stale sandbox access is unavailable after permissions narrow.
	require.Equal(t, 403, statusOf(err))
	allowed, err := provider.(SecretPermissions).CanReadSecrets(t.Context())
	require.NoError(t, err)
	require.False(t, allowed)
	require.Equal(t, int32(1), mints.Load())
}

func TestHostedKeySandboxTokenOutlivesTenMinutesOfUse(t *testing.T) {
	// Given: a sandbox token valid for an hour.
	clock := newAuthClock()
	var mints atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api-keys/current":
			keyReply(w, `["write:sandboxes"]`)
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
		case "/sandboxes/s1/access-token":
			_, _ = fmt.Fprintf(w, `{"access_token":"sandbox-%d","expires_at":%q}`, mints.Add(1), clock.now().Add(time.Hour).Format(time.RFC3339))
		}
	})
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	// When: the sandbox is used every six minutes for eighteen minutes.
	for range 4 {
		_, err = provider.Sandbox(t.Context(), "s1")
		require.NoError(t, err)
		clock.add(6 * time.Minute)
	}
	// Then: one token served every use.
	require.Equal(t, int32(1), mints.Load())
}
