// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchListResumesBudgetOmittedItems(t *testing.T) {
	for _, next := range []string{"", "next-page"} {
		t.Run("next="+next, func(t *testing.T) {
			// Given: the search page fits only two of its three records.
			labels := map[string]string{"large": strings.Repeat("界", 9000)}
			items := []gen.SandboxListItem{
				{Id: "s1", Class: "linux", Status: "running", Cursor: "c1", Labels: &labels},
				{Id: "s2", Class: "linux", Status: "running", Cursor: "c2", Labels: &labels},
				{Id: "s3", Class: "linux", Status: "running", Cursor: "c3", Labels: &labels},
			}
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				assert.Equal(t, "/sandboxes/search", req.URL.Path)
				page := items
				if cursor := req.URL.Query().Get("cursor"); cursor != "" {
					assert.Equal(t, "c2", cursor)
					page = items[2:]
				}
				assert.NoError(t, json.NewEncoder(w).Encode(gen.SandboxSearchPage{
					Sandboxes: page, NextCursor: &next, Total: 10000, TotalRelation: "gte",
				}))
			})
			client, definitions := projectClient(t, runtime)
			// When: walk the truncated page with its continuation.
			firstResult := callProject(t, client, definitions["sandbox_list"], map[string]any{"limit": 3})
			require.False(t, firstResult.IsError)
			first := projectOutput[listOutput](t, firstResult.StructuredContent)
			secondResult := callProject(t, client, definitions["sandbox_list"], map[string]any{"limit": 3, "cursor": first.NextCursor})
			// Then.
			require.False(t, secondResult.IsError)
			second := projectOutput[listOutput](t, secondResult.StructuredContent)
			require.Len(t, first.Sandboxes, 2)
			require.Equal(t, "c2", first.NextCursor)
			require.Equal(t, int64(10000), *first.Total)
			require.Equal(t, "gte", first.TotalRelation)
			require.Len(t, second.Sandboxes, 1)
			require.Equal(t, "s3", second.Sandboxes[0].ID)
			require.Equal(t, next, second.NextCursor)
		})
	}
}

func TestSearchListBudgetErrorPointsOnlyAtListedTools(t *testing.T) {
	for _, test := range []struct {
		noAPI bool
		want  string
	}{
		{false, "BAD_REQUEST: one sandbox exceeds the result budget; use daytona_api_read with narrower fields"},
		{true, "BAD_REQUEST: one sandbox exceeds the result budget"},
	} {
		t.Run(fmt.Sprint("no-api=", test.noAPI), func(t *testing.T) {
			// Given: the page's only sandbox alone exceeds the result budget.
			labels := map[string]string{"large": strings.Repeat("界", 21000)}
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				assert.Equal(t, "/sandboxes/search", req.URL.Path)
				assert.NoError(t, json.NewEncoder(w).Encode(gen.SandboxSearchPage{
					Sandboxes: []gen.SandboxListItem{{Id: "s1", Class: "linux", Status: "running", Cursor: "c1", Labels: &labels}},
					Total:     1, TotalRelation: "eq",
				}))
			})
			runtime.NoAPI = test.noAPI
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_list"], map[string]any{})
			// Then: daytona_api_read is suggested only where the connection lists it.
			require.True(t, result.IsError)
			require.Equal(t, "BAD_REQUEST", result.Meta["com.daytona/error_code"])
			require.Equal(t, test.want, result.Content[0].(*mcp.TextContent).Text)
		})
	}
}

func TestSearchExactIDDoesNotInventNextPage(t *testing.T) {
	for _, test := range []struct {
		name  string
		limit int
		next  string
	}{
		{"no upstream continuation", 20, ""},
		{"upstream continuation", 20, "next-page"},
		{"single item limit", 1, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: search also matches the ID in another sandbox's name.
			id := "123e4567-e89b-12d3-a456-426614174000"
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				assert.Equal(t, id, req.URL.Query().Get("q"))
				assert.Equal(t, strconv.Itoa(test.limit), req.URL.Query().Get("limit"))
				items := []gen.SandboxListItem{
					{Id: id, Class: "linux", Status: "running", Cursor: "c1"},
					{Id: "different", Name: id, Class: "linux", Status: "running", Cursor: "c2"},
				}
				var next *string
				if test.next != "" {
					next = &test.next
				}
				if test.limit < len(items) {
					next = &items[test.limit-1].Cursor
					items = items[:test.limit]
				}
				assert.NoError(t, json.NewEncoder(w).Encode(gen.SandboxSearchPage{
					Sandboxes: items, Total: 2, TotalRelation: "eq", NextCursor: next,
				}))
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_list"], map[string]any{"query": id, "limit": test.limit})
			// Then: filtering is not truncation and does not create a continuation.
			require.False(t, result.IsError)
			out := projectOutput[listOutput](t, result.StructuredContent)
			require.Len(t, out.Sandboxes, 1)
			require.Equal(t, id, out.Sandboxes[0].ID)
			require.Empty(t, out.NextCursor)
		})
	}
}

func TestSearchRefusesUnresumableTruncation(t *testing.T) {
	// Given: an older server omitted per-item resume cursors.
	labels := map[string]string{"large": strings.Repeat("x", 12000)}
	runtime := testRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, json.NewEncoder(w).Encode(gen.SandboxSearchPage{Sandboxes: []gen.SandboxListItem{
			{Id: "s1", Class: "linux", Labels: &labels},
			{Id: "s2", Class: "linux", Labels: &labels},
		}, Total: 2, TotalRelation: "eq"}))
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_list"], map[string]any{})
	// Then: never silently report the incomplete page as the end.
	require.True(t, result.IsError)
	require.Equal(t, "BAD_REQUEST", result.Meta["com.daytona/error_code"])
}

func TestFallbackLabelsRequireKeyEvenWhenValueIsEmpty(t *testing.T) {
	// Given.
	labels := map[string]string{"other": ""}
	item := gen.SandboxListItem{Id: "s1", Status: "running", Labels: &labels}
	// When.
	matched := matchesList(item, listInput{Labels: map[string]string{"required": ""}})
	// Then.
	require.False(t, matched)
}

func projectOutput[T any](t *testing.T, content any) T {
	t.Helper()
	raw, err := json.Marshal(content)
	require.NoError(t, err)
	var out T
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}
