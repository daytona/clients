// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"net/netip"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthOverwritesCallerAndPreservesRequestIdentity(t *testing.T) {
	// Given: an outer request has a caller context, but OAuth must attest none.
	r := newOAuthRig(t)
	var mu sync.Mutex
	var addresses []netip.Addr
	var agents []string
	r.a.options.APITransport = callerCaptureTransport(&mu, &addresses, &agents)
	ctx := context.WithValue(t.Context(), callerAddressKey{}, netip.MustParseAddr("203.0.113.9"))
	provider, _, err := r.a.Authenticate(WithClientIdentity(ctx, "initialize/1"), AuthenticationRequest{Bearer: r.clientToken(nil), Caller: netip.MustParseAddr("203.0.113.9")})
	require.NoError(t, err)
	mu.Lock()
	addresses, agents = nil, nil
	mu.Unlock()
	// When.
	client, err := provider.API(WithClientIdentity(ctx, "call/2"))
	require.NoError(t, err)
	require.NoError(t, client.Do(WithClientIdentity(ctx, "call/2"), "GET", "/probe", nil, nil, nil))
	// Then.
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, addresses, 1)
	require.False(t, addresses[0].IsValid())
	require.Contains(t, agents[0], "(call/2)")
}

func TestHostedAuthObserversOnlyReceiveFixedLabels(t *testing.T) {
	// Given: observers receive cache and authentication activity.
	r := newOAuthRig(t)
	var mu sync.Mutex
	names := make(map[string]bool)
	var outcomes []string
	var kinds []Kind
	r.a.options.ObserveCache = func(name string, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		names[name] = true
	}
	r.a.options.ObserveAuth = func(kind Kind, outcome string) {
		mu.Lock()
		defer mu.Unlock()
		kinds = append(kinds, kind)
		outcomes = append(outcomes, outcome)
	}
	// When.
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	_, err = provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	_, _, err = r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: "invalid-input"})
	authStatus(t, err, http.StatusUnauthorized)
	// Then.
	mu.Lock()
	defer mu.Unlock()
	require.ElementsMatch(t, []string{"valid", "invalid"}, outcomes)
	require.Equal(t, []Kind{KindOAuth, ""}, kinds)
	require.Equal(t, map[string]bool{"jwks": true, "authkit_exchange": true, "project_token": true, "sandbox_token": true}, names)
}

func TestHostedAPIOnlyAuthenticatorIsImmediatelyReady(t *testing.T) {
	// Given.
	a, _ := keyAuthenticator(t, newAuthClock(), func(w http.ResponseWriter, _ *http.Request) { keyReply(w, `[]`) })
	// When.
	err := a.Warmup(t.Context())
	// Then.
	require.NoError(t, err)
	require.True(t, a.Ready())
}

func TestRateLimitPassesOnOnlyARetryAfterInItsOwnForms(t *testing.T) {
	for raw, want := range map[string]string{
		"":                              "",
		"30":                            "30",
		" 7 ":                           "7",
		"Wed, 02 Dec 2026 12:00:00 GMT": "Wed, 02 Dec 2026 12:00:00 GMT",
		"dtn" + "_echoed-credential":    "1",
		"Inf":                           "1",
		"-5":                            "1",
		"99999999999":                   "1",
		"00000000030":                   "30",
		"000":                           "0",
	} {
		t.Run(raw, func(t *testing.T) {
			// When: an upstream answers 429 with this Retry-After.
			var failure *AuthenticationError
			require.ErrorAs(t, authLimited(raw), &failure)
			// Then.
			require.Equal(t, want, failure.RetryAfter)
		})
	}
}
