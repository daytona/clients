// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type outputQuery struct {
	ProcessID string `json:"process_id"`
	Cursor    string `json:"cursor,omitempty"`
}

func readProcessOutput(t *testing.T, daemon *sandboxtest.Daemon, query outputQuery) string {
	t.Helper()
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	t.Cleanup(state.Close)
	raw, err := json.Marshal(query)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	result := sandboxtools.Run(ctx, state, sandboxtools.Env{
		SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux,
		Grant: sandboxtools.Grant{Exec: true}, Hold: sandboxtools.HoldOn,
	}, "sandbox_process_logs", raw, nil)
	// Keep cleanup after observations, as the real adapter does after transmission.
	t.Cleanup(result.Release)
	require.False(t, result.Tool.IsError, "%+v", result.Tool.Content)
	require.Nil(t, result.Tool.StructuredContent)
	characters, err := sandboxtools.ResultCharacters(result.Tool)
	require.NoError(t, err)
	require.LessOrEqual(t, characters, 40000)
	require.Len(t, result.Tool.Content, 1)
	block, ok := result.Tool.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return block.Text
}

func outputHeader(text, key string) string {
	header, _, _ := strings.Cut(text, "--- stdout [")
	for _, line := range strings.Split(header, "\n") {
		if value, found := strings.CutPrefix(line, key+": "); found {
			return value
		}
	}
	return ""
}

func outputSections(t *testing.T, text string) [2]string {
	t.Helper()
	_, rest, ok := strings.Cut(text, "--- stdout [")
	require.True(t, ok)
	token, rest, ok := strings.Cut(rest, "] ---\n")
	require.True(t, ok)
	stdout, stderr, ok := strings.Cut(rest, "--- stderr ["+token+"] ---\n")
	require.True(t, ok)
	return [2]string{strings.TrimSuffix(stdout, "\n"), strings.TrimSuffix(stderr, "\n")}
}

func TestProcessOutputKeepsEightMiBHeadAndTail(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
	for i := range 128 {
		channel := "stdout"
		if i%2 == 1 {
			channel = "stderr"
		}
		daemon.AppendLog(id, sandboxtest.LogFrame{Channel: channel, Data: []byte(strings.Repeat(string(rune('A'+i%26)), 64<<10))})
	}
	daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.Equal(t, "true", outputHeader(text, "truncated"))
	sections := outputSections(t, text)
	require.True(t, strings.HasPrefix(sections[0], strings.Repeat("A", 16<<10)))
	require.True(t, strings.HasSuffix(sections[1], strings.Repeat(string(rune('A'+127%26)), 16<<10)))
	require.NotEmpty(t, outputHeader(text, "omitted_cursor"))
	require.Equal(t, "exited", outputHeader(text, "status"))
}

func TestProcessOutputOmittedCursorReadsEveryCutByteOnce(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	var original strings.Builder
	for i := range 4 {
		part := strings.Repeat(string(rune('a'+i)), 64<<10)
		original.WriteString(part)
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(part)})
	}
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	first := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	cursor := outputHeader(first, "omitted_cursor")
	var recovered strings.Builder
	// When
	for calls := 0; cursor != ""; calls++ {
		require.Less(t, calls, 12, "omitted cursor must make progress")
		text := readProcessOutput(t, daemon, outputQuery{ProcessID: id, Cursor: cursor})
		recovered.WriteString(outputSections(t, text)[0])
		cursor = outputHeader(text, "omitted_cursor")
	}
	// Then
	require.Equal(t, original.String()[16<<10:original.Len()-(16<<10)], recovered.String())
}

func TestProcessOutputDecodesUTF8AcrossFramesAndCalls(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("before \xe2")})
	first := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	daemon.AppendLog(id, sandboxtest.LogFrame{Channel: "stderr", Data: []byte("diagnostic")})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte{0x82}})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte{0xac, 0xff, 0xfe}})
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	next := readProcessOutput(t, daemon, outputQuery{ProcessID: id, Cursor: outputHeader(first, "next_cursor")})
	// Then
	require.Equal(t, "before ", outputSections(t, first)[0])
	require.Equal(t, [2]string{"€��", "diagnostic"}, outputSections(t, next))
}

func TestProcessOutputFlushesIncompleteTerminalUTF8(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte{0xe2, 0x82}})
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.Equal(t, "��", outputSections(t, text)[0])
}

func TestProcessOutputFiveThousandFramesTakeTwoPages(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	for range 5000 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("line\n")})
	}
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.Equal(t, strings.TrimSuffix(strings.Repeat("line\n", 5000), "\n"), outputSections(t, text)[0])
	pages := 0
	for _, request := range daemon.Requests() {
		if strings.HasSuffix(request.Path, "/logs") {
			pages++
			require.Equal(t, "5000", request.Query.Get("limit"))
			require.Equal(t, "base64", request.Query.Get("encoding"))
		}
	}
	require.LessOrEqual(t, pages, 2)
}
