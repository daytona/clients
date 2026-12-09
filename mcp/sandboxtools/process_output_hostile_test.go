// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogPageBodyLimitKeepsOnlyWholeFrames(t *testing.T) {
	// Given
	first := `{"frames":[{"cursor":"one","channel":"stdout","timestamp":0,"data":"b25l"},`
	body := first + `{"cursor":"two","channel":"stderr","data":"` + strings.Repeat("a", 2000)
	output, err := newProcessOutput("")
	require.NoError(t, err)
	reader := LimitBody(io.NopCloser(strings.NewReader(body)), int64(len(first)+100))
	defer func() { require.NoError(t, reader.Close()) }()
	// When
	err = output.scanPage(newJSONScanner(reader))
	// Then
	require.ErrorIs(t, err, ErrBodyLimit)
	require.True(t, output.stopped)
	require.Equal(t, "one", output.cursor.Position.After)
	require.Equal(t, [2]string{"one", ""}, output.window.headText())
}

func TestLogPageOversizedMemberIsAnErrorNotTruncation(t *testing.T) {
	for _, field := range []string{"data", "cursor", "channel", "unknown"} {
		t.Run(field, func(t *testing.T) {
			// Given
			raw := `{"frames":[{"` + field + `":"` + strings.Repeat("a", 11<<20) + `"}]}`
			output, err := newProcessOutput("")
			require.NoError(t, err)
			scanner := newJSONScanner(strings.NewReader(raw))
			// When
			err = output.scanPage(scanner)
			// Then
			require.ErrorIs(t, err, errJSONValueLimit)
			require.False(t, output.stopped)
			require.LessOrEqual(t, scanner.offset, int64((96<<10)+64))
			require.LessOrEqual(t, cap(scanner.raw), 96<<10)
		})
	}
}

func TestLogPageNonScalarAndMissingFieldsAreRejected(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"frames":[],"nextCursor":null,"eof":true}`,
		`{"frames":[{"cursor":"x","channel":"stdout","data":null}],"nextCursor":"x","eof":true}`,
		`{"frames":[{"cursor":"x","channel":"stdout","data":"?"}],"nextCursor":"x","eof":true}`,
		`{"frames":[],"nextCursor":"x","eof":{}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			// Given
			output, err := newProcessOutput("")
			require.NoError(t, err)
			// When
			err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
			// Then
			require.Error(t, err)
			require.NotErrorIs(t, err, errOutputStop)
		})
	}
}

func TestLogPageAcceptsFloorAlphabet(t *testing.T) {
	// Given
	raw := `{"frames":[{"cursor":"one","channel":"stdout","timestamp":0,"data":"` +
		base64.RawURLEncoding.EncodeToString([]byte{0xfb, 0xff}) + `"}],"nextCursor":"one","eof":true,"truncatedHead":false}`
	output, err := newProcessOutput("")
	require.NoError(t, err)
	// When
	err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
	// Then
	require.NoError(t, err)
	require.Equal(t, [2]string{"��", ""}, output.window.headText())
}
