// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
)

const (
	scopeRefusal = `{"code":"FORBIDDEN","message":"This connection was not granted access to Daytona sandboxes. Reconnect it in your MCP client and approve the requested access.","source":"API"}`
	emailRefusal = `{"code":"EMAIL_ACCESS_DENIED","message":"Access from this email address is not allowed.","source":"API"}`
	otherRefusal = `{"code":"FORBIDDEN","message":"Sign in to Daytona once, then connect again.","source":"API"}`
	// The scope refusal's text under another code is not the scope refusal.
	sameTextRefusal = `{"code":"EMAIL_ACCESS_DENIED","message":"This connection was not granted access to Daytona sandboxes. Reconnect it in your MCP client and approve the requested access.","source":"API"}`
)

func requiringScope(t *testing.T, r *oauthRig, scope string) {
	t.Helper()
	a, err := NewAuthenticator(AuthenticatorOptions{APIBase: r.apiServer.URL, OAuthIssuer: r.authServer.URL,
		OAuthClientID: "mcp-client", OAuthClientSecret: "fixture-secret", APIResource: r.apiServer.URL,
		MCPAudience: "https://mcp.example.test/mcp", RequiredScope: scope, Now: r.clock.now})
	require.NoError(t, err)
	r.a = a
}

func TestScopeClaimGrantsOnlyAnExactSpaceDelimitedEntry(t *testing.T) {
	for raw, want := range map[string]bool{
		`"sandboxes-access"`:                       true,
		`"openid offline_access sandboxes-access"`: true,
		`"sandboxes-access-all"`:                   false,
		`"SANDBOXES-ACCESS"`:                       false,
		`"openid,sandboxes-access"`:                false,
		`"openid\tsandboxes-access"`:               false,
		`""`:                                       false,
		`null`:                                     false,
		`["sandboxes-access"]`:                     false,
		`{"sandboxes-access":true}`:                false,
		``:                                         false,
	} {
		// Given / When.
		got := oauthClaims{Scope: json.RawMessage(raw)}.grants("sandboxes-access")
		// Then.
		require.Equal(t, want, got, raw)
	}
}

func TestHostedOAuthRefusalWithoutRequiredScopeAsksToAuthorizeAgain(t *testing.T) {
	for name, scope := range map[string]any{"absent": nil, "other scopes": "openid offline_access", "not a string": []string{"sandboxes-access"}} {
		t.Run(name, func(t *testing.T) {
			// Given: the platform refuses the exchange, and the token lacks the scope.
			r := newOAuthRig(t)
			requiringScope(t, r, "sandboxes-access")
			r.projectStatus.Store(http.StatusForbidden)
			r.projectBody.Store(scopeRefusal)
			changes := map[string]any{}
			if scope != nil {
				changes["scope"] = scope
			}
			// When.
			_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(changes)})
			// Then: admission fails as a step-up, not as an invalid credential.
			var failure *AuthenticationError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, http.StatusForbidden, failure.Status)
			require.True(t, failure.InsufficientScope())
			require.Equal(t, InsufficientScopeMessage, failure.Error())
			var typed *api.APIError
			require.ErrorAs(t, err, &typed)
			require.Equal(t, "FORBIDDEN", typed.Code)
		})
	}
}

func TestHostedOAuthRefusalStaysAToolErrorWhenReauthorizingCannotHelp(t *testing.T) {
	for name, tc := range map[string]struct {
		required string
		status   int
		body     string
		scope    any
	}{
		"scope granted":             {"sandboxes-access", http.StatusForbidden, scopeRefusal, "openid sandboxes-access"},
		"no scope required":         {"", http.StatusForbidden, scopeRefusal, nil},
		"not found":                 {"sandboxes-access", http.StatusNotFound, "", nil},
		"email gate":                {"sandboxes-access", http.StatusForbidden, emailRefusal, nil},
		"another forbidden refusal": {"sandboxes-access", http.StatusForbidden, otherRefusal, nil},
		"scope text, another code":  {"sandboxes-access", http.StatusForbidden, sameTextRefusal, nil},
	} {
		t.Run(name, func(t *testing.T) {
			// Given.
			r := newOAuthRig(t)
			requiringScope(t, r, tc.required)
			r.projectStatus.Store(int32(tc.status))
			if tc.body != "" {
				r.projectBody.Store(tc.body)
			}
			changes := map[string]any{}
			if tc.scope != nil {
				changes["scope"] = tc.scope
			}
			// When.
			provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(changes)})
			// Then: admitted; tools see the refusal, marked as the exchange's.
			require.NoError(t, err)
			_, err = provider.API(t.Context())
			var refused *ExchangeRefusal
			require.ErrorAs(t, err, &refused)
			var typed *api.APIError
			require.ErrorAs(t, err, &typed)
			require.Equal(t, tc.status, typed.Status)
			if tc.body != "" {
				var want api.APIError
				require.NoError(t, json.Unmarshal([]byte(tc.body), &want))
				require.Equal(t, want.Message, typed.Message, "the platform's own reason reaches the tool")
			}
		})
	}
}

func TestMalformedScopeClaimDoesNotInvalidateTheToken(t *testing.T) {
	// Given: a signed token whose scope claim has another type.
	r := newOAuthRig(t)
	requiringScope(t, r, "sandboxes-access")
	// When.
	_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(map[string]any{"scope": []int{1}})})
	// Then: the exchange succeeds, so the platform decides.
	require.NoError(t, err)
}
