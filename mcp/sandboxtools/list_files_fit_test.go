// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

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

func TestFitDirectoryOutput_whenEverythingFitsKeepsEveryEntry(t *testing.T) {
	// Given: a listing with nothing omitted that fits the budget exactly, whose
	// last entry is shorter than the truncation note a shorter prefix gets.
	output := directoryOutput{Path: "/app", Entries: []directoryEntry{{Path: "/app/a", Type: "dir"}, {Path: "/app/b", Type: "file"}}}
	data, err := compactJSON(output)
	require.NoError(t, err)
	output.Entries[0].Path += strings.Repeat("p", jsonBudget-utf8.RuneCount(data))
	require.True(t, withinJSONBudget(output))
	// When
	fitted := fitDirectoryOutput(output)
	// Then
	require.Len(t, fitted.Entries, 2)
	require.Zero(t, fitted.OmittedEntries)
	require.False(t, fitted.Truncated)
	require.Empty(t, fitted.Note)
}

func TestFitDirectoryOutput_whenTheScanOmittedEntriesMarksTheListing(t *testing.T) {
	// Given: a listing that fits, from a scan that kept only some entries.
	output := directoryOutput{Path: "/app", Entries: []directoryEntry{{Path: "/app/a", Type: "file"}}, OmittedEntries: 7}
	// When
	fitted := fitDirectoryOutput(output)
	// Then
	require.Len(t, fitted.Entries, 1)
	require.Equal(t, 7, fitted.OmittedEntries)
	require.True(t, fitted.Truncated)
	require.NotEmpty(t, fitted.Note)
}
