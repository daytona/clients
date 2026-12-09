// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestSandboxEditAcceptsOneMiBOfEscapedText(t *testing.T) {
	for _, encoding := range []string{"CJK", "HTML"} {
		t.Run(encoding, func(t *testing.T) {
			// Given: total old_text + new_text is exactly 1 MiB in UTF-8.
			content := strings.Repeat("界", ((1<<20)-1)/3)
			if encoding == "HTML" {
				content = strings.Repeat("<b>x</b>", ((1<<20)-1)/8) + "padding"
			}
			require.Equal(t, (1<<20)-1, len(content))
			daemon := sandboxtest.New(t)
			daemon.PutFile("/workspace/file", []byte("x"))
			runtime := sandboxRuntime(t, daemon, nil)
			client, _ := sandboxTestClient(t, runtime)
			raw, err := json.Marshal(map[string]string{
				"sandbox": "s1", "path": "/workspace/file", "old_text": "x", "new_text": content,
			})
			require.NoError(t, err)
			if encoding == "CJK" {
				raw = []byte(strings.ReplaceAll(string(raw), "界", `\u754c`))
			}
			require.Greater(t, len(raw), 1<<20)
			require.Less(t, len(raw), 4<<20)

			// When.
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
				Name: "sandbox_edit_file", Arguments: json.RawMessage(raw),
			})

			// Then.
			require.NoError(t, err)
			require.False(t, result.IsError, sandboxText(result))
			require.Equal(t, content, string(daemon.File("/workspace/file")))
			size, err := sandboxtools.ResultCharacters(result)
			require.NoError(t, err)
			require.LessOrEqual(t, size, 40000)
			object, ok := result.StructuredContent.(map[string]any)
			require.True(t, ok)
			require.Equal(t, json.Number("1"), object["replacements"])
		})
	}
}

func TestSandboxReadFileKeepsCJKAndHTMLWithinResultBudget(t *testing.T) {
	for _, text := range []string{strings.Repeat("界", 36000), strings.Repeat("<>&", 12000)} {
		t.Run(text[:3], func(t *testing.T) {
			// Given.
			daemon := sandboxtest.New(t)
			daemon.PutFile("/workspace/file", []byte(text))
			runtime := sandboxRuntime(t, daemon, nil)
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_read_file"], map[string]any{
				"sandbox": "s1", "path": "/workspace/file",
			})

			// Then.
			require.False(t, result.IsError, sandboxText(result))
			require.Len(t, result.Content, 1)
			require.Nil(t, result.StructuredContent)
			_, body, found := strings.Cut(sandboxText(result), "\n\n")
			require.True(t, found)
			require.Equal(t, text, body)
			require.Equal(t, 36000, utf8.RuneCountInString(body))
		})
	}
}

func TestSandboxEditDoesNotExpandUnescapedHTMLPastRequestLimit(t *testing.T) {
	// Given: a client that keeps HTML literal sends a valid one-MiB edit.
	content := strings.Repeat("<", (1<<20)-1)
	daemon := sandboxtest.New(t)
	daemon.PutFile("/workspace/file", []byte("x"))
	runtime := sandboxRuntime(t, daemon, nil)
	raw := json.RawMessage(`{"sandbox":"s1","path":"/workspace/file","old_text":"x","new_text":"` + content + `"}`)

	// When: enter the handler directly to preserve the client's JSON encoding.
	result, err := runtime.callSandbox(t.Context(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "sandbox_edit_file", Arguments: raw},
	})

	// Then.
	require.NoError(t, err)
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, content, string(daemon.File("/workspace/file")))
}

func TestSandboxProcessLogsBoundsBinaryOutput(t *testing.T) {
	// Given.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{State: "terminal"})
	data := make([]byte, 32<<10)
	for index := range data {
		data[index] = byte(index % 256)
	}
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: data})
	runtime := sandboxRuntime(t, daemon, nil)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_process_logs"], map[string]any{
		"sandbox": "s1", "process_id": id,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Len(t, result.Content, 1)
	require.Nil(t, result.StructuredContent)
	text := sandboxText(result)
	require.True(t, utf8.ValidString(text))
	require.Contains(t, text, "process_id: "+id)
	require.Contains(t, text, "\ufffd")
}
