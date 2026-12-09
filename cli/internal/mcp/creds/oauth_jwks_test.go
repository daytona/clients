// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthRotatesUnknownSigningKeyAfterCooldown(t *testing.T) {
	// Given: the issuer rotated its key immediately after our initial fetch.
	r := newOAuthRig(t)
	require.NoError(t, r.a.Warmup(t.Context()))
	r.jwksKeyID.Store("key-two")
	parts := strings.Split(r.clientToken(nil), ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, json.Unmarshal(raw, &claims))
	bearer := r.sign(claims, map[string]any{"alg": "RS256", "kid": "key-two"})
	_, _, err = r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
	authStatus(t, err, 401)
	require.Equal(t, int32(1), r.jwksCalls.Load())
	r.clock.add(30 * time.Second)
	// When.
	_, _, err = r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
	// Then.
	require.NoError(t, err)
	require.Equal(t, int32(2), r.jwksCalls.Load())
}

func TestHostedOAuthExpiredJWKSHasBoundedGraceAfterFailedRefresh(t *testing.T) {
	// Given: the initial JWKS is past its hour and the issuer is unavailable.
	r := newOAuthRig(t)
	require.NoError(t, r.a.Warmup(t.Context()))
	r.clock.add(time.Hour)
	r.jwksStatus.Store(503)
	// When.
	_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	// Then.
	require.NoError(t, err)
	require.Equal(t, int32(1), r.exchangeCalls.Load())
	require.Equal(t, int32(2), r.jwksCalls.Load())
	// Once grace ends, stale keys cannot authenticate any request.
	r.clock.add(5 * time.Minute)
	_, _, err = r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	authStatus(t, err, 503)
}

func TestHostedOAuthReadinessFollowsTheFirstKeyFetch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		refresh bool
	}{
		{"fresh", time.Hour - time.Second, false},
		{"expired", time.Hour, false},
		{"failed refresh", time.Hour + 6*time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: initial keys were fetched successfully, then time elapsed.
			r := newOAuthRig(t)
			require.NoError(t, r.a.Warmup(t.Context()))
			r.clock.add(tc.elapsed)
			if tc.refresh {
				r.jwksStatus.Store(503)
				require.Error(t, r.a.Warmup(t.Context()))
			}

			// When.
			ready := r.a.Ready()

			// Then: the pod stays in service; a key-set outage fails only
			// OAuth requests, which every replica would fail alike.
			require.True(t, ready)
			if tc.refresh {
				_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
				authStatus(t, err, 503)
			}
		})
	}
}
