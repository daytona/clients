// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostedAuthenticatorRejectsMalformedURLAuthorities(t *testing.T) {
	for _, field := range []string{"api", "issuer", "resource", "audience"} {
		t.Run(field, func(t *testing.T) {
			for _, authority := range []string{":443", "example.test:65536", "example.test:0", "example.test:", "example.test:bad"} {
				t.Run(authority, func(t *testing.T) {
					// Given: an otherwise complete configuration with a malformed URL.
					options := AuthenticatorOptions{APIBase: "https://api.example.test",
						OAuthIssuer: "https://auth.example.test", OAuthClientID: "client", OAuthClientSecret: "secret",
						APIResource: "https://api.example.test", MCPAudience: "https://mcp.example.test/mcp"}
					value := "https://" + authority
					switch field {
					case "api":
						options.APIBase = value
					case "issuer":
						options.OAuthIssuer = value
					case "resource":
						options.APIResource = value
					case "audience":
						options.MCPAudience = value
					}

					// When.
					_, err := NewAuthenticator(options)

					// Then: fail startup, rather than later authentication requests.
					require.ErrorIs(t, err, errAuthConfig)
				})
			}
		})
	}
}

func TestHostedAuthenticatorAcceptsExplicitURLPorts(t *testing.T) {
	for _, endpoint := range []string{"https://example.test:443/base/", "http://localhost:8080", "http://[::1]:8080", "https://[2001:db8::1]:8443/base"} {
		t.Run(endpoint, func(t *testing.T) {
			// Given.
			options := AuthenticatorOptions{APIBase: endpoint, OAuthIssuer: endpoint,
				OAuthClientID: "client", OAuthClientSecret: "secret", APIResource: endpoint, MCPAudience: endpoint}

			// When.
			_, err := NewAuthenticator(options)

			// Then: port validation preserves supported DNS, IPv6, and subpath URLs.
			require.NoError(t, err)
		})
	}
}
