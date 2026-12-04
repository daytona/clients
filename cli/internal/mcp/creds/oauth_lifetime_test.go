// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
)

func TestHostedOAuthShortProjectTokenRefreshesBeforeMint(t *testing.T) {
	// Given: a cached five-minute project token has 179 seconds remaining.
	r := newOAuthRig(t)
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	r.clock.add(121 * time.Second)
	// When.
	access, err := provider.Sandbox(t.Context(), "s1")
	// Then: one fresh project token, bounded by the original exchange deadline.
	require.NoError(t, err)
	require.Equal(t, int32(2), r.projectCalls.Load())
	require.Equal(t, int32(1), r.mintCalls.Load())
	require.LessOrEqual(t, access.ExpiresAt.Sub(r.clock.now()), 179*time.Second)
}

func TestHostedOAuthSandboxCacheRefreshMargin(t *testing.T) {
	// Given: a long-lived sandbox mint is capped by the project JWT.
	r := newOAuthRig(t)
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	first, err := provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	require.LessOrEqual(t, first.ExpiresAt.Sub(r.clock.now()), 5*time.Minute)
	r.clock.add(239 * time.Second)
	cached, err := provider.Sandbox(t.Context(), "s1")
	require.NoError(t, err)
	require.Equal(t, first.Token, cached.Token)
	r.clock.add(2 * time.Second)
	// When.
	fresh, err := provider.Sandbox(t.Context(), "s1")
	// Then.
	require.NoError(t, err)
	require.NotEqual(t, first.Token, fresh.Token)
	require.Equal(t, int32(2), r.mintCalls.Load())
	require.Equal(t, int32(1), r.exchangeCalls.Load())
}

func TestHostedOAuthPreviouslyBuiltClientCannotExtendRevocationWindow(t *testing.T) {
	// Given: a client is obtained before revocation and held across the deadline.
	r := newOAuthRig(t)
	r.projectLifetime = time.Hour
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	client, err := provider.API(t.Context())
	require.NoError(t, err)
	r.exchangeStatus.Store(400)
	r.clock.add(301 * time.Second)
	// When.
	err = client.Do(t.Context(), http.MethodGet, "/probe", nil, nil, nil)
	// Then: no stale project token is dispatched.
	authStatus(t, err, 401)
	var toolError *api.APIError
	require.ErrorAs(t, err, &toolError)
	require.Equal(t, "UNAUTHORIZED", toolError.Code)
	require.Zero(t, r.probeCalls.Load())
}

func TestHostedOAuthClientExpiryBoundsCachedProject(t *testing.T) {
	// Given: another source bearer for the same identity created a long-lived cache.
	r := newOAuthRig(t)
	r.projectLifetime = time.Hour
	long, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	require.NotNil(t, long)
	short, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(map[string]any{
		"exp": r.clock.now().Add(70 * time.Second).Unix(),
	})})
	require.NoError(t, err)
	r.clock.add(71 * time.Second)
	// When.
	_, err = short.API(t.Context())
	// Then: a shared identity's longer-lived entry cannot bypass source expiry.
	authStatus(t, err, 401)
}

func TestHostedOAuthSandboxAccessIsCappedByCurrentBearer(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(map[bool]string{false: "mint", true: "cache hit"}[cached], func(t *testing.T) {
			// Given: a longer bearer warmed the shared project credential.
			r := newOAuthRig(t)
			long, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
			require.NoError(t, err)
			if cached {
				_, err = long.Sandbox(t.Context(), "s1")
				require.NoError(t, err)
			}
			expiry := r.clock.now().Add(70 * time.Second)
			short, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(map[string]any{"exp": expiry.Unix()})})
			require.NoError(t, err)
			// When.
			access, err := short.Sandbox(t.Context(), "s1")
			// Then: neither shared project nor sandbox credentials extend this bearer.
			require.NoError(t, err)
			require.False(t, access.ExpiresAt.After(expiry))
		})
	}
}

func TestHostedOAuthExchangeFailuresDistinguishInvalidAndUnavailable(t *testing.T) {
	for _, status := range []int32{400, 401, 429, 503} {
		t.Run(http.StatusText(int(status)), func(t *testing.T) {
			// Given.
			r := newOAuthRig(t)
			r.exchangeStatus.Store(status)
			// When.
			_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
			// Then.
			expected := 503
			switch status {
			case 400:
				expected = 401
			case 429:
				expected = 429
			}
			authStatus(t, err, expected)
			require.Zero(t, r.projectCalls.Load())
		})
	}
}

func TestHostedOAuthProjectUnauthorizedRefreshesConnectOnlyOnce(t *testing.T) {
	// Given: the API rejects both exchanged Connect tokens.
	r := newOAuthRig(t)
	r.projectStatus.Store(401)
	// When.
	_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	// Then.
	authStatus(t, err, 401)
	require.Equal(t, int32(2), r.projectCalls.Load())
	require.Equal(t, int32(2), r.exchangeCalls.Load())
}
