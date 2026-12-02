// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestStructuredResult_whenJSONEscapingSpendsBudget(t *testing.T) {
	// Given
	for _, text := range []string{
		strings.Repeat("界", 19000), strings.Repeat("<", 3200), strings.Repeat("😀", 19000),
	} {
		t.Run(text[:3], func(t *testing.T) {
			value := struct {
				Text string `json:"text"`
			}{text}
			// When
			result := structuredResult(value)
			// Then
			require.False(t, result.Tool.IsError)
			structured, err := json.Marshal(result.Tool.StructuredContent)
			require.NoError(t, err)
			count := utf8.RuneCount(structured)
			for _, block := range result.Tool.Content {
				content, ok := block.(*mcp.TextContent)
				require.True(t, ok)
				count += utf8.RuneCountInString(content.Text)
			}
			require.LessOrEqual(t, count, resultBudget)
		})
	}
}

func TestResultCharacters_whenWireEscapingDiffersFromContent(t *testing.T) {
	// Given
	result := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: "😀<"}},
		StructuredContent: map[string]string{"path": "<"},
	}
	// When
	characters, err := ResultCharacters(result)
	// Then: two text code points and twelve compact JSON code points.
	require.NoError(t, err)
	require.Equal(t, 14, characters)
}

func TestErrorResult_whenMessageIsOversized(t *testing.T) {
	// Given
	guest := &daemonError{Code: "FILE_NOT_FOUND", Message: strings.Repeat("界", 20000), TraceID: "trace"}
	// When
	result := (&call{}).failure(guest)
	// Then
	content, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.LessOrEqual(t, utf8.RuneCountInString(content.Text), errorBudget)
	require.Contains(t, content.Text, "FILE_NOT_FOUND")
	require.Contains(t, content.Text, "trace")
}

func TestRelease_whenServerFinishesSendingTwice(t *testing.T) {
	// Given
	releases := 0
	result := textResult("done").withRelease(func() { releases++ })
	result.Release()
	// When
	result.Release()
	// Then
	require.Equal(t, 1, releases)
}

func TestClipError_neverEndsInsideACredential(t *testing.T) {
	// Built at run time, so the secret scan does not read it as a credential.
	token := "eyJ" + "hbGciOiJSUzI1NiJ9." + strings.Repeat("payload", 20) + ".signature-_~+/="
	for name, tc := range map[string]struct {
		value, want string
	}{
		"credential across the cut": {strings.Repeat("ab ", 30) + token, strings.Repeat("ab ", 30)},
		"one long run":              {strings.Repeat("x", 80) + token, ""},
		"cut between words":         {strings.Repeat("word ", 40), strings.Repeat("word ", 20)},
		"short value":               {"daemon failed", "daemon failed"},
		"credential with colons":    {strings.Repeat("ab ", 30) + "key:abc%" + token, strings.Repeat("ab ", 30)},
		"multibyte before the run":  {strings.Repeat("é", 95) + token, strings.Repeat("é", 95)},
	} {
		t.Run(name, func(t *testing.T) {
			// When
			got := clipError(tc.value, 100)
			// Then: the cut moved back to the run's start, so the text holds
			// a credential whole or not at all.
			require.Equal(t, tc.want, got)
			require.NotContains(t, got, "eyJ")
		})
	}
}

func TestFailure_whenAGuestEchoesACredentialItIsKeptWholeOrDropped(t *testing.T) {
	token := "eyJ" + "hbGciOiJSUzI1NiJ9." + strings.Repeat("payload", 20) + ".signature"
	// Given: a daemon error whose message puts a credential across the clip,
	// and a trace ID longer than its limit.
	c := &call{}
	err := &daemonError{
		Status: http.StatusBadRequest, Code: "BAD_REQUEST", Source: "DAYTONA_DAEMON",
		Message: "padding: " + strings.Repeat("x ", 4486) + token, TraceID: strings.Repeat("t", 200) + token,
	}
	// When
	result := c.failure(err)
	// Then: no part of either reaches the text.
	content, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.NotContains(t, content.Text, "eyJ")
	require.NotContains(t, content.Text, "(trace")
	require.True(t, strings.HasPrefix(content.Text, "BAD_REQUEST: padding: "), content.Text)
}
