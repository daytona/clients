// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputCursorRejectsForeignOrOversizedValues(t *testing.T) {
	for _, value := range []string{
		"daemon-cursor", base64.RawURLEncoding.EncodeToString([]byte(`{}`)), strings.Repeat("x", cursorLimit+1),
		base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"mode":"next","position":{"offset":-1}}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"mode":"omitted","position":{}}`)),
	} {
		t.Run(value[:min(12, len(value))], func(t *testing.T) {
			// Given / When
			_, err := decodeLogCursor(value)
			// Then
			require.Error(t, err)
		})
	}
}

func FuzzProcessOutputCursor(f *testing.F) {
	f.Add("")
	f.Add("eyJ2IjoxLCJtb2RlIjoibmV4dCIsInBvc2l0aW9uIjp7ImFmdGVyIjoiYSIsIm9mZnNldCI6MH19")
	f.Add("not-a-cursor")
	f.Fuzz(func(t *testing.T, value string) {
		// Given / When
		cursor, err := decodeLogCursor(value)
		// Then
		if err != nil {
			return
		}
		encoded, encodeErr := cursor.encode()
		require.NoError(t, encodeErr)
		roundTrip, decodeErr := decodeLogCursor(encoded)
		require.NoError(t, decodeErr)
		require.Equal(t, cursor, roundTrip)
	})
}

func TestOutputWindowKeepsWholePrefixesInsideBudget(t *testing.T) {
	// Given
	output, err := newProcessOutput("")
	require.NoError(t, err)
	data := []byte(strings.Repeat("x\n", 24000))
	// When
	require.NoError(t, output.consume(logFrame{cursor: "one", channel: logSetup, data: data}))
	output.window.alignTail()
	head, tail := output.window.headText(), renderSpans(output.window.tail)
	// Then
	require.LessOrEqual(t, output.window.headBytes, logHalf)
	require.LessOrEqual(t, output.window.tailBytes, logHalf)
	require.Equal(t, strings.Repeat("[setup] x\n", len(head[1])/10), head[1])
	require.True(t, strings.HasPrefix(tail[1], "[setup] ") || strings.HasPrefix(tail[1], "\n"))
	require.Positive(t, output.window.omitted)
}

func TestLogBase64ReadsBothAlphabetsAndPadding(t *testing.T) {
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		// Given
		expected := []byte{0xfb, 0xff, 0x00, 0xfe}
		// When
		got, err := decodeLogData(encoding.EncodeToString(expected))
		// Then
		require.NoError(t, err)
		require.Equal(t, expected, got)
	}
}
