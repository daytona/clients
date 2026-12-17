// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/sandboxtoken"
)

const refusedExchange = `{"code":"FORBIDDEN","message":"This connection was not granted access to Daytona sandboxes. Reconnect it in your MCP client and approve the requested access.","source":"API"}`

// refusingOAuthServer serves hosted OAuth against a platform that refuses
// every credential exchange with 403, and returns it with a signer for
// inbound client tokens.
func refusingOAuthServer(t *testing.T, advertise bool) (*Handler, func(scope any) string) {
	t.Helper()
	return refusingOAuthServerWith(t, advertise, refusedExchange)
}

const emailGateRefusal = `{"code":"EMAIL_ACCESS_DENIED","message":"Access from this email address is not allowed.","source":"API"}`

func refusingOAuthServerWith(t *testing.T, advertise bool, refusal string) (*Handler, func(scope any) string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	now := time.Now().Truncate(time.Second)
	sign := func(claims map[string]any) string {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"key"}`))
		body, err := json.Marshal(claims)
		require.NoError(t, err)
		input := header + "." + base64.RawURLEncoding.EncodeToString(body)
		digest := sha256.Sum256([]byte(input))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		require.NoError(t, err)
		return input + "." + base64.RawURLEncoding.EncodeToString(signature)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path != "/auth/token" {
			t.Errorf("unexpected API request: %s", req.URL.Path)
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, refusal)
	}))
	t.Cleanup(upstream.Close)
	var issuer string
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/oauth2/jwks":
			n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
			e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
			_, _ = fmt.Fprintf(w, `{"keys":[{"kty":"RSA","kid":"key","n":%q,"e":%q}]}`, n, e)
		case "/oauth2/token":
			exchanged := sign(map[string]any{"iss": issuer, "aud": upstream.URL, "sub": "user", "client_id": "client",
				"org_id": "org", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(), "act": map[string]string{"sub": "mcp"}})
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, exchanged)
		default:
			t.Errorf("unexpected issuer request: %s", req.URL.Path)
		}
	}))
	t.Cleanup(auth.Close)
	issuer = auth.URL
	config := testConfig(upstream.URL)
	config.Now = func() time.Time { return now }
	config.RelaySecret = strings.Repeat("00", 32)
	config.OAuth = OAuthConfig{Issuer: issuer, ClientID: "mcp", ClientSecret: "fixture", APIResource: upstream.URL, AdvertiseScope: advertise}
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(handler.Close)
	return handler, func(scope any) string {
		claims := map[string]any{"iss": issuer, "aud": "https://mcp.example/mcp", "sub": "user", "client_id": "client",
			"org_id": "org", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix()}
		if scope != nil {
			claims["scope"] = scope
		}
		return sign(claims)
	}
}

func callTool(handler *Handler, bearer string) *httptest.ResponseRecorder {
	request := toolRequest("https://mcp.example/mcp", "sandbox_list", `{}`)
	request.Header.Set("Authorization", "Bearer "+bearer)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestRefusedConnectionWithoutTheScopeIsAskedToAuthorizeAgain(t *testing.T) {
	// Given: the scope is advertised, and the platform refuses the exchange.
	handler, token := refusingOAuthServer(t, true)
	for name, scope := range map[string]any{"absent": nil, "other scopes": "openid offline_access", "not a string": []string{SandboxAccessScope}} {
		t.Run(name, func(t *testing.T) {
			// When: a connection authorized without the scope calls a tool.
			recorder := callTool(handler, token(scope))
			// Then: a step-up challenge for the advertised scopes, and the remedy as text.
			require.Equal(t, http.StatusForbidden, recorder.Code)
			require.Equal(t, `Bearer error="insufficient_scope", scope="sandboxes-access offline_access", resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp", error_description="This connection was not granted access to Daytona sandboxes. Reconnect it in your MCP client and approve the requested access."`,
				recorder.Header().Get("WWW-Authenticate"))
			require.Contains(t, recorder.Body.String(), "Reconnect it in your MCP client and approve the requested access.")
		})
	}
}

func TestRefusedExchangeStaysAToolErrorWhenReauthorizingCannotHelp(t *testing.T) {
	for name, tc := range map[string]struct {
		advertise bool
		scope     any
	}{
		"scope granted":        {true, "openid " + SandboxAccessScope},
		"scope not advertised": {false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			// Given.
			handler, token := refusingOAuthServer(t, tc.advertise)
			// When.
			recorder := callTool(handler, token(tc.scope))
			// Then: the platform's refusal reaches the model as a tool error.
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Empty(t, recorder.Header().Get("WWW-Authenticate"))
			require.Contains(t, recorder.Body.String(), `"isError":true`)
			require.Contains(t, recorder.Body.String(), "approve the requested access")
		})
	}
}

func TestOtherRefusalOfAConnectionWithoutTheScopeKeepsItsOwnMessage(t *testing.T) {
	// Given: the scope is advertised, the token lacks it, but the platform
	// refuses the exchange for another reason.
	handler, token := refusingOAuthServerWith(t, true, emailGateRefusal)
	// When.
	recorder := callTool(handler, token(nil))
	// Then: no step-up that re-authorizing cannot satisfy; the platform's
	// reason reaches the model as a tool error.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Empty(t, recorder.Header().Get("WWW-Authenticate"))
	require.Contains(t, recorder.Body.String(), `"isError":true`)
	require.Contains(t, recorder.Body.String(), "Access from this email address is not allowed.")
	require.NotContains(t, recorder.Body.String(), "approve the requested access")
}

func TestSandboxMCPRefusesHostedOAuthSettings(t *testing.T) {
	verifier, err := sandboxtoken.New(sandboxtoken.Config{Issuer: sandboxTestIssuer, JWKSURL: "https://keys.example/jwks"})
	require.NoError(t, err)
	base, err := url.Parse("http://proxy.example:9000")
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		oauth OAuthConfig
		relay string
	}{
		"DAYTONA_MCP_OAUTH_ISSUER":          {OAuthConfig{Issuer: "https://auth.example"}, ""},
		"DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE": {OAuthConfig{AdvertiseScope: true}, ""},
		"DAYTONA_MCP_OAUTH_CLIENT_ID":       {OAuthConfig{ClientID: "mcp"}, ""},
		"DAYTONA_MCP_OAUTH_CLIENT_SECRET":   {OAuthConfig{ClientSecret: "fixture"}, ""},
		"DAYTONA_MCP_API_RESOURCE":          {OAuthConfig{APIResource: "https://api.example"}, ""},
		"DAYTONA_MCP_RELAY_SECRET":          {OAuthConfig{}, strings.Repeat("00", 32)},
	} {
		t.Run(name, func(t *testing.T) {
			// Given: a hosted Daytona MCP setting on a Sandbox MCP configuration.
			config := Config{Policy: PolicyConfig{Listen: "0.0.0.0:8098"}, OAuth: tc.oauth, RelaySecret: tc.relay,
				Sandbox: &SandboxConfig{Verifier: verifier, Upstreams: map[string]*url.URL{"proxy.example": base}}}
			// When.
			_, err := New(t.Context(), config)
			// Then: refused by the handler itself, naming the setting.
			require.ErrorIs(t, err, ErrConfiguration)
			require.ErrorContains(t, err, "the Sandbox MCP takes no "+name)
		})
	}
}

func TestSandboxMCPRefusesTheOpenAIAppsChallenge(t *testing.T) {
	// Given: the Daytona MCP's domain-verification token on a Sandbox MCP
	// configuration, which serves no such path.
	verifier, err := sandboxtoken.New(sandboxtoken.Config{Issuer: sandboxTestIssuer, JWKSURL: "https://keys.example/jwks"})
	require.NoError(t, err)
	base, err := url.Parse("http://proxy.example:9000")
	require.NoError(t, err)
	config := Config{Policy: PolicyConfig{Listen: "0.0.0.0:8098"}, OpenAIAppsChallenge: "token",
		Sandbox: &SandboxConfig{Verifier: verifier, Upstreams: map[string]*url.URL{"proxy.example": base}}}
	// When.
	_, err = New(t.Context(), config)
	// Then: refused by the handler itself, naming the setting.
	require.ErrorIs(t, err, ErrConfiguration)
	require.ErrorContains(t, err, "the Sandbox MCP takes no DAYTONA_MCP_OPENAI_APPS_CHALLENGE")
}

func TestUnauthorizedChallengeNamesTheAdvertisedScopes(t *testing.T) {
	for _, advertise := range []bool{false, true} {
		t.Run(fmt.Sprint(advertise), func(t *testing.T) {
			// Given.
			handler, err := New(t.Context(), oauthTestConfig(advertise))
			require.NoError(t, err)
			defer handler.Close()
			request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
			request.Header.Del("Authorization")
			recorder := httptest.NewRecorder()
			// When.
			handler.ServeHTTP(recorder, request)
			// Then: clients take the challenge's scope over the metadata's.
			want := `Bearer resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`
			if advertise {
				want += `, scope="sandboxes-access offline_access"`
			}
			require.Equal(t, http.StatusUnauthorized, recorder.Code)
			require.Equal(t, want, recorder.Header().Get("WWW-Authenticate"))
		})
	}
}
