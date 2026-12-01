// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBudgetKeepsLargestPrefixWhenCursorSizesVary(t *testing.T) {
	// Given: two items fit with the second item's short cursor, but one item
	// does not fit when its very long cursor is duplicated as next_cursor.
	items := []budgetPageItem{
		{Name: "first", Cursor: strings.Repeat("x", 11000)},
		{Name: "second", Cursor: "short"},
		{Name: strings.Repeat("z", 15000), Cursor: "last"},
	}
	body, err := json.Marshal(struct {
		Items []budgetPageItem `json:"items"`
		Next  string           `json:"next_cursor"`
	}{items, "end"})
	require.NoError(t, err)
	// When.
	out := filteredFixture(t, string(body), pagedResponseSchema(true))
	// Then.
	var page struct {
		Items []budgetPageItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal(out.Body, &page))
	require.Len(t, page.Items, 2)
	require.Equal(t, "short", out.NextCursor)
	require.True(t, fitsResponse(out))
}
