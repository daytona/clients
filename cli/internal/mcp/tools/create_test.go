// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateCapsOnlyDefaultLifetimeAtOrganizationMaximum(t *testing.T) {
	explicitLifetime := int64(7200)
	for _, test := range []struct {
		name     string
		lifetime *int64
		want     int64
	}{
		{"default capped", nil, 3600},
		{"explicit preserved", &explicitLifetime, 7200},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":3600}}`)
				case "/sandboxes":
					var body gen.CreateSandboxRequest
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					if assert.NotNil(t, body.LifecyclePolicy) {
						assert.Equal(t, test.want, value(body.LifecyclePolicy.TimeoutSeconds))
						assert.Equal(t, int64(1800), value(body.LifecyclePolicy.IdleExpirySeconds))
						assert.Equal(t, gen.LifecycleAction("delete"), value(body.LifecyclePolicy.OnTimeout))
					}
					assert.Equal(t, int64(30), value(body.WaitSeconds))
					assert.Equal(t, "daytona-mcp", (*body.Labels)["created_by"])
					_, _ = io.WriteString(w, `{"id":"s1","name":"created","status":"running","access_token":"NEVER_SHOW_THIS"}`)
				case "/sandboxes/s1":
					_, _ = io.WriteString(w, `{"id":"s1","name":"created","class":"linux","status":"running","region_id":"region","cpu":1,"memory_mib":1024,"disk_mib":1024}`)
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			args := map[string]any{}
			if test.lifetime != nil {
				args["lifetime_seconds"] = *test.lifetime
			}
			// When.
			result := callProject(t, client, definitions["sandbox_create"], args)
			// Then.
			require.False(t, result.IsError)
			data, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(data), "NEVER_SHOW_THIS")
		})
	}
}

func TestCreateRetriesRefusedDefaultLifetimeWithoutLifetime(t *testing.T) {
	// Given.
	creates := 0
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/orgs/org/limits":
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"code":"FORBIDDEN","message":"read:limits"}`)
		case "/sandboxes":
			creates++
			var body gen.CreateSandboxRequest
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			if creates == 1 {
				assert.Equal(t, int64(14400), value(body.LifecyclePolicy.TimeoutSeconds))
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"code":"BAD_REQUEST","message":"timeout_seconds exceeds maximum"}`)
				return
			}
			assert.Nil(t, body.LifecyclePolicy.TimeoutSeconds)
			assert.Nil(t, body.LifecyclePolicy.OnTimeout)
			assert.Equal(t, int64(1800), value(body.LifecyclePolicy.IdleExpirySeconds))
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
	result := callProject(t, client, definitions["sandbox_create"], map[string]any{})
	// Then.
	require.False(t, result.IsError)
	require.Equal(t, 2, creates)
}

func TestRestoreDeletesSandboxWhenSecretScopeCannotBeAdmitted(t *testing.T) {
	for _, scope := range []string{"wildcard", "unreadable", "missing"} {
		t.Run(scope, func(t *testing.T) {
			// Given.
			deletes := 0
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/sandboxes/from-snapshot":
					_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
				case "/sandboxes/s1":
					if req.Method == http.MethodDelete {
						deletes++
						w.WriteHeader(202)
						return
					}
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
				case "/sandboxes/s1/secrets":
					_, _ = io.WriteString(w, `{"bindings":[{"name":"sensitive","env":"VALUE"}]}`)
				case "/secrets/sensitive":
					switch scope {
					case "wildcard":
						_, _ = io.WriteString(w, `{"name":"sensitive","allowed_domains":["*"]}`)
					case "unreadable":
						w.WriteHeader(503)
					case "missing":
						w.WriteHeader(404)
					}
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{"snapshot": "snapshot"})
			// Then.
			require.True(t, result.IsError)
			require.Equal(t, 1, deletes)
		})
	}
}

func TestCreateImportsRegistryReferenceBeforeCreating(t *testing.T) {
	// Given.
	imported, created := false, false
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/orgs/org/limits":
			_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
		case "/images":
			imported = true
			body, _ := io.ReadAll(req.Body)
			assert.JSONEq(t, `{"source":{"type":"registry","ref":"python:3.12-slim"}}`, string(body))
			_, _ = io.WriteString(w, `{"id":"img_import","status":"building"}`)
		case "/images/img_import":
			assert.Equal(t, "ready", req.URL.Query().Get("wait"))
			_, _ = io.WriteString(w, `{"id":"img_import","status":"ready","region_id":"region"}`)
		case "/sandboxes":
			created = true
			body, _ := io.ReadAll(req.Body)
			assert.True(t, imported)
			assert.Contains(t, string(body), `"image":"img_import"`)
			assert.False(t, strings.Contains(string(body), "python:3.12"))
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
	result := callProject(t, client, definitions["sandbox_create"], map[string]any{"image": "python:3.12-slim"})
	// Then.
	require.False(t, result.IsError)
	require.True(t, created)
}

func TestCreateFailureSaysWhenTheSandboxMayExist(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		note   bool
	}{
		"refused":         {http.StatusConflict, false},
		"server error":    {http.StatusBadGateway, true},
		"request timeout": {http.StatusRequestTimeout, true},
	} {
		t.Run(name, func(t *testing.T) {
			// Given: the create request fails.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					w.WriteHeader(403)
					_, _ = io.WriteString(w, `{"code":"FORBIDDEN","message":"read:limits"}`)
				case "/sandboxes":
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, `{"code":"FAILED","message":"create failed"}`)
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{})
			// Then: only a refusal is known to have created nothing.
			require.True(t, result.IsError)
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.Equal(t, tc.note, strings.Contains(text.Text, "may have been created; call sandbox_list"), text.Text)
		})
	}
}
