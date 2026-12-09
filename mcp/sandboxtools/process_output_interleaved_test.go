// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputTailSurvivesAnotherChannelsUnfinishedRune(t *testing.T) {
	// Given
	output, err := newProcessOutput("")
	require.NoError(t, err)
	require.NoError(t, output.consume(logFrame{cursor: "pending", channel: logStderr, data: []byte{0xe2}}))
	// When
	require.NoError(t, output.consume(logFrame{cursor: "written", channel: logStdout, data: []byte(strings.Repeat("x", 64<<10))}))
	output.window.alignTail()
	// Then
	require.Equal(t, strings.Repeat("x", logHalf), renderSpans(output.window.tail)[0])
	require.Equal(t, []byte{0xe2}, output.cursor.Held[logStderr])
}

func TestOutputCutReplayPreservesInterleavedChannelPositions(t *testing.T) {
	// Given
	first, err := newProcessOutput("")
	require.NoError(t, err)
	frames := []logFrame{
		{cursor: "head", channel: logStdout, data: []byte(strings.Repeat("a", logHalf-1))},
		{cursor: "split", channel: logStdout, data: []byte{0xe2}},
		{cursor: "error", channel: logStderr, data: []byte(strings.Repeat("b", 64<<10))},
		{cursor: "complete", channel: logStdout, data: []byte{0x82, 0xac}},
		{cursor: "tail", channel: logStdout, data: []byte(strings.Repeat("c", logHalf))},
	}
	for _, frame := range frames {
		require.NoError(t, first.consume(frame))
	}
	first.window.alignTail()
	cursor, err := first.omittedCursor()
	require.NoError(t, err)
	var recovered [2]string
	// When
	for calls := 0; cursor != ""; calls++ {
		require.Less(t, calls, 5)
		output, decodeErr := newProcessOutput(cursor)
		require.NoError(t, decodeErr)
		started := output.cursor.Position.After == ""
		for _, frame := range frames {
			if started {
				consumeErr := output.consume(frame)
				if consumeErr != nil {
					require.ErrorIs(t, consumeErr, errOutputStop)
					output.stopped = true
					break
				}
			}
			if frame.cursor == output.cursor.Position.After {
				started = true
			}
		}
		text := output.window.headText()
		recovered[0] += text[0]
		recovered[1] += text[1]
		cursor = ""
		if !output.rangeComplete {
			cursor, err = output.omittedCursor()
			require.NoError(t, err)
		}
	}
	// Then
	head, tail := first.window.headText(), renderSpans(first.window.tail)
	require.Equal(t, strings.Repeat("a", logHalf-1)+"€"+strings.Repeat("c", logHalf), head[0]+recovered[0]+tail[0])
	require.Equal(t, strings.Repeat("b", 64<<10), head[1]+recovered[1]+tail[1])
}
