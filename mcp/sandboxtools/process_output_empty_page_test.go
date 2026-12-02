// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogPage_whenEmptyPreservesExistingCursor(t *testing.T) {
	for _, tc := range []struct {
		name, after, next string
		accepted          bool
	}{
		{"initial floor", "", "floor", true},
		{"same position", "last", "last", true},
		{"forward jump", "last", "unrelated", false},
		{"cleared position", "last", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			output, err := newProcessOutput("")
			require.NoError(t, err)
			output.cursor.Position.After = tc.after
			raw := `{"frames":[],"nextCursor":"` + tc.next + `","eof":false,"truncatedHead":false}`
			// When
			err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
			// Then
			if tc.accepted {
				require.NoError(t, err)
				require.Equal(t, tc.next, output.cursor.Position.After)
			} else {
				var local *localError
				require.ErrorAs(t, err, &local)
				require.Equal(t, "INVALID_RESPONSE", local.code)
				require.Equal(t, tc.after, output.cursor.Position.After)
			}
		})
	}
}

func TestLogPage_whenTruncatedHeadMissingRejectsPage(t *testing.T) {
	// Given
	output, err := newProcessOutput("")
	require.NoError(t, err)
	raw := `{"frames":[],"nextCursor":"","eof":true}`
	// When
	err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
	// Then
	var local *localError
	require.ErrorAs(t, err, &local)
	require.Equal(t, "INVALID_RESPONSE", local.code)
}
