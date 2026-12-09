// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeToolDefinitionsFitDiscoveryBudget(t *testing.T) {
	// Given
	session := runtimeSession(t, &runtimeDeps{kind: "api_key", writes: true})
	// When
	result, err := session.ListTools(t.Context(), nil)
	// Then
	require.NoError(t, err)
	require.Len(t, result.Tools, 3)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	t.Logf("tools/list: %d characters", utf8.RuneCount(raw))
	require.LessOrEqual(t, utf8.RuneCount(raw), 4500)
}

func TestRuntimeSearchReturnsMachineReadableBodySchema(t *testing.T) {
	// Given
	session := runtimeSession(t, &runtimeDeps{kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
		Arguments: map[string]any{"query": "create sandbox", "limit": 10}})
	// Then
	require.False(t, result.IsError)
	output := runtimeDecode[SearchOutput](t, result.StructuredContent)
	var create *SearchOperation
	for i := range output.Operations {
		if output.Operations[i].Operation == "create_sandbox" {
			create = &output.Operations[i]
			break
		}
	}
	require.NotNil(t, create)
	var schema struct {
		Type       json.RawMessage            `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(create.RequestBody, &schema))
	require.Contains(t, []string{`"object"`, `["object"]`}, string(schema.Type))
	require.Contains(t, schema.Properties, "volumes")
	require.Contains(t, schema.Properties, "lifecycle_policy")
}

func TestRuntimeSearchReturnsMachineReadableParameterSchema(t *testing.T) {
	// Given
	session := runtimeSession(t, &runtimeDeps{kind: "api_key"})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
		Arguments: map[string]any{"query": "get volume", "limit": 1}})
	// Then
	require.False(t, result.IsError)
	output := runtimeDecode[SearchOutput](t, result.StructuredContent)
	require.Len(t, output.Operations, 1)
	require.Equal(t, "get_volume", output.Operations[0].Operation)
	for _, parameter := range output.Operations[0].Parameters {
		if parameter.Name == "id" {
			var schema struct {
				Type json.RawMessage `json:"type"`
			}
			require.NoError(t, json.Unmarshal(parameter.Schema, &schema))
			require.Contains(t, []string{`"string"`, `["string"]`}, string(schema.Type))
			require.Equal(t, "path", parameter.In)
			require.True(t, parameter.Required)
			return
		}
	}
	t.Fatal("id parameter absent")
}

func TestRuntimeCreateAcceptsJSONBodyIncludingNullThroughMCP(t *testing.T) {
	for _, body := range []string{"null", `{}`, `{"labels":{"owner":"fixture"}}`} {
		t.Run(body, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: runtimeCreated}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": json.RawMessage(body)}})
			// Then
			require.False(t, result.IsError)
			require.Equal(t, 202, runtimeDecode[Response](t, result.StructuredContent).Status)
			require.Len(t, upstream.requests(), 1)
		})
	}
}
