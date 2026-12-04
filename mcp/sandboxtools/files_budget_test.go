// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func resultCharacters(t *testing.T, result *mcp.CallToolResult) int {
	t.Helper()
	count, err := sandboxtools.ResultCharacters(result)
	require.NoError(t, err)
	return count
}

func TestWriteFile_whenPathRequiresHTMLWireEscaping(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	path := "/" + strings.Repeat("<", 4095)
	// When
	result := runFile(t, daemon, "sandbox_write_file", map[string]string{"path": path, "content": "written"})
	// Then
	require.False(t, result.Tool.IsError, "an acknowledged write must keep its success result")
	require.True(t, result.Delivered)
	require.Equal(t, []byte("written"), daemon.File(path))
	require.LessOrEqual(t, resultCharacters(t, result.Tool), 40000)
}

func TestListFiles_whenResultBudgetDropsEntries(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	for i := range 600 {
		name := fmt.Sprintf("/app/file-%03d-%s", i, strings.Repeat("界", 50))
		daemon.PutFile(name, []byte("file"))
	}
	// When
	result := runFile(t, daemon, "sandbox_list_files", map[string]string{"path": "/app"})
	// Then
	require.False(t, result.Tool.IsError)
	require.LessOrEqual(t, resultCharacters(t, result.Tool), 40000)
	data, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(t, err)
	var output struct {
		Entries []json.RawMessage `json:"entries"`
		Omitted int               `json:"omitted_entries"`
	}
	require.NoError(t, json.Unmarshal(data, &output))
	require.Less(t, len(output.Entries), 500)
	require.Equal(t, 600-len(output.Entries), output.Omitted)
}

func TestEditFile_whenExcerptsSpendBudgetStillReportsWrite(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	path := "/" + strings.Repeat("p", 4095)
	daemon.PutFile(path, []byte(strings.Repeat(strings.Repeat("界", 3000)+"old\n", 10)))
	// When
	result := runFile(t, daemon, "sandbox_edit_file", map[string]any{
		"path": path, "old_text": "old", "new_text": "new", "replace_all": true,
	})
	// Then
	require.False(t, result.Tool.IsError)
	require.True(t, result.Delivered)
	require.LessOrEqual(t, resultCharacters(t, result.Tool), 40000)
	data, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(t, err)
	var output struct {
		Path         string            `json:"path"`
		Replacements int               `json:"replacements"`
		Excerpts     []json.RawMessage `json:"excerpts"`
		Omitted      int               `json:"omitted_excerpts"`
	}
	require.NoError(t, json.Unmarshal(data, &output))
	require.Equal(t, path, output.Path)
	require.Equal(t, 10, output.Replacements)
	require.Equal(t, 10-len(output.Excerpts), output.Omitted)
	require.Positive(t, output.Omitted)
}

func TestEditFile_whenMatchCountIsNotOneWritesNothing(t *testing.T) {
	for _, content := range []string{"nothing matches", "old;old"} {
		t.Run(content, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/file", []byte(content))
			// When
			result := runFile(t, daemon, "sandbox_edit_file", map[string]string{
				"path": "/app/file", "old_text": "old", "new_text": "new",
			})
			// Then
			require.Equal(t, "BAD_REQUEST", result.Code)
			require.False(t, result.Delivered)
			require.Equal(t, []byte(content), daemon.File("/app/file"))
		})
	}
}

func TestListFiles_whenAnEntryIsLongOnTheWireListsIt(t *testing.T) {
	// Given: an entry whose path is about 24 KiB once JSON-escaped.
	daemon := sandboxtest.New(t)
	daemon.PutFile("/app/"+strings.Repeat("<", 4000), []byte("file"))
	// When
	result := runFile(t, daemon, "sandbox_list_files", map[string]string{"path": "/app"})
	// Then
	require.False(t, result.Tool.IsError)
	data, err := json.Marshal(result.Tool.StructuredContent)
	require.NoError(t, err)
	var output struct {
		Entries []json.RawMessage `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(data, &output))
	require.Len(t, output.Entries, 1)
}
