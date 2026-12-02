// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFitDirectoryOutput_whenLongPathsKeepsLongestFittingPrefix(t *testing.T) {
	for _, length := range []int{40, 700, 7000} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			// Given: a full page of entries with long paths.
			entries := make([]directoryEntry, 500)
			for i := range entries {
				entries[i] = directoryEntry{Path: "/app/" + strconv.Itoa(i) + strings.Repeat("p", length), Type: "file"}
			}
			output := directoryOutput{Path: "/app", Entries: entries, OmittedEntries: 3}
			// When
			fitted := fitDirectoryOutput(output)
			// Then: it fits, one more entry would not, and every entry is counted.
			require.True(t, withinJSONBudget(fitted))
			kept := len(fitted.Entries)
			require.Equal(t, 503-kept, fitted.OmittedEntries)
			require.Equal(t, entries[:kept], fitted.Entries)
			require.True(t, fitted.Truncated)
			if kept < len(entries) {
				bigger := fitted
				bigger.Entries, bigger.OmittedEntries = entries[:kept+1], fitted.OmittedEntries-1
				require.False(t, withinJSONBudget(bigger))
			}
		})
	}
}
