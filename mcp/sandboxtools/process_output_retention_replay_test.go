// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestProcessOutput_whenOmittedRangeExpiresDoesNotReadNewerOutput(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	through := daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("a", 64<<10))})
	first := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	daemon.EvictLogsThrough(id, through)
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("newer output")})
	raw, err := json.Marshal(outputQuery{ProcessID: id, Cursor: outputHeader(first, "omitted_cursor")})
	require.NoError(t, err)
	state := sandboxtools.NewState(sandboxtools.StateConfig{})
	defer state.Close()
	// When
	result := sandboxtools.Run(t.Context(), state, sandboxtools.Env{
		SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux,
		Grant: sandboxtools.Grant{Exec: true}, Hold: sandboxtools.HoldOn,
	}, "sandbox_process_logs", raw, nil)
	defer result.Release()
	// Then
	require.True(t, result.Tool.IsError)
	code, _, found := strings.Cut(fileResultText(t, result), ": ")
	require.True(t, found)
	require.Equal(t, "CURSOR_EXPIRED", code)
}

func TestProcessOutput_whenCompactReplayReadsLargeOutputKeepsTail(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("h", 16<<10))})
	for i := range 300 {
		channel := "stdout"
		if i%2 != 0 {
			channel = "stderr"
		}
		daemon.AppendLog(id, sandboxtest.LogFrame{Channel: channel, Data: []byte("x")})
	}
	for range 80 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("t", 64<<10))})
	}
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.True(t, strings.HasSuffix(outputSections(t, text)[0], strings.Repeat("t", 16<<10)))
	require.NotEmpty(t, outputHeader(text, "omitted_cursor"))
}

func TestProcessOutput_whenReplayPageHasOnlyEmptyFramesKeepsTail(t *testing.T) {
	// Given: the replay meets a page of frames without output, whose cursors
	// still advance, before it reaches the tail.
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("h", 16<<10))})
	for i := range 300 {
		channel := "stdout"
		if i%2 != 0 {
			channel = "stderr"
		}
		daemon.AppendLog(id, sandboxtest.LogFrame{Channel: channel, Data: []byte("x")})
	}
	for range 10000 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte{}})
	}
	for range 80 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("t", 64<<10))})
	}
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.True(t, strings.HasSuffix(outputSections(t, text)[0], strings.Repeat("t", 16<<10)))
}

func TestProcessOutput_whenCompactionStartsNearReadLimitKeepsTail(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	for range 127 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("h", 64<<10))})
	}
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(strings.Repeat("t", (64<<10)-300))})
	for i := range 300 {
		channel := "stdout"
		if i%2 != 0 {
			channel = "stderr"
		}
		daemon.AppendLog(id, sandboxtest.LogFrame{Channel: channel, Data: []byte("x")})
	}
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	sections := outputSections(t, text)
	require.Contains(t, sections[0], strings.Repeat("t", 8<<10), "the retained tail must not be discarded")
}
