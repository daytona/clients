// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func runFile(t *testing.T, daemon *sandboxtest.Daemon, tool string, input any) sandboxtools.Result {
	t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	result := sandboxtools.Run(t.Context(), state, sandboxtools.Env{
		SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux, Grant: sandboxtools.Grant{FS: true},
	}, tool, raw, nil)
	t.Cleanup(result.Release)
	return result
}

func TestFileTools_whenPathIsInvalidMakeNoRequest(t *testing.T) {
	// Given
	for _, tool := range []string{"sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_files"} {
		for _, path := range []string{"/" + strings.Repeat("x", 4096), "/bad\npath", "/bad\u202epath"} {
			t.Run(tool+"/"+path[:4], func(t *testing.T) {
				daemon := sandboxtest.New(t)
				input := map[string]any{"path": path}
				switch tool {
				case "sandbox_write_file":
					input["content"] = "data"
				case "sandbox_edit_file":
					input["old_text"], input["new_text"] = "old", "new"
				}
				// When
				result := runFile(t, daemon, tool, input)
				// Then
				require.Equal(t, "BAD_REQUEST", result.Code)
				require.Empty(t, daemon.Requests())
			})
		}
	}
}

func TestWriteFile_whenAtomicUploadIsUnsupported(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"ATOMIC_UPLOAD_UNSUPPORTED", 409},
		{"BAD_REQUEST", 400},
	} {
		t.Run(tc.code, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/new.txt", []byte("old"))
			daemon.LinkFile("/app/new.txt", "/app/link")
			daemon.SetAtomicFailure(tc.status, tc.code)
			// When
			result := runFile(t, daemon, "sandbox_write_file", map[string]string{"path": "/app/new.txt", "content": "written"})
			// Then
			require.False(t, result.Tool.IsError)
			require.True(t, result.Delivered)
			require.Equal(t, []byte("written"), daemon.File("/app/new.txt"))
			require.Equal(t, []byte("written"), daemon.File("/app/link"), "fallback writes in place")
			require.Len(t, daemon.Requests(), 2)
		})
	}
}

func TestEditFile_whenLFInputTargetsCRLFFile(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/app/file", []byte("before\r\nold\r\ntext\r\nafter\r\n"))
	// When
	result := runFile(t, daemon, "sandbox_edit_file", map[string]string{
		"path": "/app/file", "old_text": "old\ntext", "new_text": "new\nlines",
	})
	// Then
	require.False(t, result.Tool.IsError)
	require.Equal(t, []byte("before\r\nnew\r\nlines\r\nafter\r\n"), daemon.File("/app/file"))
}

func TestEditFile_whenSourceContainsBinaryData(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	original := append([]byte(strings.Repeat("x", 8192)), 0xff, 0)
	daemon.PutFile("/app/file", original)
	// When
	result := runFile(t, daemon, "sandbox_edit_file", map[string]string{
		"path": "/app/file", "old_text": "x", "new_text": "y",
	})
	// Then
	require.Equal(t, "BINARY_FILE", result.Code)
	require.False(t, result.Delivered)
	require.Equal(t, original, daemon.File("/app/file"))
}

func TestEditFile_whenExpansionWouldAllocateGigabyte(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	daemon.PutFile("/app/file", []byte(strings.Repeat("x", 1<<20)))
	input := map[string]any{
		"path": "/app/file", "old_text": "x", "new_text": strings.Repeat("y", 1024), "replace_all": true,
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	// When
	result := runFile(t, daemon, "sandbox_edit_file", input)
	// Then
	runtime.ReadMemStats(&after)
	require.Equal(t, "PAYLOAD_TOO_LARGE", result.Code)
	require.False(t, result.Delivered)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(32<<20))
}

func TestListFiles_whenRecursiveListingFails(t *testing.T) {
	for _, status := range []int{400, 403, 404} {
		t.Run(string(rune(status)), func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			daemon.PutFile("/app/.hidden", []byte("x"))
			daemon.SetListingFailure(3, status)
			// When
			result := runFile(t, daemon, "sandbox_list_files", map[string]any{"path": "/app", "depth": 3})
			// Then
			require.False(t, result.Tool.IsError)
			require.Len(t, daemon.Requests(), 2)
			data, err := json.Marshal(result.Tool.StructuredContent)
			require.NoError(t, err)
			var output struct {
				Truncated bool `json:"truncated"`
				Entries   []struct {
					Path string `json:"path"`
				} `json:"entries"`
			}
			require.NoError(t, json.Unmarshal(data, &output))
			require.True(t, output.Truncated)
			require.Equal(t, ".hidden", output.Entries[0].Path)
		})
	}
}
