// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedKeyIncompletePermissionsNeverBecomeKnownDenial(t *testing.T) {
	for _, permissions := range []string{"null", `[null]`, `[""]`, `"read:secrets"`} {
		t.Run(permissions, func(t *testing.T) {
			// Given.
			var calls atomic.Int32
			a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				keyReply(w, permissions)
			})
			// When.
			for range 2 {
				_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
				authStatus(t, err, 503)
			}
			// Then.
			require.Equal(t, int32(2), calls.Load())
		})
	}
}

func TestHostedKeyBuiltClientRechecksBeforeSending(t *testing.T) {
	// Given.
	clock := newAuthClock()
	var revoked atomic.Bool
	var probes atomic.Int32
	a, _ := keyAuthenticator(t, clock, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api-keys/current" {
			if revoked.Load() {
				w.WriteHeader(401)
				return
			}
			keyReply(w, `[]`)
			return
		}
		probes.Add(1)
	})
	provider, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	client, err := provider.API(t.Context())
	require.NoError(t, err)
	revoked.Store(true)
	clock.add(5 * time.Minute)
	// When.
	err = client.Do(t.Context(), "GET", "/probe", nil, nil, nil)
	// Then.
	authStatus(t, err, 401)
	require.Zero(t, probes.Load())
}

func TestHostedKeyCancelledSharedLookupCanBeRetried(t *testing.T) {
	// Given: the first lookup is cancelled by its originating request.
	started := make(chan struct{})
	var calls atomic.Int32
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-r.Context().Done()
			return
		}
		keyReply(w, `[]`)
	})
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	go func() {
		_, _, err := a.Authenticate(ctx, AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
		finished <- err
	}()
	<-started
	cancel()
	require.Error(t, <-finished)
	// When.
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	// Then.
	require.NoError(t, err)
	require.Equal(t, int32(2), calls.Load())
}

func TestHostedAuthenticationNeverFollowsAPIRedirect(t *testing.T) {
	// Given.
	var redirected atomic.Int32
	_, destination := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		keyReply(w, `[]`)
	})
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	})
	// When.
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	// Then.
	authStatus(t, err, 503)
	require.Zero(t, redirected.Load())
}

func TestHostedKeyRejectsOversizedSuccess(t *testing.T) {
	// Given.
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%q,"project_id":%q,"context":{"org_id":%q,"project_name":"default"},"project_permissions":[],"name":%q}`,
			testKeyID, testProject, testOrg, strings.Repeat("x", 128<<10))
	})
	// When.
	_, _, err := a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "dtn_test", Caller: netip.MustParseAddr("203.0.113.1")})
	// Then.
	authStatus(t, err, 503)
}
