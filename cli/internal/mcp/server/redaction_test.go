// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

// echoingAPI answers every request with an error that repeats its bearer.
func echoingAPI(t *testing.T) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `{"source":"DAYTONA_API","code":"INTERNAL","message":%q}`, "saw "+req.Header.Get("Authorization"))
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

func TestToolErrorsDoNotEchoTheCredential(t *testing.T) {
	// Given: an API that repeats the bearer in its error text.
	upstream := echoingAPI(t)
	releases := &ResultReleases{}
	defer releases.Close()
	session := modeClient(t, New(Options{Credentials: modeProfile(t, upstream.URL), Transport: Stdio,
		Project: creds.Project{ID: "project-a", Name: "Project A"}, Results: releases}))
	// When.
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "sandbox_list", Arguments: map[string]any{}})
	// Then.
	require.NoError(t, err)
	require.True(t, result.IsError)
	text := result.Content[0].(*mcp.TextContent).Text
	require.Contains(t, text, "[redacted]")
	require.NotContains(t, text, "Bearer test")
}

func TestOneSandboxConnectionErrorDoesNotEchoTheCredential(t *testing.T) {
	// Given: the sandbox lookup fails with an error that repeats the bearer.
	upstream := echoingAPI(t)
	releases := &ResultReleases{}
	defer releases.Close()
	s := New(Options{Credentials: modeProfile(t, upstream.URL), Transport: Stdio,
		Project: creds.Project{ID: "project-a", Name: "Project A"}, Sandbox: "s1", Results: releases})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer ss.Close()
	// When.
	_, err = mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	// Then.
	var rpc *jsonrpc.Error
	require.ErrorAs(t, err, &rpc)
	require.True(t, strings.Contains(rpc.Message, "[redacted]"), rpc.Message)
	require.NotContains(t, rpc.Message, "Bearer test")
}

func TestStructuredResultIsWithheldWhenItsCredentialCannotBeScrubbedAsJSON(t *testing.T) {
	// Given: a credential that appears in structured content as a number, where
	// its replacement would not be JSON.
	ctx := creds.WithTokenRedaction(t.Context(), "1234567890123")
	call := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: "count 1234567890123"}},
		StructuredContent: map[string]any{"count": 1234567890123},
	}
	// When
	RedactResult(ctx, call)
	// Then: the result is withheld as an error, and nothing carries the credential.
	require.True(t, call.IsError)
	require.Nil(t, call.StructuredContent)
	require.Len(t, call.Content, 1)
	require.NotContains(t, call.Content[0].(*mcp.TextContent).Text, "1234567890123")
}

func TestStructuredResultKeepsItsShapeWhenItsCredentialIsScrubbed(t *testing.T) {
	// Given: a credential inside a string of structured content.
	ctx := creds.WithTokenRedaction(t.Context(), "secret-token")
	call := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: "saw secret-token"}},
		StructuredContent: map[string]any{"message": "saw secret-token", "count": 12345678901234567},
	}
	// When
	RedactResult(ctx, call)
	// Then: the text and structure stay, with the credential replaced and the
	// large integer kept as written.
	require.False(t, call.IsError)
	require.Equal(t, "saw [redacted]", call.Content[0].(*mcp.TextContent).Text)
	raw, err := json.Marshal(call.StructuredContent)
	require.NoError(t, err)
	require.JSONEq(t, `{"message":"saw [redacted]","count":12345678901234567}`, string(raw))
}

func TestStructuredResultIsScrubbedWhateverItsJSONEscapes(t *testing.T) {
	// Given: structured content whose credential reaches the JSON text through
	// unicode escapes no text form of it matches, in a value and in a key.
	ctx := creds.WithTokenRedaction(t.Context(), "secret-token")
	call := &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: "ok"}},
		StructuredContent: map[string]any{
			"echo":   json.RawMessage(`"\u0073ecret-token"`),
			"nested": json.RawMessage(`{"\u0073ecret-token":["x"]}`),
		},
	}
	// When
	RedactResult(ctx, call)
	// Then
	raw, err := json.Marshal(call.StructuredContent)
	require.NoError(t, err)
	require.False(t, call.IsError)
	require.JSONEq(t, `{"echo":"[redacted]","nested":{"[redacted]":["x"]}}`, string(raw))
}

func TestStructuredResultIsWithheldWhenTwoKeysRedactToOne(t *testing.T) {
	// Given: two keys that differ only in the credential they hold.
	ctx := creds.WithTokenRedaction(t.Context(), "secret-token")
	call := &mcp.CallToolResult{StructuredContent: map[string]any{"a-secret-token": 1, "a-[redacted]": 2}}
	// When
	RedactResult(ctx, call)
	// Then
	require.True(t, call.IsError)
	require.Nil(t, call.StructuredContent)
}

func TestTextCopyOfAStructuredResultIsScrubbedWhateverItsJSONEscapes(t *testing.T) {
	// Given: a typed result as the SDK builds it, its text the structured
	// content's JSON, with a credential written through a unicode escape.
	ctx := creds.WithTokenRedaction(t.Context(), "secret-token")
	structured := json.RawMessage(`{"echo":"\u0073ecret-token"}`)
	call := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(structured)}, &mcp.TextContent{Text: "note secret-token"}},
		StructuredContent: structured,
	}
	// When
	RedactResult(ctx, call)
	// Then: the JSON copy carries the scrubbed value, and other text is scrubbed.
	require.False(t, call.IsError)
	require.JSONEq(t, `{"echo":"[redacted]"}`, call.Content[0].(*mcp.TextContent).Text)
	require.Equal(t, "note [redacted]", call.Content[1].(*mcp.TextContent).Text)
}

func TestRedactResultScrubsTheErrorCodeWithoutChangingASharedMetaMap(t *testing.T) {
	// Given: a result whose error-code metadata holds the credential, in a
	// map another result also holds.
	ctx := creds.WithTokenRedaction(t.Context(), "secret-token")
	shared := mcp.Meta{"com.daytona/error_code": "secret-token", "other": "kept"}
	call := &mcp.CallToolResult{IsError: true, Meta: shared, Content: []mcp.Content{&mcp.TextContent{Text: "failed"}}}
	// When
	RedactResult(ctx, call)
	// Then
	require.Equal(t, "[redacted]", call.Meta["com.daytona/error_code"])
	require.Equal(t, "kept", call.Meta["other"])
	require.Equal(t, "secret-token", shared["com.daytona/error_code"])
}

func TestRedactResultScrubsTheErrorCodeOfASuccessfulResult(t *testing.T) {
	// Given: a successful result whose error-code metadata holds the
	// credential.
	ctx := creds.WithTokenRedaction(t.Context(), "secret-token")
	call := &mcp.CallToolResult{Meta: mcp.Meta{"com.daytona/error_code": "secret-token"},
		Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}
	// When
	RedactResult(ctx, call)
	// Then: scrubbed too, and the result stays successful.
	require.False(t, call.IsError)
	require.Equal(t, "[redacted]", call.Meta["com.daytona/error_code"])
}
