// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type readFileRequest struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func runFileRead(t *testing.T, daemon *sandboxtest.Daemon, input readFileRequest) sandboxtools.Result {
	t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	result := sandboxtools.Run(t.Context(), sandboxtools.NewState(sandboxtools.StateConfig{}),
		sandboxtools.Env{
			SandboxID: "file-test", Daemon: daemon, OS: sandboxtools.OSLinux,
			Grant: sandboxtools.Grant{FS: true},
		}, "sandbox_read_file", raw, nil)
	t.Cleanup(result.Release)
	return result
}

func fileReadText(t *testing.T, result sandboxtools.Result) (map[string]string, string) {
	t.Helper()
	require.NotNil(t, result.Tool)
	require.False(t, result.Tool.IsError, "%+v", result.Tool.Content)
	require.Nil(t, result.Tool.StructuredContent)
	require.Len(t, result.Tool.Content, 1)
	header, body, ok := strings.Cut(fileResultText(t, result), "\n\n")
	require.True(t, ok)
	fields := make(map[string]string)
	for line := range strings.SplitSeq(header, "\n") {
		key, value, found := strings.Cut(line, ": ")
		require.True(t, found)
		fields[key] = value
	}
	return fields, body
}

func fileResultText(t *testing.T, result sandboxtools.Result) string {
	t.Helper()
	require.NotNil(t, result.Tool)
	require.NotEmpty(t, result.Tool.Content)
	content, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return content.Text
}

func TestReadFilePreservesSelectedText(t *testing.T) {
	for _, tc := range []struct {
		name, content, expected, ending, end string
		offset                               int64
		limit                                int
	}{
		{"empty", "", "", "none", "0", 1, 2000},
		{"lf", "first\nsecond\n", "first\nsecond\n", "lf", "2", 1, 2000},
		{"crlf range", "first\r\nsecond\r\nthird", "second\r\n", "crlf", "2", 2, 1},
		{"mixed", "first\r\nsecond\nthird", "first\r\nsecond\nthird", "mixed", "3", 1, 2000},
		{"unterminated", "final", "final", "none", "1", 1, 2000},
		{"past eof", "one\n", "", "none", "1", 8, 2000},
		{"literal replacement rune", "valid \ufffd\n", "valid \ufffd\n", "lf", "1", 1, 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/workspace/read.txt", []byte(tc.content))
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "read.txt", Offset: tc.offset, Limit: tc.limit})
			// Then
			header, body := fileReadText(t, result)
			require.Equal(t, tc.expected, body)
			require.Equal(t, tc.ending, header["line_ending"])
			require.Equal(t, tc.end, header["end_line"])
			if tc.name == "past eof" {
				require.Contains(t, header["note"], "1 lines")
			}
			require.Equal(t, "/workspace/read.txt", header["path"])
			require.Equal(t, "0", header["replaced_bytes"])
			require.False(t, result.Delivered)
		})
	}
}

func TestReadFilePreservesRunesAcrossSampleBoundary(t *testing.T) {
	for _, padding := range []int{8189, 8190, 8191} {
		t.Run(strings.Repeat("x", padding%3+1), func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			content := strings.Repeat("x", padding) + "🙂界\n"
			daemon.PutFile("/text", []byte(content))
			// When
			result := runFileRead(t, daemon, readFileRequest{Path: "/text"})
			// Then
			header, body := fileReadText(t, result)
			require.Equal(t, content, body)
			require.Equal(t, "0", header["replaced_bytes"])
		})
	}
}

func TestReadFileReplacesEachLateInvalidByteAndNUL(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	prefix := strings.Repeat("a", 8192)
	daemon.PutFile("/text", append([]byte(prefix), 0xff, 0, 0xe0, 0x80, 0x80, '\n'))
	// When
	result := runFileRead(t, daemon, readFileRequest{Path: "/text"})
	// Then
	header, body := fileReadText(t, result)
	require.Equal(t, prefix+strings.Repeat("\ufffd", 5)+"\n", body)
	require.Equal(t, "5", header["replaced_bytes"])
}

func TestReadFileAcceptsIntegersWrittenAsDecimals(t *testing.T) {
	// Given: JSON Schema counts 2.0 and 2e0 as integers.
	daemon := sandboxtest.New(t)
	daemon.PutFile("/text", []byte("one\ntwo\nthree\nfour\n"))
	// When
	result := sandboxtools.Run(t.Context(), sandboxtools.NewState(sandboxtools.StateConfig{}),
		sandboxtools.Env{SandboxID: "file-test", Daemon: daemon, OS: sandboxtools.OSLinux, Grant: sandboxtools.Grant{FS: true}},
		"sandbox_read_file", json.RawMessage(`{"path":"/text","offset":2e0,"limit":2.0}`), nil)
	defer result.Release()
	// Then: the read takes them as 2 and 2.
	_, body := fileReadText(t, result)
	require.Equal(t, "two\nthree\n", body)
}

func TestReadFileRejectsInvalidArgumentsBeforeRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"too long", `{"path":"` + strings.Repeat("x", 4097) + `"}`},
		{"control", `{"path":"bad\npath"}`},
		{"format", `{"path":"bad\u202epath"}`},
		{"line separator", `{"path":"bad\u2028path"}`},
		{"offset zero", `{"path":"/text","offset":0}`},
		{"offset negative", `{"path":"/text","offset":-1}`},
		{"fractional", `{"path":"/text","offset":1.5}`},
		{"limit zero", `{"path":"/text","limit":0}`},
		{"limit too large", `{"path":"/text","limit":2001}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			// When
			result := sandboxtools.Run(t.Context(), sandboxtools.NewState(sandboxtools.StateConfig{}),
				sandboxtools.Env{Daemon: daemon, Grant: sandboxtools.Grant{FS: true}},
				"sandbox_read_file", json.RawMessage(tc.raw), nil)
			defer result.Release()
			// Then
			require.True(t, result.Tool.IsError)
			require.Equal(t, "BAD_REQUEST", result.Code)
			require.Empty(t, daemon.Requests())
		})
	}
}
