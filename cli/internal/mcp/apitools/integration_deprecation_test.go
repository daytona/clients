// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

var runtimeDeprecatedLists = []struct{ query, deprecated, replacement string }{
	{"list images", "list_images", "search_images"},
	{"list secrets", "list_secrets", "search_secrets"},
	{"list snapshots", "list_snapshots", "search_snapshots"},
	{"list volumes", "list_volumes", "search_volumes"},
}

func TestRuntimeSearchPutsAReplacementBeforeItsDeprecatedOperation(t *testing.T) {
	for _, tc := range runtimeDeprecatedLists {
		t.Run(tc.deprecated, func(t *testing.T) {
			// Given
			session := runtimeSession(t, &runtimeDeps{kind: "api_key"})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
				Arguments: map[string]any{"query": tc.query, "limit": 10}})
			// Then
			require.False(t, result.IsError)
			output := runtimeDecode[SearchOutput](t, result.StructuredContent)
			require.NotEmpty(t, output.Operations)
			first := output.Operations[0]
			require.Equal(t, tc.replacement, first.Operation)
			require.Empty(t, first.Replacement)
			at := slices.IndexFunc(output.Operations, func(op SearchOperation) bool { return op.Operation == tc.deprecated })
			require.Positive(t, at)
			require.Equal(t, tc.replacement, output.Operations[at].Replacement)
		})
	}
}

func TestRuntimeSearchRanksAReplacementWhereItsDeprecatedOperationWould(t *testing.T) {
	old, exists := apiindex.Lookup("list_images")
	require.True(t, exists)
	current, exists := apiindex.Lookup("search_images")
	require.True(t, exists)
	for _, tc := range []struct{ name, query, rival, rivalID string }{
		// No verb: the list, its replacement and the rival score the same.
		{"equal score", "images", "delete_image", "delete_image"},
		// The list's verb: the list and the rival outscore the replacement.
		{"higher score", "list images", "list_image_builds", "list_image_x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a rival whose name is longer than the list's and shorter
			// than the replacement's, so of the two only the list precedes it.
			rival, exists := apiindex.Lookup(tc.rival)
			require.True(t, exists)
			rival.ID = tc.rivalID
			e := executor{deps: &runtimeDeps{kind: "api_key"}, operations: []apiindex.Operation{rival, old, current}}
			// When
			_, found, err := e.search(t.Context(), nil, SearchInput{Query: tc.query, Limit: 1})
			// Then: the replacement takes the list's place, ahead of the rival.
			require.NoError(t, err)
			require.Len(t, found.Operations, 1)
			require.Equal(t, current.ID, found.Operations[0].Operation)
		})
	}
}

func TestRuntimeSearchOmitsTheRetiredSandboxUsageRead(t *testing.T) {
	// Given
	session := runtimeSession(t, &runtimeDeps{kind: "api_key"})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_search",
		Arguments: map[string]any{"query": "get current sandbox usage", "limit": 10}})
	// Then
	require.False(t, result.IsError)
	for _, op := range runtimeDecode[SearchOutput](t, result.StructuredContent).Operations {
		require.NotEqual(t, "get_sandbox_usage", op.Operation)
	}
}

func TestRuntimeRetiredListPointsAtItsReplacement(t *testing.T) {
	for _, tc := range runtimeDeprecatedLists {
		t.Run(tc.deprecated, func(t *testing.T) {
			// Given: a deployment that serves this list from search.
			upstream := newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
				return runtimeReply{status: http.StatusGone,
					body: `{"code":"GONE","message":"list retired","source":"DAYTONA_API","replacement":"` + r.URL.Path + `/search"}`}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key"})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": tc.deprecated}})
			// Then
			require.Contains(t, runtimeError(t, result, "GONE"), "use "+tc.replacement+" instead")
			require.Len(t, upstream.requests(), 1)
		})
	}
}

func TestRuntimeUnservedSearchPointsAtTheList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
		hinted bool
	}{
		{"not configured", http.StatusNotImplemented, "SEARCH_NOT_CONFIGURED", true},
		{"route missing", http.StatusNotFound, "NOT_FOUND", true},
		{"another refusal", http.StatusNotImplemented, "NOT_IMPLEMENTED", false},
		{"temporarily unavailable", http.StatusServiceUnavailable, "SEARCH_UNAVAILABLE", false},
	} {
		for _, list := range runtimeDeprecatedLists {
			t.Run(tc.name+"/"+list.replacement, func(t *testing.T) {
				// Given
				upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
					return runtimeReply{status: tc.status, headers: http.Header{"Retry-After": {"1"}},
						body: `{"code":"` + tc.code + `","message":"search refused","source":"DAYTONA_API"}`}
				})
				session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key"})
				// When
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
					Arguments: map[string]any{"operation": list.replacement}})
				// Then: only a deployment without search is sent to the list.
				message := runtimeError(t, result, tc.code)
				if tc.hinted {
					require.Contains(t, message, "use "+list.deprecated+" instead")
				} else {
					require.NotContains(t, message, list.deprecated)
				}
				require.Len(t, upstream.requests(), 1)
			})
		}
	}
}

func TestRuntimeMissingResourceIsNotTakenForAnUnservedSearch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
		hinted bool
	}{
		{"missing resource", http.StatusNotFound, "NOT_FOUND", false},
		{"search not configured", http.StatusNotImplemented, "SEARCH_NOT_CONFIGURED", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a replacement addressed by ID, whose 404 is a missing resource.
			current, exists := apiindex.Lookup("get_image")
			require.True(t, exists)
			old := current
			old.ID, old.Deprecated, old.Replacement = "get_image_fixture", true, current.ID
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: tc.status, body: `{"code":"` + tc.code + `","message":"refused","source":"DAYTONA_API"}`}
			})
			deps := &runtimeDeps{home: upstream.client(), kind: "api_key"}
			session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{current, old}}, 45*time.Second)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": current.ID, "path_params": map[string]string{"id": "img_fixture"}}})
			// Then: only the answer that cannot be a missing resource is hinted.
			message := runtimeError(t, result, tc.code)
			if tc.hinted {
				require.Contains(t, message, "use "+old.ID+" instead")
			} else {
				require.NotContains(t, message, old.ID)
			}
		})
	}
}

func TestRuntimeNeverNamesAReplacementTheCredentialCannotCall(t *testing.T) {
	// Given: a replacement that only an API key can call, and a sign-in.
	old, exists := apiindex.Lookup("list_images")
	require.True(t, exists)
	current, exists := apiindex.Lookup("search_images")
	require.True(t, exists)
	current.Security = []string{"api_key"}
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: http.StatusGone, body: `{"code":"GONE","message":"list retired","source":"DAYTONA_API"}`}
	})
	e := executor{deps: &runtimeDeps{home: upstream.client(), kind: "oauth"}, operations: []apiindex.Operation{old, current}}
	// When
	_, found, err := e.search(t.Context(), nil, SearchInput{Query: "list images"})
	require.NoError(t, err)
	result := runtimeCall(t, runtimeFixtureSession(t, e, 45*time.Second), &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": old.ID}})
	// Then: neither the search result nor the refusal names it.
	require.Len(t, found.Operations, 1)
	require.Equal(t, old.ID, found.Operations[0].Operation)
	require.Empty(t, found.Operations[0].Replacement)
	require.NotContains(t, runtimeError(t, result, "GONE"), current.ID)
}

func TestRuntimeNeverLeansOnADeprecatedOperationTheCredentialCannotCall(t *testing.T) {
	// Given: a deprecated list that only an API key can call, and a sign-in.
	old, exists := apiindex.Lookup("list_images")
	require.True(t, exists)
	old.Security = []string{"api_key"}
	current, exists := apiindex.Lookup("search_images")
	require.True(t, exists)
	builds, exists := apiindex.Lookup("list_image_builds")
	require.True(t, exists)
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: http.StatusNotImplemented,
			body: `{"code":"SEARCH_NOT_CONFIGURED","message":"search refused","source":"DAYTONA_API"}`}
	})
	e := executor{deps: &runtimeDeps{home: upstream.client(), kind: "oauth"}, operations: []apiindex.Operation{old, current, builds}}
	// When
	_, found, err := e.search(t.Context(), nil, SearchInput{Query: "list images"})
	require.NoError(t, err)
	result := runtimeCall(t, runtimeFixtureSession(t, e, 45*time.Second), &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": current.ID}})
	// Then: the replacement does not take the list's rank, and its refusal
	// does not name the list.
	require.Len(t, found.Operations, 2)
	require.Equal(t, builds.ID, found.Operations[0].Operation)
	require.Equal(t, current.ID, found.Operations[1].Operation)
	require.NotContains(t, runtimeError(t, result, "SEARCH_NOT_CONFIGURED"), old.ID)
}
