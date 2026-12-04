// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/stretchr/testify/require"
)

func TestHostedOAuthRejectsMalformedProjectBearerBeforeCaching(t *testing.T) {
	for _, suffix := range []string{"\n", "\t", "\x7f", "é"} {
		t.Run(fmt.Sprintf("%q", suffix), func(t *testing.T) {
			// Given: the API returns valid scheduling claims but an invalid header value.
			r := newOAuthRig(t)
			token := r.sign(map[string]any{"aud": "daytona:api", "project_id": testProject, "org_id": testOrg,
				"exp": r.clock.now().Add(5 * time.Minute).Unix()}, map[string]any{"alg": "RS256", "kid": "api-key"}) + suffix
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(gen.TokenExchange{AccessToken: token, TokenType: "Bearer",
					IssuedTokenType: accessType, ExpiresIn: 300}); err != nil {
					t.Error(err)
				}
			}))
			defer upstream.Close()
			r.a.options.APIBase = upstream.URL
			bearer := r.clientToken(nil)

			// When: the caller repeats admission with the same source bearer.
			for range 2 {
				_, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: bearer})
				// Then: the malformed response is an uncached service failure.
				authStatus(t, err, http.StatusServiceUnavailable)
			}
			require.Equal(t, int32(2), calls.Load())
		})
	}
}
