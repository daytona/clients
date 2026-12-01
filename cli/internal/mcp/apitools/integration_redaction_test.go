// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeCreatesRedactReturnedCredentialsThroughMCP(t *testing.T) {
	for _, tc := range []struct {
		operation string
		body      string
	}{
		{"create_sandbox", `{}`},
		{"create_sandbox_from_snapshot", `{"snapshot":"snap_fixture"}`},
		{"create_macos_sandbox", `{"image":"base-macos","reservation":"res_fixture"}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			// Given: the API's full create envelope, including a future field
			// both at the top level and inside a declared nested object.
			response := strings.TrimSuffix(runtimeCreated, "}") +
				`,"access_token":"credential-fixture","future_value":"hidden","image":{"id":"img_fixture","future_value":"hidden"}}`
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: response}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": tc.operation, "body": json.RawMessage(tc.body)}})
			// Then: neither structured JSON nor its text copy leaks the value.
			require.False(t, result.IsError)
			wire, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(wire), "credential-fixture")
			require.NotContains(t, string(wire), "hidden")
			out := runtimeDecode[Response](t, result.StructuredContent)
			var body struct {
				AccessToken string `json:"access_token"`
			}
			require.NoError(t, json.Unmarshal(out.Body, &body))
			require.Equal(t, "[redacted]", body.AccessToken)
			require.Equal(t, 2, out.OmittedProperties)
		})
	}
}
