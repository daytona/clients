// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeCreatePreservesExplicitPolicyFields(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy map[string]any
	}{
		{"empty", map[string]any{}},
		{"idle_only", map[string]any{"idle_expiry_seconds": 120, "on_idle_timeout": "stop"}},
		{"timeout_only", map[string]any{"timeout_seconds": 900}},
		{"timeout_pair", map[string]any{"timeout_seconds": 900, "on_timeout": "stop"}},
		{"wake_only", map[string]any{"wake_on_request": true}},
		{"actions_only", map[string]any{"on_timeout": "stop", "on_idle_timeout": "stop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: runtimeCreated}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
			volumes := []any{map[string]any{"volume": "data", "mount_path": "/mnt/data"}}
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{
					"volumes": volumes, "lifecycle_policy": tc.policy, "labels": map[string]string{"owner": "fixture"},
				}}})
			// Then
			require.False(t, result.IsError)
			requests := upstream.requests()
			require.Len(t, requests, 1)
			body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[0].body))
			require.JSONEq(t, `[{"volume":"data","mount_path":"/mnt/data"}]`, string(body["volumes"]))
			require.JSONEq(t, `{"owner":"fixture","created_by":"daytona-mcp"}`, string(body["labels"]))
			policy := runtimeDecode[map[string]any](t, body["lifecycle_policy"])
			expected := map[string]any{"timeout_seconds": float64(14400), "on_timeout": "delete",
				"idle_expiry_seconds": float64(1800), "on_idle_timeout": "delete"}
			if _, explicit := tc.policy["timeout_seconds"]; explicit {
				delete(expected, "on_timeout")
			}
			for key, value := range tc.policy {
				expected[key] = runtimeDecode[any](t, value)
			}
			require.Equal(t, expected, policy)
		})
	}
}

func TestRuntimeCreateUsesOrganizationLifetimeCap(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, maximum: 600})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_sandbox", "body": map[string]any{}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	var body struct {
		Policy struct {
			Timeout int64 `json:"timeout_seconds"`
		} `json:"lifecycle_policy"`
	}
	require.NoError(t, json.Unmarshal(requests[0].body, &body))
	require.Equal(t, int64(600), body.Policy.Timeout)
}

func TestRuntimeCreateRetriesOnlyDefaultLifetimeRejection(t *testing.T) {
	for _, tc := range []struct {
		name, policy, message string
		status, sends         int
	}{
		{"unknown_limit", `{}`, "timeout_seconds exceeds organization maximum", 400, 2},
		{"explicit_timeout", `{"timeout_seconds":3600}`, "timeout_seconds exceeds organization maximum", 400, 1},
		{"unrelated_400", `{}`, "image does not exist", 400, 1},
		{"service_failure", `{}`, "timeout_seconds unavailable", 503, 1},
		{"custom_action", `{"on_timeout":"stop"}`, "timeout_seconds exceeds organization maximum", 400, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			calls := 0
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				calls++
				if calls == 1 {
					raw, err := json.Marshal(map[string]string{"code": "BAD_REQUEST", "message": tc.message, "source": "DAYTONA_API"})
					if err != nil {
						t.Error(err)
					}
					return runtimeReply{status: tc.status, body: string(raw)}
				}
				return runtimeReply{status: 202, body: runtimeCreated}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true,
				limitsErr: errors.New("limits permission denied")})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_sandbox",
					"body": json.RawMessage(`{"lifecycle_policy":` + tc.policy + `}`)}})
			// Then
			requests := upstream.requests()
			require.Len(t, requests, tc.sends)
			require.Equal(t, tc.sends == 1, result.IsError)
			if tc.sends == 2 {
				var retried struct {
					Policy map[string]json.RawMessage `json:"lifecycle_policy"`
				}
				require.NoError(t, json.Unmarshal(requests[1].body, &retried))
				require.NotContains(t, retried.Policy, "timeout_seconds")
				require.JSONEq(t, "1800", string(retried.Policy["idle_expiry_seconds"]))
				if tc.name == "custom_action" {
					require.JSONEq(t, `"stop"`, string(retried.Policy["on_timeout"]))
				} else {
					require.NotContains(t, retried.Policy, "on_timeout")
				}
			}
		})
	}
}
