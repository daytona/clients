// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFallbackListResumesAtFirstBudgetOmittedSandbox(t *testing.T) {
	// Given: three records cannot fit; the last page itself has no API cursor.
	labels := map[string]string{"large": strings.Repeat("x", 9000)}
	items := []gen.SandboxListItem{
		{Id: "s1", Status: "running", Class: "linux", Cursor: "c1", Labels: &labels},
		{Id: "s2", Status: "running", Class: "linux", Cursor: "c2", Labels: &labels},
		{Id: "s3", Status: "running", Class: "linux", Cursor: "c3", Labels: &labels},
	}
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/search":
			w.WriteHeader(501)
			_, _ = io.WriteString(w, `{"code":"SEARCH_NOT_CONFIGURED"}`)
		case "/regions":
			_, _ = io.WriteString(w, `{"regions":[]}`)
		case "/sandboxes":
			page := items
			if cursor := req.URL.Query().Get("cursor"); cursor != "" {
				assert.Equal(t, "c2", cursor)
				page = items[2:]
			}
			_ = json.NewEncoder(w).Encode(gen.SandboxPage{Sandboxes: page})
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_list"], map[string]any{"limit": 3})
	// Then.
	require.False(t, result.IsError)
	raw, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	var first listOutput
	require.NoError(t, json.Unmarshal(raw, &first))
	require.Len(t, first.Sandboxes, 2)
	require.NotEmpty(t, first.NextCursor)
	second := callProject(t, client, definitions["sandbox_list"], map[string]any{"limit": 3, "cursor": first.NextCursor})
	require.False(t, second.IsError)
	raw, err = json.Marshal(second.StructuredContent)
	require.NoError(t, err)
	var last listOutput
	require.NoError(t, json.Unmarshal(raw, &last))
	require.Len(t, last.Sandboxes, 1)
	require.Equal(t, "s3", last.Sandboxes[0].ID)
	require.Empty(t, last.NextCursor)
}

func TestSandboxListStatusFilterListsTheContractsStatuses(t *testing.T) {
	// Given: the API contract's sandbox statuses.
	raw, err := os.ReadFile("../../../../contract/api-openapi.json")
	require.NoError(t, err)
	var contract struct {
		Components struct {
			Schemas struct {
				SandboxStatus struct {
					Enum []string `json:"enum"`
				} `json:"SandboxStatus"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(raw, &contract))
	require.NotEmpty(t, contract.Components.Schemas.SandboxStatus.Enum)
	// When
	listed := make([]string, 0, len(sandboxStatuses))
	for _, status := range sandboxStatuses {
		listed = append(listed, string(status))
	}
	// Then: sandbox_list names exactly those values to filter on.
	require.ElementsMatch(t, contract.Components.Schemas.SandboxStatus.Enum, listed)
}

func TestSandboxListNamesItsStatusesAndKeepsTheFilterOpen(t *testing.T) {
	// Given
	_, definitions := projectClient(t, testRuntime(t, func(http.ResponseWriter, *http.Request) {}))
	raw, err := json.Marshal(definitions["sandbox_list"].InputSchema)
	require.NoError(t, err)
	var schema struct {
		Properties struct {
			Status struct {
				Description string `json:"description"`
				Items       struct {
					Enum []any `json:"enum"`
				} `json:"items"`
			} `json:"status"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &schema))
	// Then: the description names every status, and nothing refuses another.
	for _, status := range sandboxStatuses {
		require.Contains(t, schema.Properties.Status.Description, string(status))
	}
	require.Empty(t, schema.Properties.Status.Items.Enum)
}

func TestProjectToolsHoldSandboxAndPathToTheSharedToolsConstraints(t *testing.T) {
	// Given the project mode's own tools and the shared tools' path schema.
	_, definitions := projectClient(t, testRuntime(t, func(http.ResponseWriter, *http.Request) {}))
	type property struct {
		MinLength *int   `json:"minLength"`
		MaxLength *int   `json:"maxLength"`
		Pattern   string `json:"pattern"`
	}
	properties := func(tool *mcp.Tool) map[string]property {
		raw, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		var schema struct {
			Properties map[string]property `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(raw, &schema))
		return schema.Properties
	}
	var shared *property
	for _, tool := range sandboxtools.Definitions(true) {
		if tool.Name == "sandbox_read_file" {
			path := properties(tool)["path"]
			shared = &path
		}
	}
	require.NotNil(t, shared)
	require.NotNil(t, shared.MaxLength)
	sandboxes := 0
	for name, tool := range definitions {
		for key, value := range properties(tool) {
			switch key {
			case "sandbox":
				// Then a sandbox ID is never empty, as the handlers require.
				require.NotNil(t, value.MinLength, name)
				require.Equal(t, 1, *value.MinLength, name)
				sandboxes++
			case "path":
				// Then a path has the shared tools' bounds and, like theirs, no
				// pattern: the handler checks its characters.
				require.Equal(t, *shared, value, name)
			}
		}
	}
	require.Positive(t, sandboxes)
	for _, name := range []string{"sandbox_upload_url", "sandbox_download_url"} {
		require.Equal(t, *shared, properties(definitions[name])["path"], name)
	}
	// Then the link handlers refuse the characters the shared tools refuse.
	for _, tt := range []struct {
		value string
		valid bool
	}{
		{"/work/a.txt", true}, {"a.txt", true}, {`C:\Users\user\a.txt`, true}, {"/work/has spaces", true},
		{strings.Repeat("界", 4096), true}, {strings.Repeat("界", 4097), false}, {"", false},
		{"/a\nb", false}, {"/a\x00b", false}, {"/a\u200db", false}, {"/a\u2028b", false}, {"/a\u2029b", false},
	} {
		require.Equal(t, tt.valid, validLinkPath(tt.value, 4096), "%q", tt.value)
	}
}
