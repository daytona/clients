// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, parameter string
		config          PolicyConfig
	}{
		{"missing port", "listen", PolicyConfig{Listen: "127.0.0.1"}},
		{"empty port", "listen", PolicyConfig{Listen: "127.0.0.1:"}},
		{"negative port", "listen", PolicyConfig{Listen: "127.0.0.1:-1"}},
		{"overflow port", "listen", PolicyConfig{Listen: "127.0.0.1:65536"}},
		{"listen URL", "listen", PolicyConfig{Listen: "http://localhost:8080"}},
		{"missing public URL", "public-url", PolicyConfig{PublicURLExplicit: true}},
		{"relative public URL", "public-url", PolicyConfig{PublicURL: "/mcp"}},
		{"public scheme", "public-url", PolicyConfig{PublicURL: "ftp://example.com/mcp"}},
		{"public credentials", "public-url", PolicyConfig{PublicURL: "https://user:pass@example.com/mcp"}},
		{"public query", "public-url", PolicyConfig{PublicURL: "https://example.com/mcp?api_writes=1"}},
		{"empty public query", "public-url", PolicyConfig{PublicURL: "https://example.com/mcp?"}},
		{"public fragment", "public-url", PolicyConfig{PublicURL: "https://example.com/mcp#fragment"}},
		{"public port", "public-url", PolicyConfig{PublicURL: "https://example.com:99999/mcp"}},
		{"public escape", "public-url", PolicyConfig{PublicURL: "https://%zz/mcp"}},
		{"origin wildcard", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"*"}}},
		{"origin empty", "allowed-origin", PolicyConfig{AllowedOrigins: []string{""}}},
		{"origin path", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"https://example.com/"}}},
		{"origin credentials", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"https://user@example.com"}}},
		{"origin query", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"https://example.com?x=y"}}},
		{"origin fragment", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"https://example.com#x"}}},
		{"origin escape", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"https://%zz"}}},
		{"origin port", "allowed-origin", PolicyConfig{AllowedOrigins: []string{"https://example.com:99999"}}},
		{"invalid prefix", "trusted-proxy", PolicyConfig{TrustedProxies: []netip.Prefix{{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given / When.
			policy, err := NewPolicy(tc.config)

			// Then.
			require.Nil(t, policy)
			var local *ConfigurationError
			require.ErrorAs(t, err, &local)
			require.Equal(t, tc.parameter, local.Parameter)
		})
	}
}

func TestPolicyOwnsOriginConfiguration(t *testing.T) {
	// Given: a caller retains the mutable configuration slice.
	origins := []string{"https://inspector.example", "null"}
	p, err := NewPolicy(PolicyConfig{AllowedOrigins: origins})
	require.NoError(t, err)
	origins[0] = "https://other.example"
	handler := p.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	for _, origin := range []string{"https://inspector.example", "null"} {
		t.Run(origin, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/mcp", nil)
			req.Header.Set("Origin", origin)
			rec := httptest.NewRecorder()

			// When.
			handler.ServeHTTP(rec, req)

			// Then: subsequent config mutation has not changed admission.
			require.Equal(t, http.StatusAccepted, rec.Code)
			require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}
