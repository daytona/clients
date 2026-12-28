// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// Search returns one page and its hit count. Unlike List it never falls back
// when search is unavailable. ErrSearchNotConfigured and ErrSearchUnavailable
// distinguish those deployment conditions. Results come in the order of
// opts.Sort and opts.Order (creation time, newest first, by default), never by
// relevance; opts.Q matches whole words of the name or image reference, and a
// Q shaped like a sandbox ID also matches that sandbox.
func (c *Client) Search(ctx context.Context, opts *SearchSandboxesOptions) (*SearchPage[*Sandbox], error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	options := SearchSandboxesOptions{}
	if opts != nil {
		options = *opts
	}
	query, err := searchQuery(options)
	if err != nil {
		return nil, err
	}
	return c.searchPage(ctx, apiRequest{Path: "/sandboxes/search", Query: query})
}

func (c *Client) searchPage(ctx context.Context, request apiRequest) (*SearchPage[*Sandbox], error) {
	page, err := c.searchObservations(ctx, request)
	if err != nil {
		return nil, err
	}
	items, err := c.pageHandles(ctx, page.observations)
	if err != nil {
		return nil, err
	}
	relation := TotalRelationUnknown
	switch page.relation {
	case "eq":
		relation = TotalRelationEqual
	case "gte":
		relation = TotalRelationGreaterOrEqual
	}
	return &SearchPage[*Sandbox]{
		Page: Page[*Sandbox]{Items: items, NextCursor: page.cursor}, Total: page.total,
		TotalRelation: relation, RawTotalRelation: page.relation,
	}, nil
}

func (c *Client) searchObservations(ctx context.Context, request apiRequest) (sandboxPage, error) {
	var raw JSONValue
	spec := request
	spec.Result = &raw
	if err := c.api().do(ctx, spec); err != nil {
		return sandboxPage{}, err
	}
	return parseSandboxPage(raw, true)
}

// SearchAll traverses Search results lazily. The options are snapshotted at the
// call; an error is yielded once and terminates iteration. As with ListAll,
// the total scales with the running quota plus up to ten times that in queued
// sandboxes, plus a day of creates that timed out in the queue.
func (c *Client) SearchAll(ctx context.Context, opts *SearchSandboxesOptions) iter.Seq2[*Sandbox, error] {
	options := snapshotSearchOptions(opts)
	return paginate(ctx, options.Cursor, func(ctx context.Context, cursor string) (*Page[*Sandbox], error) {
		pageOptions := options
		pageOptions.Cursor = cursor
		page, err := c.Search(ctx, &pageOptions)
		if err != nil {
			return nil, err
		}
		return &page.Page, nil
	})
}

func snapshotSearchOptions(opts *SearchSandboxesOptions) SearchSandboxesOptions {
	if opts == nil {
		return SearchSandboxesOptions{}
	}
	result := *opts
	result.Labels = maps.Clone(opts.Labels)
	result.States = slices.Clone(opts.States)
	result.Classes = slices.Clone(opts.Classes)
	result.Regions = slices.Clone(opts.Regions)
	result.Spot = clonePointer(opts.Spot)
	result.Persistent = clonePointer(opts.Persistent)
	result.MinCores, result.MaxCores = clonePointer(opts.MinCores), clonePointer(opts.MaxCores)
	result.MinMemoryMiB, result.MaxMemoryMiB = clonePointer(opts.MinMemoryMiB), clonePointer(opts.MaxMemoryMiB)
	result.MinDiskMiB, result.MaxDiskMiB = clonePointer(opts.MinDiskMiB), clonePointer(opts.MaxDiskMiB)
	return result
}

// FindByNameOptions selects a region. Empty, whitespace or "local" (ignoring
// case) uses the default region and searches every region; any other value is
// sent unchanged and returns only sandboxes in that region.
type FindByNameOptions struct {
	// Region selects and filters by a region; empty or "local" uses the
	// default region and applies no region filter.
	Region string
}

// FindByName returns every name-label match across all pages, excluding deleted
// and deleting sandboxes. Names are not unique. This is the intentional
// all-pages exception to the SDK's one-page list methods. A Region other than
// the default is also sent as the search's region filter.
func (c *Client) FindByName(ctx context.Context, name string, opts *FindByNameOptions) ([]*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" {
		return nil, badRequest("name must be a non-blank string")
	}
	if !utf8.ValidString(name) {
		return nil, badRequest("name must be valid UTF-8")
	}
	headers := make(http.Header)
	region, err := findByNameRegion(opts)
	if err != nil {
		return nil, err
	}
	var regions []string
	if region != "" {
		headers.Set("X-Daytona-Region", region)
		regions = []string{region}
	}
	query, err := searchQuery(SearchSandboxesOptions{
		Labels: map[string]string{"name": name}, Regions: regions, Limit: 100,
	})
	if err != nil {
		return nil, err
	}
	items := make([]*Sandbox, 0)
	fetch := func(ctx context.Context, cursor string) (*Page[*Sandbox], error) {
		params := make(url.Values, len(query)+1)
		for key, values := range query {
			params[key] = values
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		request := apiRequest{Path: "/sandboxes/search", Query: params, Headers: headers}
		page, fetchErr := c.searchObservations(ctx, request)
		if fetchErr != nil {
			return nil, fetchErr
		}
		live := make([]sandboxObservation, 0, len(page.observations))
		for _, observation := range page.observations {
			switch observation.info.RawState {
			case "deleted", "deleting":
			default:
				live = append(live, observation)
			}
		}
		handles, handleErr := c.pageHandles(ctx, live)
		if handleErr != nil {
			return nil, handleErr
		}
		return &Page[*Sandbox]{Items: handles, NextCursor: page.cursor}, nil
	}
	// Each page read gets ListAll's retry of a transient failure.
	for sandbox, iterErr := range paginate(ctx, "", fetch) {
		if iterErr != nil {
			return nil, iterErr
		}
		items = append(items, sandbox)
	}
	return items, nil
}

// findByNameRegion is the region FindByName selects and filters by, or "" for
// the default region (no selector, every region searched).
func findByNameRegion(opts *FindByNameOptions) (string, error) {
	if opts == nil {
		return "", nil
	}
	switch strings.ToLower(strings.TrimSpace(opts.Region)) {
	case "", "local":
		return "", nil
	}
	if err := headerText(opts.Region, "region"); err != nil {
		return "", err
	}
	if strings.Contains(opts.Region, ",") {
		return "", badRequest("region entries must be non-empty strings without commas")
	}
	return opts.Region, nil
}
