// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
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
