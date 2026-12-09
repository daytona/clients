// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeTrimmedSearchResumesAtFirstOmittedImage(t *testing.T) {
	for _, lastPage := range []bool{false, true} {
		t.Run(strconv.FormatBool(lastPage), func(t *testing.T) {
			// Given: a contract-valid search page larger than the model budget.
			var items []json.RawMessage
			for i := range 12 {
				raw := fmt.Sprintf(`{"id":"img_%d","name":%q,"anonymous":false,"class":"linux",`+
					`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z",`+
					`"origin":"registry","region_id":"earth","retention":"permanent","status":"ready",`+
					`"format_version":2,"format_outdated":false,"region_ids":["earth"],`+
					`"platform":false,"default":false,"deprecated":false,"cursor":"%d"}`,
					i+1, strings.Repeat("界", 6000), i+1)
				items = append(items, json.RawMessage(raw))
			}
			upstream := newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
				start := 0
				if cursor := r.URL.Query().Get("cursor"); cursor != "" {
					var err error
					start, err = strconv.Atoi(cursor)
					if err != nil || start > len(items) || start < 0 {
						t.Errorf("unexpected cursor %q", cursor)
						return runtimeReply{status: 400, body: `{"code":"BAD_REQUEST","message":"invalid cursor","source":"API"}`}
					}
				}
				page := struct {
					Images        []json.RawMessage `json:"images"`
					Total         int               `json:"total"`
					TotalRelation string            `json:"total_relation"`
					NextCursor    string            `json:"next_cursor,omitempty"`
				}{Images: items[start:], Total: len(items), TotalRelation: "eq"}
				if !lastPage {
					page.NextCursor = strconv.Itoa(len(items))
				}
				raw, err := json.Marshal(page)
				if err != nil {
					t.Error(err)
				}
				return runtimeReply{status: 200, body: string(raw)}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key"})
			first := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": "search_images"}})
			require.False(t, first.IsError)
			page := runtimeDecode[Response](t, first.StructuredContent)
			require.Positive(t, page.OmittedItems)
			require.NotEmpty(t, page.NextCursor)
			kept := len(items) - page.OmittedItems
			require.Greater(t, kept, 0)
			// When: continue using the tool's cursor, not the API page's end.
			second := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
				Arguments: map[string]any{"operation": "search_images",
					"query_params": map[string]string{"cursor": page.NextCursor}}})
			// Then: even on the API's last page, no trimmed image is skipped.
			require.False(t, second.IsError)
			continued := runtimeDecode[Response](t, second.StructuredContent)
			var body struct {
				Images []struct {
					ID string `json:"id"`
				} `json:"images"`
			}
			require.NoError(t, json.Unmarshal(continued.Body, &body))
			require.NotEmpty(t, body.Images)
			require.Equal(t, fmt.Sprintf("img_%d", kept+1), body.Images[0].ID)
		})
	}
}
