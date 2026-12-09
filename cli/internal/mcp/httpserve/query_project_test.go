// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHTTPAPIKeyAcceptsEquivalentProjectUUIDSpellings(t *testing.T) {
	for _, project := range []string{"AAAAAAAA-1111-4111-8111-111111111111", "aaaaaaaa111141118111111111111111"} {
		t.Run(project, func(t *testing.T) {
			// Given: the key's own project can be spelled as an equivalent UUID.
			handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"33333333-3333-4333-8333-333333333333","project_id":"aaaaaaaa-1111-4111-8111-111111111111","project_permissions":["*"],"context":{"org_id":"22222222-2222-4222-8222-222222222222","project_name":"test"}}`))
			}))
			response := httptest.NewRecorder()
			// When.
			handler.ServeHTTP(response, protocolRequest("https://mcp.example/mcp?project="+project, "tools/list", "2026-07-28"))
			// Then: admission is not rejected as a different project.
			var reply struct {
				Error json.RawMessage `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rpcBody(t, response), &reply))
			require.Empty(t, reply.Error)
		})
	}
}
