// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestProcessOutputCompactTailKeepsExactOpaqueCursor(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
	for i := range 40000 {
		channel, value := "stdout", "a"
		if i%2 != 0 {
			channel, value = "stderr", "b"
		}
		daemon.AppendLog(id, sandboxtest.LogFrame{Channel: channel, Data: []byte(value)})
	}
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	first := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	middle := readProcessOutput(t, daemon, outputQuery{ProcessID: id, Cursor: outputHeader(first, "omitted_cursor")})
	// Then
	shown := outputSections(t, first)
	for stream, value := range []string{"a", "b"} {
		head, rest, ok := strings.Cut(shown[stream], "\n[")
		require.True(t, ok)
		_, tail, ok := strings.Cut(rest, "]\n")
		require.True(t, ok)
		require.Equal(t, strings.Repeat(value, 8192), head)
		require.Equal(t, strings.Repeat(value, 8192), tail)
		require.Equal(t, strings.Repeat(value, 20000), head+outputSections(t, middle)[stream]+tail)
	}
	require.Empty(t, outputHeader(middle, "omitted_cursor"))
}

func TestProcessOutputResumesAtRetentionFloor(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	old := daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("old")})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("kept")})
	daemon.EvictLogsThrough(id, old)
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.Equal(t, "true", outputHeader(text, "truncated_head"))
	require.Equal(t, [2]string{"kept", ""}, outputSections(t, text))
}
