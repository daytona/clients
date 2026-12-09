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

func TestBudgetKeepsLargestPrefixOfManySmallItems(t *testing.T) {
	// Given: a page of thousands of small items, far over the budget.
	items := make([]budgetPageItem, 12000)
	for i := range items {
		items[i] = budgetPageItem{Name: "item", Cursor: "c" + strings.Repeat("0", i%7)}
	}
	body, err := json.Marshal(struct {
		Items []budgetPageItem `json:"items"`
		Next  string           `json:"next_cursor"`
	}{items, "end"})
	require.NoError(t, err)
	// When.
	out := filteredFixture(t, string(body), pagedResponseSchema(true))
	// Then: it fits, and keeping one more item would not.
	var page struct {
		Items []budgetPageItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal(out.Body, &page))
	require.True(t, fitsResponse(out))
	kept := len(page.Items)
	require.Equal(t, items[:kept], page.Items)
	require.Equal(t, 12000-kept, out.OmittedItems)
	bigger, err := json.Marshal(struct {
		Items []budgetPageItem `json:"items"`
		Next  string           `json:"next_cursor"`
	}{items[:kept+1], items[kept].Cursor})
	require.NoError(t, err)
	larger := out
	larger.Body, larger.NextCursor, larger.OmittedItems = bigger, items[kept].Cursor, out.OmittedItems-1
	require.False(t, fitsResponse(larger))
}
