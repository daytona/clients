// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/stretchr/testify/require"
)

// allocated reports the bytes run allocates. Tests in this package do not run
// in parallel, so nothing else allocates meanwhile.
func allocated(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestBudgetWorkStaysNearTheResponseSizeWhenTextOutsideAPageIsLarge(t *testing.T) {
	// Given: 4 MiB of text beside a page of thousands of small items. Encoding
	// the text once per candidate prefix made one call take hours.
	schema := pagedResponseSchema(true)
	schema.Properties["description"] = &apiindex.Schema{Type: "string"}
	items := make([]budgetPageItem, 20000)
	for i := range items {
		items[i] = budgetPageItem{Name: "item", Cursor: fmt.Sprint(i)}
	}
	body, err := json.Marshal(struct {
		Description string           `json:"description"`
		Items       []budgetPageItem `json:"items"`
		Next        string           `json:"next_cursor"`
	}{strings.Repeat("x", 4<<20), items, "end"})
	require.NoError(t, err)
	// When
	var out Response
	used := allocated(func() { out = filteredFixture(t, string(body), schema) })
	// Then: it fits as truncated text, and the work is a small multiple of
	// the response's size, not one encoding of it per item.
	require.True(t, fitsResponse(out))
	require.True(t, out.Truncated)
	require.True(t, strings.HasPrefix(out.BodyText, `{"description":"xxx`), out.BodyText[:40])
	require.Less(t, used, uint64(256<<20))
}

func TestBudgetWorkStaysNearTheResponseSizeWhenManyArraysMustBeEmptied(t *testing.T) {
	// Given: 4 MiB of text beside thousands of small arrays, each of which
	// must be emptied before the text fallback.
	members := []string{`"big":"` + strings.Repeat("x", 4<<20) + `"`}
	for i := range 20000 {
		members = append(members, fmt.Sprintf(`"a%05d":[0]`, i))
	}
	out := Response{Status: 200, Body: json.RawMessage("{" + strings.Join(members, ",") + "}")}
	// When
	var got Response
	var fitErr error
	used := allocated(func() { got, fitErr = fitResponse(out) })
	// Then: it fits as truncated text with one note for the emptied arrays,
	// and the work is a small multiple of the response's size.
	require.NoError(t, fitErr)
	require.True(t, fitsResponse(got))
	require.Equal(t, 20000, got.OmittedItems)
	require.Equal(t, []string{"A response item exceeded the output budget; use narrower filters."}, got.Notes)
	require.Less(t, used, uint64(256<<20))
}

func TestBudgetWorkStaysNearTheResponseSizeWhenMetadataIsLarge(t *testing.T) {
	// Given: a 15,000-character ETag beside thousands of small arrays and
	// 4 MiB of text; measuring the metadata once per array allocated it once
	// per array.
	members := []string{`"big":"` + strings.Repeat("x", 4<<20) + `"`}
	for i := range 20000 {
		members = append(members, fmt.Sprintf(`"a%05d":[0]`, i))
	}
	out := Response{Status: 200, ETag: strings.Repeat("e", 15000), Body: json.RawMessage("{" + strings.Join(members, ",") + "}")}
	// When
	var got Response
	var fitErr error
	used := allocated(func() { got, fitErr = fitResponse(out) })
	// Then
	require.NoError(t, fitErr)
	require.True(t, fitsResponse(got))
	require.Equal(t, 20000, got.OmittedItems)
	require.Less(t, used, uint64(128<<20))
}

func TestBudgetCountsOnlyThePagesItemsWhenNextCursorIsNotAString(t *testing.T) {
	// Given: two items each over the budget alone, text that keeps even an
	// empty page over it, and a next_cursor the API returned as an array,
	// against its contract.
	body, err := json.Marshal(map[string]any{
		"description": strings.Repeat("d", 30000),
		"items":       []budgetPageItem{{Name: strings.Repeat("x", 25000), Cursor: "1"}, {Name: strings.Repeat("y", 25000), Cursor: "2"}},
		"next_cursor": []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
	})
	require.NoError(t, err)
	out := Response{Status: 200, Body: body, schema: pagedResponseSchema(true)}
	// When
	got, err := fitResponse(out)
	// Then: only the page's items are omitted, and next_cursor is gone.
	require.NoError(t, err)
	require.True(t, fitsResponse(got))
	require.Equal(t, 2, got.OmittedItems)
	require.Empty(t, got.NextCursor)
	require.Equal(t, []string{"A response item exceeded the output budget; use narrower filters."}, got.Notes)
	require.NotContains(t, string(got.Body)+got.BodyText, "next_cursor")
}

func TestBudgetKeepsThePageCursorWhenItTrimsANestedArray(t *testing.T) {
	// Given: a page whose largest array is nested, in a top-level object, and
	// whose items carry cursors of their own.
	child := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"name": {Type: "string"}, "cursor": {Type: "string"},
	}}
	item := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"name": {Type: "string"}, "cursor": {Type: "string"},
	}}
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"items":       {Type: "array", Items: item},
		"related":     {Type: "object", Properties: map[string]*apiindex.Schema{"children": {Type: "array", Items: child}}},
		"next_cursor": {Type: "string"},
	}}
	children := make([]map[string]string, 40)
	for i := range children {
		children[i] = map[string]string{"name": strings.Repeat("c", 1000), "cursor": fmt.Sprintf("child-%d", i)}
	}
	body, err := json.Marshal(map[string]any{
		"items":       []map[string]string{{"name": "p", "cursor": "page-1"}},
		"related":     map[string]any{"children": children},
		"next_cursor": "page-end",
	})
	require.NoError(t, err)
	// When
	out := filteredFixture(t, string(body), schema)
	// Then: the nested array is cut, and the page still continues from the
	// API's own cursor, never a child's, with no limit advice for the page.
	var page struct {
		Items   []budgetPageItem `json:"items"`
		Related struct {
			Children []budgetPageItem `json:"children"`
		} `json:"related"`
		NextCursor string `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal(out.Body, &page))
	require.True(t, fitsResponse(out))
	require.Len(t, page.Items, 1)
	require.NotEmpty(t, page.Related.Children)
	require.Less(t, len(page.Related.Children), 40)
	require.Equal(t, "page-end", out.NextCursor)
	require.Equal(t, "page-end", page.NextCursor)
	require.Equal(t, []string{"A response item exceeded the output budget; use narrower filters."}, out.Notes)
}

func TestBudgetGivesNoLimitAdviceForAResponseWithoutPages(t *testing.T) {
	// Given: a response whose schema declares no next_cursor, like a catalog,
	// with a top-level array too large to keep whole.
	item := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}}
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"regions": {Type: "array", Items: item},
	}}
	regions := make([]map[string]string, 40)
	for i := range regions {
		regions[i] = map[string]string{"name": strings.Repeat("r", 1000)}
	}
	body, err := json.Marshal(map[string]any{"regions": regions})
	require.NoError(t, err)
	// When
	out := filteredFixture(t, string(body), schema)
	// Then: the array is cut with the generic note; the operation takes no
	// limit or cursor, so none is advised.
	require.True(t, fitsResponse(out))
	require.Positive(t, out.OmittedItems)
	require.Empty(t, out.NextCursor)
	require.Equal(t, []string{"A response item exceeded the output budget; use narrower filters."}, out.Notes)
}

func TestBudgetWorkStaysNearTheResponseSizeWhenANestedArrayKeepsALargeCursor(t *testing.T) {
	// Given: a 4 MiB next_cursor, kept while the largest array, a nested one
	// of thousands of small items, is trimmed: a bound that left the cursor out
	// let up to 256 candidates each encode it.
	child := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}}
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"items":       {Type: "array", Items: child},
		"related":     {Type: "object", Properties: map[string]*apiindex.Schema{"children": {Type: "array", Items: child}}},
		"next_cursor": {Type: "string"},
	}}
	children := make([]map[string]string, 20000)
	for i := range children {
		children[i] = map[string]string{"name": "c"}
	}
	body, err := json.Marshal(map[string]any{
		"items":       []map[string]string{{"name": "p"}},
		"related":     map[string]any{"children": children},
		"next_cursor": strings.Repeat("n", 4<<20),
	})
	require.NoError(t, err)
	// When
	var out Response
	used := allocated(func() { out = filteredFixture(t, string(body), schema) })
	// Then: it fits, and the work stays a small multiple of the response.
	require.True(t, fitsResponse(out))
	require.Less(t, used, uint64(256<<20))
}
