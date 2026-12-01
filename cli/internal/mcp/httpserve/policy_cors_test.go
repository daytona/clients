// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyPublicPreflightReflectsAllProtocolHeaders(t *testing.T) {
	for _, headers := range [][]string{
		{"authorization, content-type, mcp-protocol-version"},
		{"authorization, content-type, mcp-protocol-version, mcp-method, mcp-name, mcp-param-custom"},
		{"authorization, mcp-method", "mcp-name, mcp-param-custom"},
		nil,
	} {
		t.Run(http.Header{"Headers": headers}.Get("Headers"), func(t *testing.T) {
			// Given: no bearer on an arbitrary browser's preflight.
			p, err := NewPolicy(PolicyConfig{
				Listen: "0.0.0.0:8080", PublicURL: "https://mcp.example/mcp", PublicURLExplicit: true,
			})
			require.NoError(t, err)
			handler := p.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Fatal("preflight must not reach authentication")
			}))
			req := httptest.NewRequest(http.MethodOptions, "https://mcp.example/mcp", nil)
			req.Header.Set("Origin", "https://inspector.example")
			req.Header.Set("Access-Control-Request-Method", "POST")
			for _, value := range headers {
				req.Header.Add("Access-Control-Request-Headers", value)
			}
			rec := httptest.NewRecorder()
			rec.Header().Add("Vary", "Accept-Encoding")

			// When.
			handler.ServeHTTP(rec, req)

			// Then: the browser can send MCP's current and future header parameters.
			require.Equal(t, http.StatusNoContent, rec.Code)
			require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
			require.Equal(t, "POST", rec.Header().Get("Access-Control-Allow-Methods"))
			require.Equal(t, "7200", rec.Header().Get("Access-Control-Max-Age"))
			require.Equal(t, "WWW-Authenticate", rec.Header().Get("Access-Control-Expose-Headers"))
			require.Equal(t, strings.Join(headers, ", "), rec.Header().Get("Access-Control-Allow-Headers"))
			require.Equal(t, []string{"Accept-Encoding", "Access-Control-Request-Headers"}, rec.Header().Values("Vary"))
			require.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"))
			require.Empty(t, rec.Body.String())
		})
	}
}

func TestPolicyPublicAuthenticationResponseRetainsCORS(t *testing.T) {
	// Given: the inner layer owns the unauthorized response and challenge.
	p, err := NewPolicy(PolicyConfig{
		Listen: "0.0.0.0:8080", PublicURL: "https://mcp.example/mcp", PublicURLExplicit: true,
	})
	require.NoError(t, err)
	challenge := `Bearer resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`
	handler := p.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", challenge)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	req := httptest.NewRequest(http.MethodPost, "https://mcp.example/mcp", nil)
	req.Header.Set("Origin", "https://inspector.example")
	rec := httptest.NewRecorder()

	// When.
	handler.ServeHTTP(rec, req)

	// Then: a browser can read the resource metadata discovery challenge.
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, challenge, rec.Header().Get("WWW-Authenticate"))
	require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "WWW-Authenticate", rec.Header().Get("Access-Control-Expose-Headers"))
	require.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"))
}

func TestPolicyRestrictedPreflightHasNoCORS(t *testing.T) {
	// Given: allowlisting Origin does not make a loopback listener public.
	p, err := NewPolicy(PolicyConfig{
		Listen: "127.0.0.1:8080", PublicURL: "https://mcp.example/mcp", PublicURLExplicit: true,
		AllowedOrigins: []string{"https://inspector.example"},
	})
	require.NoError(t, err)
	handler := p.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	req := httptest.NewRequest(http.MethodOptions, "https://mcp.example/mcp", nil)
	req.Header.Set("Origin", "https://inspector.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()

	// When.
	handler.ServeHTTP(rec, req)

	// Then.
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, rec.Header().Get("Access-Control-Allow-Headers"))
}

func TestPolicyPreservesStreamingWriter(t *testing.T) {
	// Given.
	p, err := NewPolicy(PolicyConfig{})
	require.NoError(t, err)
	handler := p.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.NoError(t, http.NewResponseController(w).Flush())
	}))
	rec := httptest.NewRecorder()

	// When.
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil))

	// Then: SSE flush reaches the transport writer.
	require.True(t, rec.Flushed)
}
