// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/daytona/clients/cli/gen/api"
)

func TestOAuthRejectsExplicitNullOrNonBooleanB64Header(t *testing.T) {
	for _, encoded := range []any{nil, "true", false, 1} {
		t.Run(fmt.Sprintf("%v", encoded), func(t *testing.T) {
			// Given: a correctly signed JWT with a malformed or unsupported b64 header.
			rig := newOAuthRig(t)
			bearer := rig.sign(map[string]any{
				"iss": rig.authServer.URL, "aud": "https://mcp.example.test/mcp", "sub": "user-one",
				"client_id": "client-one", "exp": rig.clock.now().Add(time.Hour).Unix(), "iat": rig.clock.now().Unix(),
			}, map[string]any{"alg": "RS256", "kid": "key-one", "b64": encoded})
			// When.
			_, _, err := rig.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
			// Then: even a valid signature cannot admit a malformed protected header.
			authStatus(t, err, http.StatusUnauthorized)
			require.Zero(t, rig.exchangeCalls.Load())
		})
	}
}

func TestOAuthAllowsOnlySixtySecondsOfIssuedAndNotBeforeSkew(t *testing.T) {
	for _, offset := range []int64{1, 60, 61} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			// Given: issuer time differs slightly, without relaxing token expiry.
			rig := newOAuthRig(t)
			token := rig.clientToken(map[string]any{"iat": rig.clock.now().Unix() + offset, "nbf": rig.clock.now().Unix() + offset})
			// When.
			_, err := rig.a.oauth.verify(t.Context(), token, rig.a.options.MCPAudience)
			// Then.
			if offset <= 60 {
				require.NoError(t, err)
			} else {
				authStatus(t, err, http.StatusUnauthorized)
			}
		})
	}
}

func TestOAuthProjectLifetimeStartsAtResponseReceipt(t *testing.T) {
	// Given: obtaining a short-lived project token takes longer than its expires_in.
	rig := newOAuthRig(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rig.clock.add(10 * time.Second)
		token := rig.sign(map[string]any{"aud": "daytona:api", "project_id": testProject,
			"org_id": testOrg, "exp": rig.clock.now().Add(time.Minute).Unix()}, map[string]any{"alg": "RS256"})
		require.NoError(t, json.NewEncoder(w).Encode(gen.TokenExchange{
			AccessToken: token, TokenType: "Bearer", IssuedTokenType: accessType, ExpiresIn: 5,
		}))
	}))
	defer upstream.Close()
	rig.a.options.APIBase = upstream.URL
	// When.
	provider, _, err := rig.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: rig.clientToken(nil)})
	// Then: the returned token still has its server-declared lifetime.
	require.NoError(t, err)
	oauth, ok := provider.(*OAuth)
	require.True(t, ok)
	token, err := oauth.token(t.Context())
	require.NoError(t, err)
	require.Equal(t, 5*time.Second, token.expires.Sub(rig.clock.now()))
}
