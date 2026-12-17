// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateLifecyclePairsRemainIndependent(t *testing.T) {
	for _, test := range []struct {
		name           string
		args           map[string]any
		idle, lifetime int64
	}{
		{"idle deferred", map[string]any{"idle_timeout_seconds": 0}, 0, 14400},
		{"lifetime deferred", map[string]any{"lifetime_seconds": 0}, 1800, 0},
		{"both deferred", map[string]any{"idle_timeout_seconds": 0, "lifetime_seconds": 0}, 0, 0},
		{"explicit", map[string]any{"idle_timeout_seconds": 240, "lifetime_seconds": 1200}, 240, 1200},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/sandboxes":
					var body gen.CreateSandboxRequest
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					if assert.NotNil(t, body.LifecyclePolicy) {
						policy := body.LifecyclePolicy
						assert.Equal(t, test.idle, value(policy.IdleExpirySeconds))
						assert.Equal(t, test.lifetime, value(policy.TimeoutSeconds))
						assert.Equal(t, test.idle == 0, policy.IdleExpirySeconds == nil)
						assert.Equal(t, test.idle == 0, policy.OnIdleTimeout == nil)
						assert.Equal(t, test.lifetime == 0, policy.TimeoutSeconds == nil)
						assert.Equal(t, test.lifetime == 0, policy.OnTimeout == nil)
					}
					_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
				case "/sandboxes/s1":
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], test.args)
			// Then.
			require.False(t, result.IsError)
		})
	}
}

func TestCreateNeverRetriesExplicitLifetime(t *testing.T) {
	// Given: the organization cannot expose its limits and rejects the user's value.
	creates := 0
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/orgs/org/limits" {
			w.WriteHeader(403)
			return
		}
		assert.Equal(t, "/sandboxes", req.URL.Path)
		creates++
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"code":"BAD_REQUEST","message":"timeout_seconds exceeds maximum 600"}`)
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_create"], map[string]any{"lifetime_seconds": 7200})
	// Then.
	require.True(t, result.IsError)
	require.Equal(t, 1, creates)
	require.Equal(t, "BAD_REQUEST", result.Meta["com.daytona/error_code"])
}

func TestCreateSnapshotRefusesConflictingFieldsBeforeRequests(t *testing.T) {
	for field, input := range map[string]any{
		"image": "python", "cpu": 1, "memory_mib": 1024, "disk_mib": 1024,
		"env": map[string]string{}, "secrets": []string{},
	} {
		t.Run(field, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				t.Errorf("unexpected request: %s", req.URL.Path)
				w.WriteHeader(500)
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{"snapshot": "snap", field: input})
			// Then.
			require.True(t, result.IsError)
			require.Equal(t, "BAD_REQUEST", result.Meta["com.daytona/error_code"])
		})
	}
}

func TestCreatePreservesCallerCreatedByLabel(t *testing.T) {
	// Given.
	labels := map[string]string{"created_by": "caller"}
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/orgs/org/limits":
			_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
		case "/sandboxes":
			var body gen.CreateSandboxRequest
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			assert.Equal(t, labels, value(body.Labels))
			_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_create"], map[string]any{"labels": labels})
	// Then.
	require.False(t, result.IsError)
}

func TestCreateBudgetFailureRetainsCreatedSandboxID(t *testing.T) {
	for _, noAPI := range []bool{false, true} {
		t.Run(fmt.Sprint("no-api=", noAPI), func(t *testing.T) {
			// Given: the create succeeded but its returned labels exceed the output budget.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/sandboxes":
					_, _ = io.WriteString(w, `{"id":"createdid","status":"running"}`)
				case "/sandboxes/createdid":
					labels := map[string]string{"large": strings.Repeat("界", 21000)}
					assert.NoError(t, json.NewEncoder(w).Encode(gen.Sandbox{Id: "createdid", Status: "running", Class: "linux", Labels: &labels}))
				default:
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			runtime.NoAPI = noAPI
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{})
			// Then: the model can use the existing sandbox rather than repeat
			// creation, and is pointed only at tools the connection lists.
			require.True(t, result.IsError)
			require.Equal(t, "RESULT_TOO_LARGE", result.Meta["com.daytona/error_code"])
			text := result.Content[0].(*mcp.TextContent).Text
			require.Contains(t, text, "createdid")
			if noAPI {
				require.NotContains(t, text, "daytona_api")
			} else {
				require.Contains(t, text, "daytona_api_read")
			}
		})
	}
}
