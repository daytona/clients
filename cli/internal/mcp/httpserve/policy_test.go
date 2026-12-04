// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyOriginMatrix(t *testing.T) {
	for _, listener := range []struct {
		name, listen, publicURL, host string
		explicit, public              bool
	}{
		{"default", "", "", "localhost:8080", false, false},
		{"loopback", "127.0.0.1:8080", "", "127.0.0.1:8080", false, false},
		{"ipv6 loopback", "[::1]:8080", "", "[::1]:8080", false, false},
		{"mapped loopback", "[::ffff:127.0.0.1]:8080", "", "127.0.0.1:8080", false, false},
		{"named loopback", "localhost:8080", "https://mcp.example/mcp", "mcp.example", true, false},
		{"absolute loopback name", "localhost.:8080", "https://mcp.example/mcp", "mcp.example", true, false},
		{"loopback proxy", "127.0.0.1:8080", "https://mcp.example/mcp", "mcp.example", true, false},
		{"wildcard default", "0.0.0.0:8080", "", "localhost:8080", false, false},
		{"wildcard derived URL", "0.0.0.0:8080", "http://0.0.0.0:8080/mcp", "localhost:8080", false, false},
		{"empty wildcard", ":8080", "", "localhost:8080", false, false},
		{"private listener", "10.0.0.1:8080", "", "10.0.0.1:8080", false, false},
		{"public IPv4", "0.0.0.0:8080", "https://mcp.example/mcp", "mcp.example", true, true},
		{"public IPv6", "[::]:8080", "https://mcp.example/mcp", "mcp.example", true, true},
	} {
		for _, origin := range []struct {
			name    string
			headers []string
			allowed bool
		}{
			{"absent", nil, true},
			{"allowlisted", []string{"https://inspector.example"}, true},
			{"other", []string{"https://other.example"}, false},
			{"null", []string{"null"}, false},
			{"empty", []string{""}, false},
			{"multiple", []string{"https://inspector.example", "https://other.example"}, false},
			{"lookalike", []string{"https://inspector.example.evil"}, false},
			{"different port", []string{"https://inspector.example:444"}, false},
		} {
			t.Run(listener.name+"/"+origin.name, func(t *testing.T) {
				// Given: allowed origins never enable wildcard CORS on a private listener.
				p, err := NewPolicy(PolicyConfig{
					Listen: listener.listen, PublicURL: listener.publicURL, PublicURLExplicit: listener.explicit,
					AllowedOrigins: []string{"https://inspector.example"},
				})
				require.NoError(t, err)
				called := false
				handler := p.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					called = true
					w.WriteHeader(http.StatusAccepted)
				}))
				req := httptest.NewRequest(http.MethodPost, "http://"+listener.host+"/mcp", nil)
				for _, value := range origin.headers {
					req.Header.Add("Origin", value)
				}
				rec := httptest.NewRecorder()

				// When: no credential is supplied; the inner handler owns authentication.
				handler.ServeHTTP(rec, req)

				// Then.
				allowed := listener.public || origin.allowed
				require.Equal(t, allowed, called)
				if allowed {
					require.Equal(t, http.StatusAccepted, rec.Code)
				} else {
					require.Equal(t, http.StatusForbidden, rec.Code)
				}
				if listener.public {
					require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
				} else {
					require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
				}
				require.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"))
			})
		}
	}
}

func TestPolicyHostBoundary(t *testing.T) {
	for _, tc := range []struct {
		host    string
		allowed bool
	}{
		{"127.0.0.1:8080", true},
		{"127.0.0.2:8080", true},
		{"[::1]:8080", true},
		{"[::ffff:127.0.0.1]:8080", true},
		{"localhost:8080", true},
		{"LOCALHOST:8080", true},
		{"localhost.:8080", true},
		{"mcp.example:8443", true},
		{"MCP.EXAMPLE:8443", true},
		{"mcp.example:8444", false},
		{"mcp.example", false},
		{"other.example:8080", false},
		{"localhost.evil:8080", false},
		{"127.0.0.1.evil:8080", false},
		{"user@localhost:8080", false},
		{"localhost:8080/evil", false},
		{"localhost:8080?evil", false},
		{"localhost:8080#evil", false},
		{"localhost:99999", false},
		{"localhost:", false},
		{"localhost:bad", false},
		{"[localhost]:8080", false},
		{"[localhost]", false},
		{"::1", false},
		{".", false},
		{"", false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			// Given: a TLS reverse proxy targets a loopback listener.
			p, err := NewPolicy(PolicyConfig{
				Listen: "127.0.0.1:8080", PublicURL: "https://mcp.example:8443/mcp", PublicURLExplicit: true,
			})
			require.NoError(t, err)
			handler := p.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
			}))
			req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
			req.Host = tc.host
			req.Header.Set("X-Forwarded-Host", "mcp.example:8443")
			rec := httptest.NewRecorder()

			// When.
			handler.ServeHTTP(rec, req)

			// Then: forwarding headers cannot bypass the Host check.
			status := http.StatusForbidden
			if tc.allowed {
				status = http.StatusAccepted
			}
			require.Equal(t, status, rec.Code)
		})
	}
}
