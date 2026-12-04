// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestProcessOutputUTF8CrossingCutsIsRecoveredWhole(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	original := strings.Repeat("€", 30000)
	for start := 0; start < len(original); start += 64 << 10 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(original[start:min(start+(64<<10), len(original))])})
	}
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	first := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	stdout := outputSections(t, first)[0]
	head, markerAndTail, ok := strings.Cut(stdout, "\n[")
	require.True(t, ok)
	_, tail, ok := strings.Cut(markerAndTail, "]\n")
	require.True(t, ok)
	var middle strings.Builder
	cursor := outputHeader(first, "omitted_cursor")
	// When
	for calls := 0; cursor != ""; calls++ {
		require.Less(t, calls, 5)
		page := readProcessOutput(t, daemon, outputQuery{ProcessID: id, Cursor: cursor})
		middle.WriteString(outputSections(t, page)[0])
		cursor = outputHeader(page, "omitted_cursor")
	}
	// Then
	require.Equal(t, original, head+middle.String()+tail)
	require.NotContains(t, middle.String(), "\ufffd")
}

func TestProcessOutputChannelsHaveIndependentUTF8Decoders(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	for _, frame := range []sandboxtest.LogFrame{
		{Channel: "stdout", Data: []byte{0xe2}},
		{Channel: "stderr", Data: []byte{0xf0, 0x9f}},
		{Channel: "pty", Data: []byte("terminal")},
		{Channel: "stdout", Data: []byte{0x82, 0xac}},
		{Channel: "stderr", Data: []byte{0x98, 0x80}},
		{Channel: "execute_result", Data: []byte("result")},
		{Channel: "setup", Data: []byte("first\nsecond")},
		{Channel: "error", Data: []byte("bad")},
		{Channel: "display", Data: []byte("rich")},
	} {
		daemon.AppendLog(id, frame)
	}
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.Equal(t, [2]string{
		"terminal€result", "😀[setup] first\n[setup] second[error] bad[display] rich",
	}, outputSections(t, text))
}

func TestProcessOutputCharacterCrossingPageBoundaryIsNotReplaced(t *testing.T) {
	// Given
	daemon := sandboxtest.New(t)
	id := daemon.PutProcess(sandboxtest.Process{})
	for range 4999 {
		daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("a")})
	}
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte{0xe2}})
	daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte{0x82, 0xac}})
	daemon.FinishProcess(id, sandboxtest.ExitResult{})
	// When
	text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
	// Then
	require.Equal(t, strings.Repeat("a", 4999)+"€", outputSections(t, text)[0])
}
