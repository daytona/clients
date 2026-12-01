// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogFrame_whenMemberIsDuplicatedRejectsBeforeConsuming(t *testing.T) {
	for _, member := range []string{`"cursor":"other"`, `"channel":"stderr"`, `"data":"eQ=="`} {
		t.Run(member, func(t *testing.T) {
			// Given
			output, err := newProcessOutput("")
			require.NoError(t, err)
			raw := `{"frames":[{"cursor":"one","channel":"stdout","data":"eA==",` + member +
				`}],"nextCursor":"other","eof":true}`
			// When
			err = output.scanPage(newJSONScanner(strings.NewReader(raw)))
			// Then
			require.ErrorIs(t, err, errJSONSyntax)
			require.Empty(t, output.window.headText())
			require.Empty(t, output.cursor.Position.After)
		})
	}
}
