// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type listInput struct {
	Query  string            `json:"query,omitempty" jsonschema:"Name/image text or exact ID; max 256 UTF-8 bytes."`
	Status []string          `json:"status,omitempty" jsonschema:"API statuses; default excludes deleted."`
	Labels map[string]string `json:"labels,omitempty" jsonschema:"All pairs must match."`
	Limit  int               `json:"limit,omitempty" jsonschema:"Page size."`
	Cursor string            `json:"cursor,omitempty" jsonschema:"Previous next_cursor."`
}
type listOutput struct {
	Sandboxes     []SandboxSummary `json:"sandboxes"`
	NextCursor    string           `json:"next_cursor,omitempty"`
	Total         *int64           `json:"total,omitempty"`
	TotalRelation string           `json:"total_relation,omitempty"`
}

func (r *Runtime) list(ctx context.Context, _ *mcp.CallToolRequest, in listInput) (*mcp.CallToolResult, listOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if len(in.Query) > 256 {
		return failure[listOutput](invalid("query exceeds 256 UTF-8 bytes"))
	}
	if in.Limit == 0 {
		in.Limit = 20
	}
	if in.Limit < 1 || in.Limit > 50 {
		return failure[listOutput](invalid("limit must be 1 to 50"))
	}
	c, err := r.Credentials.API(ctx)
	if err != nil {
		return failure[listOutput](err)
	}
	if strings.HasPrefix(in.Cursor, "mcp:") {
		out, err := r.fallbackList(ctx, c, in)
		if err != nil {
			return failure[listOutput](err)
		}
		return boundedJSON(out)
	}
	query := url.Values{"limit": {strconv.Itoa(in.Limit)}}
	if in.Query != "" {
		query.Set("q", in.Query)
	}
	if len(in.Status) > 0 {
		query.Set("status", strings.Join(in.Status, ","))
	}
	if in.Cursor != "" {
		query.Set("cursor", in.Cursor)
	}
	if len(in.Labels) > 0 {
		data, err := json.Marshal(in.Labels)
		if err != nil {
			return failure[listOutput](err)
		}
		query.Set("labels", string(data))
	}
	var page gen.SandboxSearchPage
	err = c.Do(ctx, http.MethodGet, "/sandboxes/search", query, nil, &page)
	var ae *api.APIError
	if errors.As(err, &ae) && (ae.Status == 404 || ae.Status == 501 && ae.Code == "SEARCH_NOT_CONFIGURED") {
		out, err := r.fallbackList(ctx, c, in)
		if err != nil {
			return failure[listOutput](err)
		}
		return boundedJSON(out)
	}
	if err != nil {
		return failure[listOutput](err)
	}
	out := listOutput{Sandboxes: []SandboxSummary{}, Total: &page.Total, TotalRelation: string(page.TotalRelation)}
	if page.NextCursor != nil {
		out.NextCursor = *page.NextCursor
	}
	resume := ""
	exactID := sandboxIDQuery(in.Query)
	for index, item := range page.Sandboxes {
		if exactID && item.Id != in.Query {
			continue
		}
		itemSummary, err := decodeItem(item)
		if err != nil {
			return failure[listOutput](err)
		}
		out.Sandboxes = append(out.Sandboxes, itemSummary)
		if index+1 < len(page.Sandboxes) {
			out.NextCursor = item.Cursor
		} else {
			out.NextCursor = value(page.NextCursor)
		}
		if exactID {
			out.NextCursor = ""
		}
		body, err := json.Marshal(out)
		if err != nil {
			return failure[listOutput](err)
		}
		if utf8.RuneCount(body) > JSONBudget {
			out.Sandboxes = out.Sandboxes[:len(out.Sandboxes)-1]
			if len(out.Sandboxes) == 0 {
				message := "one sandbox exceeds the result budget"
				if !r.NoAPI {
					message += "; use daytona_api_read with narrower fields"
				}
				return failure[listOutput](invalid(message))
			}
			if resume == "" {
				return failure[listOutput](invalid("the API omitted the resume cursor; repeat with a smaller limit"))
			}
			out.NextCursor = resume
			break
		}
		if exactID {
			break
		}
		resume = item.Cursor
		if len(out.Sandboxes) == in.Limit && index+1 < len(page.Sandboxes) {
			if resume == "" {
				return failure[listOutput](invalid("the API omitted the resume cursor; repeat with a smaller limit"))
			}
			break
		}
		out.NextCursor = ""
		if page.NextCursor != nil {
			out.NextCursor = *page.NextCursor
		}
	}
	return boundedJSON(out)
}
