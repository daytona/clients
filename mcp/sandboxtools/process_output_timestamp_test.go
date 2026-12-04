// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogFrame_whenTimestampMalformedRejectsBeforeConsuming(t *testing.T) {
	for _, member := range []string{
		``, `,"timestamp":null`, `,"timestamp":"1"`, `,"timestamp":true`,
		`,"timestamp":1.5`, `,"timestamp":9223372036854775808`, `,"timestamp":1,"timestamp":2`,
	} {
		t.Run(member, func(t *testing.T) {
			// Given
			output, err := newProcessOutput("")
			require.NoError(t, err)
			raw := `{"frames":[{"cursor":"one","channel":"stdout","data":"eA=="` + member +
				`}],"nextCursor":"one","eof":true,"truncatedHead":false}`
			// When
			err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
			// Then
			require.Error(t, err)
			require.Empty(t, output.window.headText())
			require.Empty(t, output.cursor.Position.After)
		})
	}
}
