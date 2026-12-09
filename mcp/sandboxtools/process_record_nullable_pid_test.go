// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessRecord_whenInlineLogsAreNullLeavesPageUnread(t *testing.T) {
	// Given
	output, err := newProcessOutput("")
	require.NoError(t, err)
	scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + `,"logs":null,"name":"after"}`))
	// When
	record, err := scanProcessRecord(scanner, output.scanPage)
	// Then
	require.NoError(t, err)
	require.NoError(t, scanner.finish())
	require.Equal(t, "after", record.Name)
	require.False(t, output.pageReady)
	require.False(t, output.stopped)
}

func TestProcessRecord_whenPIDIsSignedInt32PreservesIt(t *testing.T) {
	for _, pid := range []int{-1 << 31, -1, 0, 1<<31 - 1} {
		t.Run(strconv.Itoa(pid), func(t *testing.T) {
			// Given
			scanner := newJSONScanner(strings.NewReader("{" + processRecordTestBase + `,"pid":` + strconv.Itoa(pid) + "}"))
			// When
			record, err := scanProcessRecord(scanner, nil)
			// Then
			require.NoError(t, err)
			require.NotNil(t, record.PID)
			require.Equal(t, pid, *record.PID)
		})
	}
}
