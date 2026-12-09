// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestReplacementFits_whenExpansionWouldExceedLimit(t *testing.T) {
	// Given
	cases := []struct {
		name        string
		replacement textReplacement
		size, count int
		want        bool
	}{
		{"equal size", textReplacement{"x", "y"}, textLimit, textLimit, true},
		{"shrink", textReplacement{"xx", ""}, textLimit, textLimit / 2, true},
		{"exact bound", textReplacement{"x", "xy"}, textLimit - 1, 1, true},
		{"one byte over", textReplacement{"x", "xy"}, textLimit, 1, false},
		{"gigabyte expansion", textReplacement{"x", strings.Repeat("y", 1024)}, textLimit, textLimit, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// When
			fits := tc.replacement.fits(tc.size, tc.count)
			// Then
			require.Equal(t, tc.want, fits)
		})
	}
}

func TestExcerpts_whenReplacementChangesLineCount(t *testing.T) {
	// Given
	original := []byte("a\nb\nc\nd\ne\nold\nf\ng\nh\ni\nj\n")
	edited := []byte("a\nb\nc\nd\ne\nnew\nextra\nf\ng\nh\ni\nj\n")
	// When
	excerpts := editedExcerpts(original, edited, textReplacement{"old", "new\nextra"})
	// Then
	require.Equal(t, []editExcerpt{{StartLine: 3, Text: "c\nd\ne\nnew\nextra\nf\ng\nh\n"}}, excerpts)
}

func TestExcerpts_whenUnicodeLineExceedsBudget(t *testing.T) {
	// Given
	edited := []byte(strings.Repeat("界😀", 5000))
	// When
	excerpt := excerptAt(edited, 0, 3)
	// Then
	require.Equal(t, 2000, utf8.RuneCountInString(excerpt.Text))
	require.True(t, utf8.ValidString(excerpt.Text))
}

func TestExcerpts_whenContextBeforeEditExceedsBudget(t *testing.T) {
	for _, prefix := range []string{strings.Repeat("x", 10000) + "\n", strings.Repeat("界", 10000)} {
		t.Run(prefix[:3], func(t *testing.T) {
			// Given
			edited := []byte(prefix + "CHANGED\nend")
			// When
			excerpt := excerptAt(edited, len(prefix), len("CHANGED"))
			// Then
			require.Contains(t, excerpt.Text, "CHANGED")
			require.True(t, utf8.ValidString(excerpt.Text))
			require.LessOrEqual(t, utf8.RuneCountInString(excerpt.Text), 2000)
		})
	}
}

func TestExcerpts_whenReplacementEndsWithNewlineIncludesThreeFollowingLines(t *testing.T) {
	// Given
	original := []byte("before\nold\none\ntwo\nthree\nfour\n")
	edited := []byte("before\nnew\none\ntwo\nthree\nfour\n")
	// When
	excerpts := editedExcerpts(original, edited, textReplacement{"old\n", "new\n"})
	// Then
	require.Equal(t, []editExcerpt{{StartLine: 1, Text: "before\nnew\none\ntwo\nthree\n"}}, excerpts)
}
