// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/regions"
)

type fallbackCursor struct {
	Region int    `json:"r"`
	Cursor string `json:"c"`
}

func (c fallbackCursor) encode() (string, error) {
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return "mcp:" + base64.RawURLEncoding.EncodeToString(body), nil
}

func (r *Runtime) fallbackList(ctx context.Context, home *api.Client, in listInput) (listOutput, error) {
	cursor := fallbackCursor{}
	if strings.HasPrefix(in.Cursor, "mcp:") {
		if len(in.Cursor) > 4+base64.RawURLEncoding.EncodedLen(16<<10) {
			return listOutput{}, invalid("invalid list cursor")
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(in.Cursor, "mcp:"))
		if err != nil || len(raw) > 16<<10 {
			return listOutput{}, invalid("invalid list cursor")
		}
		if err := json.Unmarshal(raw, &cursor); err != nil {
			return listOutput{}, invalid("invalid list cursor")
		}
	}
	catalog, err := r.fetchCatalog(ctx, home)
	if err != nil {
		return listOutput{}, err
	}
	bases := []string{}
	seen := map[string]bool{}
	for _, region := range catalog.OrderedRegions() {
		base := regions.BaseFor(region, home.BaseURL)
		if !seen[base] {
			bases = append(bases, base)
			seen[base] = true
		}
	}
	if len(bases) == 0 {
		bases = append(bases, home.BaseURL)
	}
	if cursor.Region < 0 || cursor.Region >= len(bases) {
		return listOutput{}, invalid("list cursor no longer matches the region catalog")
	}
	query := url.Values{"limit": {strconv.Itoa(in.Limit)}}
	if cursor.Cursor != "" {
		query.Set("cursor", cursor.Cursor)
	}
	var page gen.SandboxPage
	if err := home.WithBaseURL(bases[cursor.Region]).Do(ctx, http.MethodGet, "/sandboxes", query, nil, &page); err != nil {
		return listOutput{}, err
	}
	out := listOutput{Sandboxes: []SandboxSummary{}}
	resumeCursors := []string{}
	pageRegion := cursor.Region
	moreInPage := false
	for index, item := range page.Sandboxes {
		if !matchesList(item, in) {
			continue
		}
		value, err := decodeItem(item)
		if err != nil {
			return listOutput{}, err
		}
		out.Sandboxes = append(out.Sandboxes, value)
		resumeCursors = append(resumeCursors, item.Cursor)
		if len(out.Sandboxes) == in.Limit && index+1 < len(page.Sandboxes) {
			moreInPage = true
			break
		}
	}
	switch {
	case moreInPage:
		last := resumeCursors[len(resumeCursors)-1]
		if last == "" {
			return listOutput{}, invalid("the API omitted the resume cursor; repeat with a smaller limit")
		}
		out.NextCursor, err = (fallbackCursor{Region: pageRegion, Cursor: last}).encode()
	case page.NextCursor != nil && *page.NextCursor != "":
		cursor.Cursor = *page.NextCursor
		out.NextCursor, err = cursor.encode()
	case cursor.Region+1 < len(bases):
		cursor.Region++
		cursor.Cursor = ""
		out.NextCursor, err = cursor.encode()
	}
	if err != nil {
		return listOutput{}, err
	}
	for {
		body, err := json.Marshal(out)
		if err != nil {
			return listOutput{}, err
		}
		if utf8.RuneCount(body) <= JSONBudget {
			return out, nil
		}
		if len(out.Sandboxes) <= 1 {
			return listOutput{}, invalid("one sandbox exceeds the result budget")
		}
		out.Sandboxes = out.Sandboxes[:len(out.Sandboxes)-1]
		last := len(out.Sandboxes) - 1
		if resumeCursors[last] == "" {
			return listOutput{}, invalid("the API omitted the resume cursor; repeat with a smaller limit")
		}
		out.NextCursor, err = (fallbackCursor{Region: pageRegion, Cursor: resumeCursors[last]}).encode()
		if err != nil {
			return listOutput{}, err
		}
	}
}

func matchesList(item gen.SandboxListItem, in listInput) bool {
	if len(in.Status) == 0 && item.Status == "deleted" {
		return false
	}
	if len(in.Status) > 0 && !slices.Contains(in.Status, item.Status) {
		return false
	}
	for key, value := range in.Labels {
		if item.Labels == nil {
			return false
		}
		actual, exists := (*item.Labels)[key]
		if !exists || actual != value {
			return false
		}
	}
	if in.Query == "" || in.Query == item.Id {
		return true
	}
	if sandboxIDQuery(in.Query) {
		return false
	}
	image, err := json.Marshal(item.Image)
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(item.Name+" "+string(image)), strings.ToLower(in.Query))
}

func sandboxIDQuery(query string) bool {
	if _, err := uuid.Parse(query); err == nil {
		return true
	}
	if !strings.HasPrefix(query, "sbx_") && !strings.Contains(query, "-") {
		return false
	}
	body := strings.TrimPrefix(query, "sbx_")
	id, region, tagged := strings.Cut(body, "-")
	if tagged && region == "" {
		return false
	}
	if len(id) < 16 || len(id) > 22 {
		return false
	}
	number := new(big.Int)
	base := big.NewInt(58)
	for _, char := range id {
		index := strings.IndexRune("123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz", char)
		if index < 0 {
			return false
		}
		number.Mul(number, base)
		number.Add(number, big.NewInt(int64(index)))
	}
	leadingZeroes := len(id) - len(strings.TrimLeft(id, "1"))
	return leadingZeroes+(number.BitLen()+7)/8 == 16
}
