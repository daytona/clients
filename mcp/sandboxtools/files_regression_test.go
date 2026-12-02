// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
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
