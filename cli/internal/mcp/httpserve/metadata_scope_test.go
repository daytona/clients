// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func oauthTestConfig(advertise bool) Config {
	config := testConfig("https://api.example")
	config.OAuth = OAuthConfig{Issuer: "https://auth.example", ClientID: "client", ClientSecret: "fixture",
		APIResource: "https://api.example", AdvertiseScope: advertise}
	config.RelaySecret = strings.Repeat("ab", 32)
	return config
}

func resourceMetadata(t *testing.T, config Config) map[string]json.RawMessage {
	t.Helper()
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(handler.Close)
	documents := make([]map[string]json.RawMessage, 0, 2)
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://mcp.example"+path, nil))
		require.Equal(t, http.StatusOK, recorder.Code, path)
		var document map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document), path)
		documents = append(documents, document)
	}
	require.Equal(t, documents[0], documents[1], "both metadata paths serve one document")
	return documents[0]
}

func TestResourceMetadataListsTheSandboxAccessScopeWhenAdvertised(t *testing.T) {
	// Given: hosted OAuth with the scope advertised.
	config := oauthTestConfig(true)
	// When.
	document := resourceMetadata(t, config)
	// Then: clients discover the scope the platform requires, and keep refresh tokens.
	require.JSONEq(t, `["sandboxes-access","offline_access"]`, string(document["scopes_supported"]))
	require.JSONEq(t, `["https://auth.example"]`, string(document["authorization_servers"]))
}

func TestResourceMetadataOmitsScopesUntilAdvertised(t *testing.T) {
	// Given: hosted OAuth without the switch, and an API-key-only server.
	for name, config := range map[string]Config{"oauth": oauthTestConfig(false), "api key only": testConfig("https://api.example")} {
		t.Run(name, func(t *testing.T) {
			// When.
			document := resourceMetadata(t, config)
			// Then: clients keep requesting what they request today.
			require.NotContains(t, document, "scopes_supported")
		})
	}
}

func TestResourceMetadataPointsAtTheMCPDocumentation(t *testing.T) {
	for name, config := range map[string]Config{"oauth": oauthTestConfig(true), "api key only": testConfig("https://api.example")} {
		t.Run(name, func(t *testing.T) {
			// When.
			document := resourceMetadata(t, config)
			// Then.
			require.JSONEq(t, `"https://www.daytona.com/docs/mcp"`, string(document["resource_documentation"]))
		})
	}
}

func TestAdvertisedScopeRequiresHostedOAuth(t *testing.T) {
	// Given: the switch on a server with no authorization server.
	config := testConfig("https://api.example")
	config.OAuth.AdvertiseScope = true
	// When.
	_, err := New(t.Context(), config)
	// Then.
	require.ErrorIs(t, err, ErrConfiguration)
	require.ErrorContains(t, err, "DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE")
}
