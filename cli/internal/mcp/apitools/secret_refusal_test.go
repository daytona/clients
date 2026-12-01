// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestSecretValueOperationsAreRefusedBeforeAnyRequest(t *testing.T) {
	for _, operation := range []string{"set_secret", "update_secret", "set_registry", "exchange_token",
		"accept_invitation", "decline_invitation", "lookup_invitation", "set_otel_config"} {
		for _, tool := range []string{"daytona_api_read", "daytona_api_write"} {
			t.Run(operation+"/"+tool, func(t *testing.T) {
				// Given: a usable API and writes enabled.
				upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
					t.Error("secret-value operation reached upstream")
					return runtimeReply{status: http.StatusForbidden, body: `{"message":"refused"}`}
				})
				deps := &runtimeDeps{kind: "api_key", writes: true, home: upstream.client()}
				session := runtimeSession(t, deps)
				args := map[string]any{"operation": operation, "path_params": map[string]string{"name": "fixture"}}
				if tool == "daytona_api_write" {
					args["body"] = map[string]string{"value": "sensitive-fixture"}
					args["if_match"] = "*"
				}
				// When.
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: tool, Arguments: args})
				// Then.
				runtimeError(t, result, "UNSUPPORTED_OPERATION")
				require.Empty(t, upstream.requests())
				require.Zero(t, deps.apiCalls.Load())
				require.Zero(t, deps.resolveCalls.Load())
			})
		}
	}
}
