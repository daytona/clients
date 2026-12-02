// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputCursorMetadataIsBoundedForTinyHostileFrames(t *testing.T) {
	// Given
	output, err := newProcessOutput("")
	require.NoError(t, err)
	// When
	for i := range 40000 {
		channel := logStdout
		if i%2 != 0 {
			channel = logStderr
		}
		require.NoError(t, output.consume(logFrame{
			cursor: strings.Repeat("c", 950) + strconv.Itoa(i), channel: channel, data: []byte("x"),
		}))
	}
	// Then
	require.NotNil(t, output.window.checkpoint)
	require.LessOrEqual(t, output.window.metadata, 64<<10)
	require.LessOrEqual(t, len(output.window.tail), logHalf)
	for _, span := range output.window.tail {
		require.Nil(t, span.before, "compact spans must not retain opaque cursor strings")
	}
	require.Equal(t, [2]string{strings.Repeat("x", logHalf/2), strings.Repeat("x", logHalf/2)}, output.window.headText())
	require.Equal(t, [2]string{strings.Repeat("x", logHalf/2), strings.Repeat("x", logHalf/2)}, renderSpans(output.window.tail))
}

func TestLogPageCursorValidationIgnoresMemberOrder(t *testing.T) {
	for _, raw := range []string{
		`{"nextCursor":"wrong","eof":true,"truncatedHead":false,"frames":[{"cursor":"one","channel":"stdout","timestamp":0,"data":"eA=="}]}`,
		`{"frames":[{"cursor":"one","channel":"stdout","timestamp":0,"data":"eA=="}],"eof":true,"truncatedHead":false,"nextCursor":"wrong"}`,
		`{"frames":[],"eof":true,"eof":false,"nextCursor":"","truncatedHead":false}`,
		`{"frames":[],"eof":true,"nextCursor":"","nextCursor":"","truncatedHead":false}`,
	} {
		t.Run(raw, func(t *testing.T) {
			// Given
			output, err := newProcessOutput("")
			require.NoError(t, err)
			// When
			err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
			// Then
			require.Error(t, err)
		})
	}
}
