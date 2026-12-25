// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDeprecatedOperationCarriesItsReviewedReplacement(t *testing.T) {
	// Given / When
	index, report := fixtureIndex(t)
	// Then
	old := operation(t, index, "list_old")
	require.True(t, old.Deprecated)
	require.Equal(t, "search_new", old.Replacement)
	current := operation(t, index, "search_new")
	require.False(t, current.Deprecated)
	require.Empty(t, current.Replacement)
	require.NotContains(t, report, "operation list_old:")
}

func TestDeprecatedOperationWithoutAReviewIsKeptAndReported(t *testing.T) {
	// Given / When
	index, report := fixtureIndex(t)
	// Then: the read still works where it is served, so it stays listed.
	retired := operation(t, index, "get_retired")
	require.True(t, retired.Deprecated)
	require.Empty(t, retired.Replacement)
	require.Contains(t, report, "operation get_retired: deprecated without a replacement or an exclusion\n")
}

func TestReplacementMustServeTheDeprecatedOperationsCallers(t *testing.T) {
	both := []string{"api_key", "platform_token"}
	for _, tc := range []struct {
		name        string
		replacement Operation
	}{
		{"not indexed", Operation{ID: "other", Class: "read", Security: both}},
		{"also deprecated", Operation{ID: "current", Class: "read", Security: both, Deprecated: true}},
		{"another class", Operation{ID: "current", Class: "write", Security: both}},
		{"fewer credentials", Operation{ID: "current", Class: "read", Security: []string{"api_key"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			operations := []Operation{tc.replacement, {ID: "old", Class: "read", Security: both, Deprecated: true}}
			g := generator{review: classification{Replacements: map[string]string{"old": "current"}}, unreviewed: map[string]bool{}}
			// When
			g.reviewDeprecations(operations)
			// Then: a caller is never pointed at an operation it cannot use instead.
			require.Empty(t, operations[1].Replacement)
			require.Contains(t, g.unreviewed, "operation old: replacement current is not a current read for the same credentials")
		})
	}
}

func TestReplacementMayAcceptMoreCredentials(t *testing.T) {
	// Given
	operations := []Operation{
		{ID: "current", Class: "read", Security: []string{"api_key", "platform_token"}},
		{ID: "old", Class: "read", Security: []string{"api_key"}, Deprecated: true},
	}
	g := generator{review: classification{Replacements: map[string]string{"old": "current"}}, unreviewed: map[string]bool{}}
	// When
	g.reviewDeprecations(operations)
	// Then
	require.Equal(t, "current", operations[1].Replacement)
	require.Empty(t, g.unreviewed)
}

func TestReplacementOfACurrentOperationIsIgnored(t *testing.T) {
	// Given: a review entry for an operation the contract does not deprecate.
	operations := []Operation{
		{ID: "current", Class: "read", Security: []string{"api_key"}},
		{ID: "other", Class: "read", Security: []string{"api_key"}},
	}
	g := generator{review: classification{Replacements: map[string]string{"other": "current"}}, unreviewed: map[string]bool{}}
	// When
	g.reviewDeprecations(operations)
	// Then
	require.Empty(t, operations[1].Replacement)
	require.Empty(t, g.unreviewed)
}
