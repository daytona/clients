// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

const (
	testProject = "11111111-1111-4111-8111-111111111111"
	testOrg     = "22222222-2222-4222-8222-222222222222"
	testKeyID   = "33333333-3333-4333-8333-333333333333"
)

type authClock struct{ nanos atomic.Int64 }

func newAuthClock() *authClock {
	c := &authClock{}
	c.nanos.Store(time.Now().UnixNano())
	return c
}
func (c *authClock) now() time.Time      { return time.Unix(0, c.nanos.Load()) }
func (c *authClock) add(d time.Duration) { c.nanos.Add(int64(d)) }

type authRoundTrip func(*http.Request) (*http.Response, error)

func (f authRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func keyReply(w http.ResponseWriter, permissions string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":%q,"project_id":%q,"context":{"org_id":%q,"project_name":"default"},"project_permissions":%s}`,
		testKeyID, testProject, testOrg, permissions)
}

func keyAuthenticator(t *testing.T, clock *authClock, handler http.HandlerFunc) (*Authenticator, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	a, err := NewAuthenticator(AuthenticatorOptions{APIBase: server.URL, Now: clock.now})
	require.NoError(t, err)
	return a, server
}

func authStatus(t *testing.T, err error, status int) {
	t.Helper()
	var failure *AuthenticationError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, status, failure.Status)
}

func TestHostedKeyMalformedBearerNeverReachesAPI(t *testing.T) {
	for _, token := range []string{"", "dtn_", "dtn1_", "dtn_bad!", "dtn_a b", "dtn_é", "dtn_" + strings.Repeat("a", 253), "dtnv_sandbox"} {
		t.Run(fmt.Sprintf("length_%d_%q", len(token), token[:min(len(token), 12)]), func(t *testing.T) {
			// Given: all received requests would be observable.
			var calls atomic.Int32
			a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500) })
			// When.
			_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: token, Caller: netip.MustParseAddr("203.0.113.1")})
			// Then.
			authStatus(t, err, http.StatusUnauthorized)
			require.Zero(t, calls.Load())
		})
	}
}

func TestHostedKeyUnknownCallerIsUnavailable(t *testing.T) {
	// Given.
	var calls atomic.Int32
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); keyReply(w, `[]`) })
	// When.
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test"})
	// Then.
	authStatus(t, err, http.StatusServiceUnavailable)
	require.Zero(t, calls.Load())
}

func TestHostedKeyRejectionReplicationWindow(t *testing.T) {
	// Given: the first answer is a replication miss.
	clock := newAuthClock()
	var calls atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		keyReply(w, `["read:secrets"]`)
	})
	caller := netip.MustParseAddr("203.0.113.1")
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
	authStatus(t, err, 401)
	clock.add(15*time.Second - time.Nanosecond)
	_, _, err = a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
	authStatus(t, err, 401)
	require.Equal(t, int32(1), calls.Load())
	clock.add(time.Nanosecond)
	// When.
	provider, identity, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Project: "ignored", Caller: caller})
	// Then.
	require.NoError(t, err)
	require.Equal(t, testProject, provider.Project().ID)
	require.Equal(t, testKeyID, identity.ID)
	require.Equal(t, int32(2), calls.Load())
	allowed, err := provider.(SecretPermissions).CanReadSecrets(t.Context())
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestHostedKeySecondRejectionUsesFailureWindow(t *testing.T) {
	// Given.
	clock := newAuthClock()
	var calls atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(401) })
	caller := netip.MustParseAddr("203.0.113.1")
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
	authStatus(t, err, 401)
	clock.add(15 * time.Second)
	_, _, err = a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
	authStatus(t, err, 401)
	clock.add(10*time.Minute - time.Nanosecond)
	// When.
	_, _, err = a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
	// Then.
	authStatus(t, err, 401)
	require.Equal(t, int32(2), calls.Load())
}

func TestHostedKeyUpstreamErrorsAreNotCached(t *testing.T) {
	for _, status := range []int{201, 204, 307, 400, 403, 404, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			// Given.
			var calls atomic.Int32
			a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "17")
				w.WriteHeader(status)
			})
			caller := netip.MustParseAddr("203.0.113.1")
			// When.
			for range 2 {
				_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: caller})
				expected := 503
				if status == 429 {
					expected = 429
					var failure *AuthenticationError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, "17", failure.RetryAfter)
				}
				authStatus(t, err, expected)
			}
			// Then.
			require.Equal(t, int32(2), calls.Load())
		})
	}
}

func TestHostedKeyNeverRetriesAPIAuthorizationFailure(t *testing.T) {
	// Given.
	var calls atomic.Int32
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api-keys/current" {
			keyReply(w, `[]`)
			return
		}
		calls.Add(1)
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED"}`)
	})
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	// When.
	err = Do(context.Background(), provider, func(client *api.Client) error {
		return client.Do(t.Context(), http.MethodPost, "/probe", nil, struct{}{}, nil)
	})
	// Then.
	require.True(t, Unauthorized(err))
	require.Equal(t, int32(1), calls.Load())
}
