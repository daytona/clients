// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyCanonicalizesDefaultPublicPort(t *testing.T) {
	for _, config := range []struct{ scheme, port string }{{"https", "443"}, {"http", "80"}} {
		for _, host := range []string{"mcp.example", "mcp.example:" + config.port} {
			t.Run(config.scheme+"/"+host, func(t *testing.T) {
				// Given: a public URL explicitly spells its default port.
				policy, err := NewPolicy(PolicyConfig{Listen: "127.0.0.1:8080",
					PublicURL: config.scheme + "://mcp.example:" + config.port + "/mcp", PublicURLExplicit: true})
				require.NoError(t, err)
				handler := policy.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusAccepted)
				}))
				request := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
				request.Host = host
				response := httptest.NewRecorder()
				// When.
				handler.ServeHTTP(response, request)
				// Then: a browser-normalized authority is accepted.
				require.Equal(t, http.StatusAccepted, response.Code)
			})
		}
	}
}
