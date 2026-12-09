// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestEditFile_whenLineEndingsVaryPreservesTargetStyle(t *testing.T) {
	for _, tc := range []struct{ name, source, old, replacement, want string }{
		{"CRLF old LF new", "old\r\ntext\r\n", "old\r\ntext", "new\nlines", "new\r\nlines\r\n"},
		{"LF region", "header\r\nold\ntext\n", "old\ntext", "new\nlines", "header\r\nnew\nlines\n"},
		{"CRLF region", "header\nold\r\ntext\r\n", "old\ntext", "new\nlines", "header\nnew\r\nlines\r\n"},
		{"CRLF old new with lone CR", "old\r\n", "old\r\n", "a\rb\nc\r\n", "a\rb\r\nc\r\n"},
		{"newline only", "a\r\nb", "\n", "\nextra\n", "a\r\nextra\r\nb"},
		{"leading LF", "a\r\nold\r\n", "\nold", "\nnew", "a\r\nnew\r\n"},
		{"trailing LF", "old\r\n", "old\n", "new\n", "new\r\n"},
		{"valid raw LF wins", "a\r\nb\nc", "\n", "\nextra\n", "a\r\nb\nextra\nc"},
		{"valid raw CR wins", "a\r\nb\rc", "\r", "!", "a\r\nb!c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/file", []byte(tc.source))
			// When
			result := runFile(t, daemon, "sandbox_edit_file", map[string]string{
				"path": "/app/file", "old_text": tc.old, "new_text": tc.replacement,
			})
			// Then
			require.False(t, result.Tool.IsError, fileResultText(t, result))
			require.Equal(t, tc.want, string(daemon.File("/app/file")))
			data, err := json.Marshal(result.Tool.StructuredContent)
			require.NoError(t, err)
			var output struct {
				Replacements int               `json:"replacements"`
				Excerpts     []json.RawMessage `json:"excerpts"`
			}
			require.NoError(t, json.Unmarshal(data, &output))
			require.Equal(t, 1, output.Replacements)
			require.Len(t, output.Excerpts, 1)
		})
	}
}

func TestEditFile_whenReplaceAllSkipsPartialCRLFPairs(t *testing.T) {
	for _, tc := range []struct{ name, source, old, replacement, want string }{
		{"LF mixed", "a\r\nb\nc\nd", "\n", "!", "a\r\nb!c!d"},
		{"CR mixed", "a\r\nb\rc\rd", "\r", "!", "a\r\nb!c!d"},
		{"CRLF fallback", "a\r\nb\r\nc", "\n", "\nextra\n", "a\r\nextra\r\nb\r\nextra\r\nc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/file", []byte(tc.source))
			// When
			result := runFile(t, daemon, "sandbox_edit_file", map[string]any{
				"path": "/app/file", "old_text": tc.old, "new_text": tc.replacement, "replace_all": true,
			})
			// Then
			require.False(t, result.Tool.IsError, fileResultText(t, result))
			require.Equal(t, tc.want, string(daemon.File("/app/file")))
			data, err := json.Marshal(result.Tool.StructuredContent)
			require.NoError(t, err)
			var output struct {
				Replacements int               `json:"replacements"`
				Excerpts     []json.RawMessage `json:"excerpts"`
			}
			require.NoError(t, json.Unmarshal(data, &output))
			require.Equal(t, 2, output.Replacements)
			require.Len(t, output.Excerpts, 2)
		})
	}
}

func TestEditFile_whenOnlyMatchSplitsCRLFRejectsWithoutWriting(t *testing.T) {
	for _, old := range []string{"\r", "old\r", "\nold\r"} {
		t.Run(strconv.Quote(old), func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/file", []byte("a\r\nold\r\n"))
			// When
			result := runFile(t, daemon, "sandbox_edit_file", map[string]string{
				"path": "/app/file", "old_text": old, "new_text": "new",
			})
			// Then
			require.Equal(t, "BAD_REQUEST", result.Code)
			require.False(t, result.Delivered)
		})
	}
}

func TestEditFile_whenMatchesOverlapRequiresDisambiguation(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/app/file", []byte("xaaay"))
	// When
	result := runFile(t, daemon, "sandbox_edit_file", map[string]string{
		"path": "/app/file", "old_text": "aa", "new_text": "b",
	})
	// Then
	require.Equal(t, "BAD_REQUEST", result.Code)
	require.False(t, result.Delivered)
}

func TestReadFile_whenSampleEndsWithIncompleteUTF8AtEOFRejectsBinary(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/app/file", []byte(strings.Repeat("a", 8191)+"\xe2"))
	// When
	result := runFile(t, daemon, "sandbox_read_file", map[string]string{"path": "/app/file"})
	// Then
	require.Equal(t, "BINARY_FILE", result.Code)
}

func TestReadFile_whenOffsetExceedsEOFKeepsActualLineCount(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		lines         int
	}{
		{"empty", "", 0},
		{"trailing newline", "one\ntwo\n", 2},
		{"unterminated", "one\ntwo", 2},
		{"long unterminated", strings.Repeat("a", 20000), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/file", []byte(tc.content))
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "/app/file", Offset: 10})
			// Then
			header, body := fileReadText(t, result)
			require.Empty(t, body)
			require.Equal(t, strconv.Itoa(tc.lines), header["end_line"])
			require.Contains(t, header["note"], strconv.Itoa(tc.lines)+" lines")
		})
	}
}
