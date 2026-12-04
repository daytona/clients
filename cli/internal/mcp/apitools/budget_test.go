// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/stretchr/testify/require"
)

func pagedResponseSchema(cursor bool) *apiindex.Schema {
	item := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}}
	if cursor {
		item.Properties["cursor"] = &apiindex.Schema{Type: "string"}
	}
	return &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"items": {Type: "array", Items: item}, "next_cursor": {Type: "string"},
	}}
}

type budgetPageItem struct {
	Name   string `json:"name"`
	Cursor string `json:"cursor,omitempty"`
}

func pageFixture(t *testing.T, next string, cursor bool) string {
	t.Helper()
	items := make([]budgetPageItem, 12)
	for i := range items {
		items[i].Name = strings.Repeat("界<&", 600)
		if cursor {
			items[i].Cursor = strconv.Itoa(i + 1)
		}
	}
	raw, err := json.Marshal(struct {
		Items []budgetPageItem `json:"items"`
		Next  string           `json:"next_cursor"`
	}{items, next})
	require.NoError(t, err)
	return string(raw)
}

func TestBudgetResumesAtFirstOmittedItemOnMiddleAndLastPages(t *testing.T) {
	for _, next := range []string{"page-end", ""} {
		t.Run("next="+next, func(t *testing.T) {
			// Given
			raw := pageFixture(t, next, true)
			// When
			out := filteredFixture(t, raw, pagedResponseSchema(true))
			// Then
			var body struct {
				Items []budgetPageItem `json:"items"`
				Next  string           `json:"next_cursor"`
			}
			require.NoError(t, json.Unmarshal(out.Body, &body))
			kept := len(body.Items)
			require.Greater(t, kept, 0)
			require.Less(t, kept, 12)
			require.Equal(t, 12-kept, out.OmittedItems)
			require.Equal(t, strconv.Itoa(kept), out.NextCursor)
			require.Equal(t, out.NextCursor, body.Next)
			resumeAt, err := strconv.Atoi(out.NextCursor)
			require.NoError(t, err)
			original := make([]int, 12)
			for i := range original {
				original[i] = i + 1
			}
			require.Equal(t, kept+1, original[resumeAt:][0])
			require.True(t, out.Truncated)
			require.True(t, fitsResponse(out))
		})
	}
}

func TestBudgetRemovesUnsafePageCursorWithoutItemCursors(t *testing.T) {
	// Given
	raw := pageFixture(t, "past-entire-page", false)
	// When
	out := filteredFixture(t, raw, pagedResponseSchema(false))
	// Then
	var body struct {
		Items []budgetPageItem           `json:"items"`
		Extra map[string]json.RawMessage `json:"-"`
	}
	require.NoError(t, json.Unmarshal(out.Body, &body))
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out.Body, &fields))
	require.NotContains(t, fields, "next_cursor")
	require.Empty(t, out.NextCursor)
	require.Equal(t, 12-len(body.Items), out.OmittedItems)
	require.NotEmpty(t, out.Notes)
}

func TestBudgetCountsAllMetadataAndEscaping(t *testing.T) {
	// Given
	out := Response{Status: 200, BodyText: strings.Repeat("😀界<&\n", 10000), ETag: strings.Repeat("<", 50),
		TraceID: "trace", Notes: []string{strings.Repeat("note", 120)}, OmittedProperties: 4}
	// When
	got, err := fitResponse(out)
	// Then
	require.NoError(t, err)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.LessOrEqual(t, utf8.RuneCount(raw), responseCharacterLimit)
	require.Greater(t, utf8.RuneCount(raw), responseCharacterLimit-20)
	require.Equal(t, out.ETag, got.ETag)
	require.Equal(t, out.Notes, got.Notes)
	require.Equal(t, out.TraceID, got.TraceID)
}

func TestBudgetCountsUnicodeCodepointsRatherThanBytes(t *testing.T) {
	// Given
	out := Response{Status: 200, BodyText: strings.Repeat("😀", 18000)}
	// When
	got, err := fitResponse(out)
	// Then
	require.NoError(t, err)
	require.Equal(t, out.BodyText, got.BodyText)
	require.False(t, got.Truncated)
}

func TestBudgetFallbackUsesOnlyFilteredJSON(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"safe": {Type: "string"}, "neutral": {Type: "string", Redact: true},
	}}
	raw := fmt.Sprintf(`{"safe":%q,"neutral":"hidden","extra":"hidden"}`, strings.Repeat("界<&", 15000))
	// When
	out := filteredFixture(t, raw, schema)
	// Then
	require.Empty(t, out.Body)
	require.NotEmpty(t, out.BodyText)
	require.NotContains(t, out.BodyText, "hidden")
	require.True(t, out.Truncated)
	require.Equal(t, 1, out.OmittedProperties)
	require.True(t, fitsResponse(out))
}

func TestBudgetRefitsAfterLifecycleNotes(t *testing.T) {
	// Given
	out := filteredFixture(t, pageFixture(t, "", true), pagedResponseSchema(true))
	originalOmitted := out.OmittedItems
	out.Notes = append(out.Notes, strings.Repeat("x", 9000))
	// When
	got, err := fitResponse(out)
	// Then
	require.NoError(t, err)
	require.Greater(t, got.OmittedItems, originalOmitted)
	require.NotEmpty(t, got.NextCursor)
	require.True(t, fitsResponse(got))
}

func TestBudgetRejectsMetadataThatCannotFit(t *testing.T) {
	// Given
	out := Response{Status: 200, Notes: []string{strings.Repeat("x", 21000)}}
	// When
	_, err := fitResponse(out)
	// Then
	var refusal *ResponseError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, "RESPONSE_TOO_LARGE", refusal.Code)
}

func TestBudgetOmitsOneOversizedArrayItem(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "array", Items: &apiindex.Schema{Type: "string"}}
	raw := fmt.Sprintf(`[%q]`, strings.Repeat("x", 30000))
	// When
	out := filteredFixture(t, raw, schema)
	// Then
	require.JSONEq(t, `[]`, string(out.Body))
	require.Equal(t, 1, out.OmittedItems)
	require.True(t, out.Truncated)
	require.NotEmpty(t, out.Notes)
	for _, note := range out.Notes {
		require.NotContains(t, note, "limit set to 0")
	}
}

func TestBudgetTrimsLargestArrayBySerializedCharacterSize(t *testing.T) {
	// Given
	raw, err := json.Marshal(struct {
		Unicode []string `json:"unicode"`
		HTML    []string `json:"html"`
	}{[]string{strings.Repeat("界", 9000)}, []string{strings.Repeat("<", 4000)}})
	require.NoError(t, err)
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"unicode": {Type: "array", Items: &apiindex.Schema{Type: "string"}},
		"html":    {Type: "array", Items: &apiindex.Schema{Type: "string"}},
	}}
	// When
	out := filteredFixture(t, string(raw), schema)
	// Then
	var body struct {
		Unicode []string `json:"unicode"`
		HTML    []string `json:"html"`
	}
	require.NoError(t, json.Unmarshal(out.Body, &body))
	require.Len(t, body.Unicode, 1)
	require.Empty(t, body.HTML)
	require.Equal(t, 1, out.OmittedItems)
	require.True(t, fitsResponse(out))
}

func TestBudgetDoesNotUseOpenOrRedactedItemCursor(t *testing.T) {
	for _, mode := range []string{"open", "redacted"} {
		t.Run(mode, func(t *testing.T) {
			// Given
			schema := pagedResponseSchema(true)
			item := schema.Properties["items"].Items
			if mode == "open" {
				delete(item.Properties, "cursor")
				item.Open = true
			} else {
				item.Properties["cursor"].Redact = true
			}
			// When
			out := filteredFixture(t, pageFixture(t, "end", true), schema)
			// Then
			require.Empty(t, out.NextCursor)
			require.Positive(t, out.OmittedItems)
			require.NotEmpty(t, out.Notes)
		})
	}
}
