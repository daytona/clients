// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFallbackListTraversesRegionsWithShortFilteredPages(t *testing.T) {
	for _, status := range []int{404, 501} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given: the first region has two pages, neither matching the filters.
			visited := []string{}
			region := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				visited = append(visited, "second")
				assert.Equal(t, "/sandboxes", req.URL.Path)
				_, _ = io.WriteString(w, `{"sandboxes":[{"id":"match","name":"Build app","class":"linux","status":"running","labels":{"team":"sdk"}}]}`)
			}))
			defer region.Close()
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sandboxes/search":
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"code":"SEARCH_NOT_CONFIGURED"}`)
				case "/regions":
					home := "http://" + req.Host
					assert.NoError(t, json.NewEncoder(w).Encode(gen.RegionList{Regions: []gen.Region{
						{Id: "first", ApiBaseUrl: &home}, {Id: "second", ApiBaseUrl: &region.URL},
					}}))
				case "/sandboxes":
					visited = append(visited, "first:"+req.URL.Query().Get("cursor"))
					assert.Equal(t, "2", req.URL.Query().Get("limit"))
					if req.URL.Query().Get("cursor") == "" {
						_, _ = io.WriteString(w, `{"sandboxes":[{"id":"deleted","name":"Build app","class":"linux","status":"deleted","labels":{"team":"sdk"}}],"next_cursor":"second-page"}`)
					} else {
						assert.Equal(t, "second-page", req.URL.Query().Get("cursor"))
						_, _ = io.WriteString(w, `{"sandboxes":[{"id":"wrong-label","name":"Build app","class":"linux","status":"running","labels":{"team":"other"}}]}`)
					}
				default:
					t.Errorf("unexpected request: %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			args := map[string]any{"query": "build", "labels": map[string]string{"team": "sdk"}, "limit": 2}
			pages := []listOutput{}
			// When: follow every continuation, including empty filtered pages.
			for range 3 {
				result := callProject(t, client, definitions["sandbox_list"], args)
				require.False(t, result.IsError)
				out := projectOutput[listOutput](t, result.StructuredContent)
				pages = append(pages, out)
				args["cursor"] = out.NextCursor
			}
			// Then.
			require.Equal(t, []string{"first:", "first:second-page", "second"}, visited)
			require.Empty(t, pages[0].Sandboxes)
			require.Empty(t, pages[1].Sandboxes)
			require.True(t, strings.HasPrefix(pages[0].NextCursor, "mcp:"))
			require.True(t, strings.HasPrefix(pages[1].NextCursor, "mcp:"))
			require.Nil(t, pages[0].Total)
			require.Len(t, pages[2].Sandboxes, 1)
			require.Equal(t, "match", pages[2].Sandboxes[0].ID)
			require.Empty(t, pages[2].NextCursor)
		})
	}
}

func TestSearchListPassesAllFilters(t *testing.T) {
	// Given.
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "/sandboxes/search", req.URL.Path)
		assert.Equal(t, "example", req.URL.Query().Get("q"))
		assert.Equal(t, "running,future-state", req.URL.Query().Get("status"))
		assert.JSONEq(t, `{"team":"sdk"}`, req.URL.Query().Get("labels"))
		assert.Equal(t, "50", req.URL.Query().Get("limit"))
		assert.Equal(t, "continue", req.URL.Query().Get("cursor"))
		_, _ = io.WriteString(w, `{"sandboxes":[],"total":0,"total_relation":"eq"}`)
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_list"], map[string]any{
		"query": "example", "status": []string{"running", "future-state"}, "labels": map[string]string{"team": "sdk"}, "limit": 50, "cursor": "continue",
	})
	// Then.
	require.False(t, result.IsError)
}

func TestFallbackListRecoversAfterCatalogFailure(t *testing.T) {
	// Given: the first catalog request fails transiently.
	catalogReads := 0
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sandboxes/search":
			w.WriteHeader(501)
			_, _ = io.WriteString(w, `{"code":"SEARCH_NOT_CONFIGURED"}`)
		case "/regions":
			catalogReads++
			if catalogReads == 1 {
				w.WriteHeader(503)
				return
			}
			_, _ = io.WriteString(w, `{"regions":[]}`)
		case "/sandboxes":
			_, _ = io.WriteString(w, `{"sandboxes":[]}`)
		default:
			t.Errorf("unexpected request: %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	// When: a later call retries discovery.
	first := callProject(t, client, definitions["sandbox_list"], map[string]any{})
	second := callProject(t, client, definitions["sandbox_list"], map[string]any{})
	// Then: failure was not pinned for the cache's ten-minute lifetime.
	require.True(t, first.IsError)
	require.False(t, second.IsError)
	require.Equal(t, 2, catalogReads)
}
