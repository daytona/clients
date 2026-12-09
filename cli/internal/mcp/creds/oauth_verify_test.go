// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthVerifiesClaims(t *testing.T) {
	r := newOAuthRig(t)
	now := r.clock.now().Unix()
	for name, changes := range map[string]map[string]any{
		"issuer": {"iss": "https://other.example.test"}, "audience": {"aud": "elsewhere"},
		"expired": {"exp": now}, "iat_future": {"iat": now + 61}, "iat_missing": {"iat": nil},
		"nbf_future": {"nbf": now + 61}, "exp_missing": {"exp": nil}, "subject_missing": {"sub": ""},
		"client_missing": {"client_id": ""}, "agent": {"sub_profile": "ai_agent"},
		"empty_organization": {"org_id": ""},
		"profile_object":     {"sub_profile": map[string]string{"type": "ai_agent"}},
		"aud_null":           {"aud": nil}, "aud_numbers": {"aud": []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			// Given.
			token := r.clientToken(changes)
			// When.
			_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: token})
			// Then.
			authStatus(t, err, 401)
		})
	}
	require.Zero(t, r.exchangeCalls.Load())
}

func TestHostedOAuthRejectsWrongAlgorithmAndSignature(t *testing.T) {
	r := newOAuthRig(t)
	token := r.clientToken(nil)
	parts := strings.Split(token, ".")
	for name, bearer := range map[string]string{
		"none":        base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"key-one"}`)) + "." + parts[1] + ".",
		"hs256":       base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","kid":"key-one"}`)) + "." + parts[1] + "." + parts[2],
		"signature":   parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 256)),
		"missing_kid": base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + parts[1] + "." + parts[2],
		"critical":    base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"key-one","crit":["foo"]}`)) + "." + parts[1] + "." + parts[2],
		"oversized":   strings.Repeat("a", 32769),
	} {
		t.Run(name, func(t *testing.T) {
			// Given/When: malformed or cryptographically invalid input.
			_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
			// Then.
			authStatus(t, err, 401)
		})
	}
	require.Zero(t, r.exchangeCalls.Load())
}

func TestHostedOAuthUnknownKeyFloodIsRateLimited(t *testing.T) {
	// Given: a healthy initial key set.
	r := newOAuthRig(t)
	require.NoError(t, r.a.Warmup(t.Context()))
	token := strings.Split(r.clientToken(nil), ".")
	r.clock.add(30 * time.Second)
	// When: a thousand different unknown key IDs arrive concurrently.
	var wg sync.WaitGroup
	for i := range 1000 {
		wg.Go(func() {
			header := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"alg":"RS256","kid":"unknown-%d"}`, i))
			_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: header + "." + token[1] + "." + token[2]})
			var failure *AuthenticationError
			if !errors.As(err, &failure) || failure.Status != 401 {
				t.Errorf("unknown kid status = %v", err)
			}
		})
	}
	wg.Wait()
	// Then: one refresh for the entire thirty-second window.
	require.Equal(t, int32(2), r.jwksCalls.Load())
	require.Zero(t, r.exchangeCalls.Load())
}

func TestHostedOAuthJWKSUnavailableIsNotInvalidCredential(t *testing.T) {
	// Given.
	r := newOAuthRig(t)
	r.jwksStatus.Store(503)
	require.False(t, r.a.Ready())
	// When.
	_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	// Then.
	authStatus(t, err, 503)
	require.False(t, r.a.Ready())
	r.jwksStatus.Store(0)
	r.clock.add(30 * time.Second)
	require.NoError(t, r.a.Warmup(t.Context()))
	require.True(t, r.a.Ready())
}
