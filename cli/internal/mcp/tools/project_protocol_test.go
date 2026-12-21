// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectToolsBudget(t *testing.T) {
	// Given.
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("unexpected request: %s", req.URL.Path)
		w.WriteHeader(500)
	})
	client, _ := projectClient(t, runtime)
	// When.
	list, err := client.ListTools(t.Context(), nil)
	require.NoError(t, err)
	// Then: this component alone must fit the own-tool budget. The server
	// tests enforce the combined nine-tool budget on actual discovery output.
	for _, tool := range list.Tools {
		raw, err := json.Marshal(tool)
		require.NoError(t, err)
		t.Logf("%s: %d characters", tool.Name, utf8.RuneCount(raw))
	}
	raw, err := json.Marshal(list.Tools)
	require.NoError(t, err)
	require.LessOrEqual(t, utf8.RuneCount(raw), 9000)
}

func TestProjectDefinitionsAndFixedSandbox(t *testing.T) {
	for _, fixed := range []string{"", "s1"} {
		t.Run("sandbox="+fixed, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				t.Errorf("unexpected request: %s", req.URL.Path)
				w.WriteHeader(500)
			})
			runtime.Sandbox = fixed
			// When.
			_, definitions := projectClient(t, runtime)
			// Then.
			// Read-only, destructive, idempotent and open-world hints.
			expected := map[string][4]bool{
				"sandbox_preview_url":  {false, false, false, true},
				"sandbox_upload_url":   {false, true, false, true},
				"sandbox_download_url": {false, false, false, true},
			}
			if fixed == "" {
				expected["sandbox_create"] = [4]bool{false, true, false, true}
				expected["sandbox_list"] = [4]bool{true, false, true, false}
				expected["sandbox_delete"] = [4]bool{false, true, true, false}
			}
			require.Len(t, definitions, len(expected))
			for name, annotation := range expected {
				tool := definitions[name]
				require.NotNil(t, tool)
				require.Equal(t, annotation[0], tool.Annotations.ReadOnlyHint)
				require.Equal(t, annotation[1], *tool.Annotations.DestructiveHint)
				require.Equal(t, annotation[2], tool.Annotations.IdempotentHint)
				require.Equal(t, annotation[3], *tool.Annotations.OpenWorldHint)
				require.NotNil(t, tool.OutputSchema)
				data, err := json.Marshal(tool.InputSchema)
				require.NoError(t, err)
				var schema jsonschema.Schema
				require.NoError(t, json.Unmarshal(data, &schema))
				if fixed != "" {
					require.NotContains(t, schema.Properties, "sandbox")
				} else if _, exists := schema.Properties["sandbox"]; exists {
					require.Contains(t, schema.Required, "sandbox")
				}
				metadata, err := json.Marshal(tool.Meta)
				require.NoError(t, err)
				require.JSONEq(t, `{"anthropic/maxResultSizeChars":80000}`, string(metadata))
			}
		})
	}
}

func TestProjectInputBoundsRejectBeforeRequests(t *testing.T) {
	labels := map[string]string{}
	for i := range 100 {
		labels[strings.Repeat("x", i+1)] = "v"
	}
	for _, test := range []struct {
		name, tool string
		args       map[string]any
	}{
		{"labels", "sandbox_create", map[string]any{"labels": labels}},
		{"negative idle", "sandbox_create", map[string]any{"idle_timeout_seconds": -1}},
		{"negative lifetime", "sandbox_create", map[string]any{"lifetime_seconds": -1}},
		{"UTF8 query", "sandbox_list", map[string]any{"query": strings.Repeat("界", 86)}},
		{"list max", "sandbox_list", map[string]any{"limit": 51}},
		{"list zero", "sandbox_list", map[string]any{"limit": 0}},
		{"preview ttl", "sandbox_preview_url", map[string]any{"sandbox": "s1", "port": 3000, "expires_in_seconds": 86401}},
		{"upload ttl", "sandbox_upload_url", map[string]any{"sandbox": "s1", "path": "/f", "expires_in_seconds": 3601}},
		{"download ttl", "sandbox_download_url", map[string]any{"sandbox": "s1", "path": "/f", "expires_in_seconds": 86401}},
		{"download short", "sandbox_download_url", map[string]any{"sandbox": "s1", "path": "/f", "expires_in_seconds": 59}},
		{"file NUL", "sandbox_upload_url", map[string]any{"sandbox": "s1", "path": "/f\x00"}},
		{"reserved port", "sandbox_preview_url", map[string]any{"sandbox": "s1", "port": 2280}},
		{"reserved port 2281", "sandbox_preview_url", map[string]any{"sandbox": "s1", "port": 2281}},
		{"reserved port 22220", "sandbox_preview_url", map[string]any{"sandbox": "s1", "port": 22220}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				t.Errorf("unexpected request: %s", req.URL.Path)
				w.WriteHeader(500)
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions[test.tool], test.args)
			// Then: invalid arguments remain tool errors rather than RPC faults.
			require.True(t, result.IsError)
		})
	}
}

func TestProjectDeleteReportsAsynchronousAndMissingStatuses(t *testing.T) {
	for _, status := range []int{202, 404, 409} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given.
			deletes := 0
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				assert.Equal(t, "/sandboxes/s1", req.URL.Path)
				if req.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
					return
				}
				assert.Equal(t, http.MethodDelete, req.Method)
				deletes++
				w.WriteHeader(status)
				if status >= 400 {
					_, _ = io.WriteString(w, `{"message":"operation refused"}`)
				}
			})
			runtime.Workdirs.Set("s1", WorkingDirectory{Path: "/workspace"}, time.Now().Add(time.Hour))
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_delete"], map[string]any{"sandbox": "s1"})
			// Then: only a delete that happened forgets the sandbox's shared
			// entries; a caller who cannot see it changes nothing for others.
			require.Equal(t, 1, deletes)
			require.Equal(t, status == 409, result.IsError)
			_, cached := runtime.Workdirs.Get("s1")
			require.Equal(t, status != 202, cached)
			if !result.IsError {
				out := projectOutput[deleteOutput](t, result.StructuredContent)
				expected := "deleting"
				if status == 404 {
					expected = "not_found"
				}
				require.Equal(t, expected, out.Status)
			}
		})
	}
}
