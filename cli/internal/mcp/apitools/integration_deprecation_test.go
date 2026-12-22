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

func TestRuntimeMissingResourceDoesNotPointAtADeprecatedOperation(t *testing.T) {
	// Given: a replacement addressed by ID, whose 404 is a missing resource.
	current, exists := apiindex.Lookup("get_image")
	require.True(t, exists)
	old := current
	old.ID, old.Deprecated, old.Replacement = "get_image_fixture", true, current.ID
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: http.StatusNotFound, body: `{"code":"NOT_FOUND","message":"missing","source":"DAYTONA_API"}`}
	})
	deps := &runtimeDeps{home: upstream.client(), kind: "api_key"}
	session := runtimeFixtureSession(t, executor{deps: deps, operations: []apiindex.Operation{current, old}}, 45*time.Second)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": current.ID, "path_params": map[string]string{"id": "img_fixture"}}})
	// Then
	require.NotContains(t, runtimeError(t, result, "NOT_FOUND"), old.ID)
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
