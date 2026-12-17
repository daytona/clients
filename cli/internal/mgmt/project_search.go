// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package mgmt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/google/uuid"
)

// ProjectSearchPage is one page of GET /orgs/{org_id}/projects/search: the
// projects as the API sent them, the continuation cursor (empty on the last
// page) and the hit count.
type ProjectSearchPage struct {
	Items         []api.Raw[gen.Project] `json:"items"`
	NextCursor    string                 `json:"next_cursor,omitempty"`
	Total         int64                  `json:"total"`
	TotalRelation string                 `json:"total_relation"`
}

// SearchProjectsPage reads one page of GET /orgs/{org_id}/projects/search.
// The route takes a signed-in session only (no API keys), and its results are
// eventually consistent.
func SearchProjectsPage(ctx context.Context, c *api.Client, orgID string, query url.Values) (ProjectSearchPage, error) {
	path := "/orgs/" + url.PathEscape(orgID) + "/projects/search"
	var body json.RawMessage
	if err := do(ctx, c, http.MethodGet, path, query, nil, &body); err != nil {
		return ProjectSearchPage{}, err
	}
	page, err := api.DecodePage[gen.Project](body, "projects")
	if err != nil {
		return ProjectSearchPage{}, fmt.Errorf("decode GET %s response: %w", path, err)
	}
	var totals struct {
		Total         int64  `json:"total"`
		TotalRelation string `json:"total_relation"`
	}
	if err := json.Unmarshal(body, &totals); err != nil {
		return ProjectSearchPage{}, fmt.Errorf("decode GET %s response: %w", path, err)
	}
	return ProjectSearchPage{Items: page.Items, NextCursor: page.NextCursor, Total: totals.Total, TotalRelation: totals.TotalRelation}, nil
}

// FindProject resolves a project name within orgID with the same rules as
// ResolveProject over every page of the list route.
//
// It first asks the search route for the exact name. Project names are unique
// in an organization, so one hit is the only possible exact match; it is
// confirmed with GET /projects/{id}, which is not eventually consistent, and
// returned. In every other case the list route decides, unchanged: no exact
// hit (a case-insensitive reference, a missing project, a project created a
// moment ago that search does not show yet), a hit that no longer has that
// name, or any API error from search or the confirming read (a deployment
// without the route, search not configured or unavailable, a credential the
// search route does not take). Errors that are not API answers (a cancelled
// context, a broken connection) are returned.
func FindProject(ctx context.Context, c *api.Client, orgID, ref string) (*gen.Project, error) {
	ref = strings.TrimSpace(ref)
	found, err := SearchExactProject(ctx, c, orgID, ref)
	if err != nil {
		return nil, err
	}
	if found != nil {
		return found, nil
	}
	projects, err := ListProjects(ctx, c, orgID)
	if err != nil {
		return nil, err
	}
	return ResolveProject(projects, ref)
}

// LookupProject resolves ref, an id or a name, within orgID. A name goes
// through FindProject when search is true (a signed-in session; the search
// route takes no API keys); an id, or any reference without search, is
// resolved over every page of the list route as before.
func LookupProject(ctx context.Context, c *api.Client, orgID, ref string, search bool) (*gen.Project, error) {
	if _, err := uuid.Parse(strings.TrimSpace(ref)); search && err != nil {
		return FindProject(ctx, c, orgID, ref)
	}
	projects, err := ListProjects(ctx, c, orgID)
	if err != nil {
		return nil, err
	}
	return ResolveProject(projects, ref)
}

// SearchExactProject is FindProject's search step: the project named exactly
// ref, or nil when the list route has to decide. A reference shaped like a
// UUID is never searched: ResolveProject matches it as an id first.
func SearchExactProject(ctx context.Context, c *api.Client, orgID, ref string) (*gen.Project, error) {
	if _, err := uuid.Parse(ref); ref == "" || err == nil {
		return nil, nil
	}
	page, err := SearchProjectsPage(ctx, c, orgID, url.Values{"name": {ref}})
	if err != nil {
		return nil, apiAnswerOrError(err)
	}
	var hit *gen.Project
	for i := range page.Items {
		if page.Items[i].V.Name != ref {
			continue
		}
		if hit != nil {
			return nil, nil
		}
		hit = &page.Items[i].V
	}
	if hit == nil {
		return nil, nil
	}
	var current gen.Project
	if err := do(ctx, c, http.MethodGet, "/projects/"+url.PathEscape(hit.Id.String()), nil, nil, &current); err != nil {
		return nil, apiAnswerOrError(err)
	}
	if current.Id != hit.Id || current.Name != ref {
		return nil, nil
	}
	return &current, nil
}

// apiAnswerOrError drops an API answer (the list route then decides) and
// keeps every other error.
func apiAnswerOrError(err error) error {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		return nil
	}
	return err
}
