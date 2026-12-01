// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestAPIToolsScrubAuthorizationEchoesFromUpstream(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		for _, traceHeader := range []bool{false, true} {
			t.Run(http.StatusText(status)+"/"+map[bool]string{false: "body_trace", true: "header_trace"}[traceHeader], func(t *testing.T) {
				// Given: the API echoes authorization into arbitrary response fields.
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					echo := r.Header.Get("Authorization")
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("ETag", `"`+echo+`"`)
					if traceHeader {
						w.Header().Set("X-Daytona-Trace-ID", echo)
					}
					w.WriteHeader(status)
					if status == http.StatusOK {
						json.NewEncoder(w).Encode(map[string]any{"images": []map[string]string{{"id": "img_fixture", "name": echo}}, "next_cursor": echo})
					} else {
						json.NewEncoder(w).Encode(map[string]string{"message": echo, "trace_id": echo, "code": "BAD_REQUEST"})
					}
				}))
				defer upstream.Close()
				token := "echo-fixture-credential"
				client := api.New(upstream.URL, token, "test")
				client.HTTP = upstream.Client()
				session := runtimeSession(t, &runtimeDeps{home: client, kind: "api_key"})
				// When.
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read", Arguments: map[string]string{"operation": "list_images"}})
				// Then: both structured and text output scrub the credential.
				require.Equal(t, status != http.StatusOK, result.IsError)
				raw, err := json.Marshal(result)
				require.NoError(t, err)
				require.NotContains(t, string(raw), token)
				require.Contains(t, string(raw), "[redacted]")
			})
		}
	}
}
