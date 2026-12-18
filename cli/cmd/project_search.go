// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/daytona/clients/cli/internal/output"
)

// maxProjectSearchIDs is the most distinct project ids one search may name.
const maxProjectSearchIDs = 50

type projectSearchFlags struct {
	pageFlags
	name           string
	namePrefix     string
	ids            []string
	createdStartAt string
	createdEndAt   string
	updatedStartAt string
	updatedEndAt   string
	sort           string
	order          string
}

func newProjectSearchCmd() *cobra.Command {
	flags := projectSearchFlags{}
	cmd := &cobra.Command{
		Use:         "search [query]",
		Annotations: map[string]string{annotationFreeTextFrom: "0"},
		Short:       "Search the projects you can reach in the selected organization",
		Long: "Search the projects you can reach in the selected organization. The query is optional: filters alone select a set.\n" +
			"The query matches a word of the project name, a phrase prefix, or any part of the name, case-insensitively. --name matches the exact name; --name-prefix is case-sensitive.\n" +
			"Results are sorted by name (case-insensitive) unless --sort says otherwise.\n" +
			"Search is eventually consistent: a project just created, renamed or deleted can show its old state for a few seconds.\n" +
			"Examples:\n  daytona project search web\n  daytona project search --name-prefix team- --sort created_at --order desc\n  daytona project search --id <id> --id <id>",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			ctx := cmd.Context()
			q := ""
			if len(args) == 1 {
				q = args[0]
			}
			base, err := projectSearchQuery(q, flags)
			if err != nil {
				return err
			}
			org, err := a.RequireOrg(ctx, pickOrg(a))
			if err != nil {
				return err
			}
			mc, err := a.Client(ctx)
			if err != nil {
				return err
			}
			fetch := func(ctx context.Context, cursor string) (mgmt.ProjectSearchPage, error) {
				query := url.Values{}
				for key, values := range base {
					query[key] = values
				}
				if cursor != "" {
					query.Set("cursor", cursor)
				}
				return mgmt.SearchProjectsPage(ctx, mc, org, query)
			}
			var page mgmt.ProjectSearchPage
			if flags.all {
				page, err = collectProjectSearchPages(ctx, flags.cursor, fetch)
			} else {
				page, err = fetch(ctx, flags.cursor)
			}
			if err != nil {
				return err
			}
			return writeProjectSearchResult(a.Printer(), page, a.Profile.ProjectID())
		},
	}
	addPageFlags(cmd, &flags.pageFlags)
	cmd.Flags().StringVar(&flags.name, "name", "", "match this exact project name")
	cmd.Flags().StringVar(&flags.namePrefix, "name-prefix", "", "match names starting with this case-sensitive prefix")
	cmd.Flags().StringSliceVar(&flags.ids, "id", nil, "match these project ids (repeatable or comma-separated; at most 50 distinct ids)")
	cmd.Flags().StringVar(&flags.createdStartAt, "created-start-at", "", "inclusive creation-time lower bound (RFC3339)")
	cmd.Flags().StringVar(&flags.createdEndAt, "created-end-at", "", "exclusive creation-time upper bound (RFC3339)")
	cmd.Flags().StringVar(&flags.updatedStartAt, "updated-start-at", "", "inclusive update-time lower bound (RFC3339)")
	cmd.Flags().StringVar(&flags.updatedEndAt, "updated-end-at", "", "exclusive update-time upper bound (RFC3339)")
	cmd.Flags().StringVar(&flags.sort, "sort", "", "sort field: name (default), created_at or updated_at")
	cmd.Flags().StringVar(&flags.order, "order", "", "sort order: asc (default) or desc")
	return cmd
}

// projectSearchQuery builds the query of every page but the cursor.
func projectSearchQuery(q string, flags projectSearchFlags) (url.Values, error) {
	query := url.Values{}
	for _, entry := range []struct{ key, value string }{
		{"q", q},
		{"name", flags.name},
		{"name_prefix", flags.namePrefix},
		{"sort", flags.sort},
		{"order", flags.order},
	} {
		if strings.TrimSpace(entry.value) != "" {
			query.Set(entry.key, entry.value)
		}
	}
	if len(flags.ids) > 0 {
		ids := make([]string, 0, len(flags.ids))
		distinct := map[string]struct{}{}
		for _, id := range flags.ids {
			id = strings.TrimSpace(id)
			if id == "" {
				return nil, cerr.Usage("--id entries must not be blank")
			}
			ids = append(ids, id)
			key := strings.ToLower(id)
			if parsed, err := uuid.Parse(id); err == nil {
				key = parsed.String()
			}
			distinct[key] = struct{}{}
		}
		if len(distinct) > maxProjectSearchIDs {
			return nil, cerr.Usage("--id names %d projects; at most %d", len(distinct), maxProjectSearchIDs)
		}
		query.Set("ids", strings.Join(ids, ","))
	}
	for _, entry := range []struct{ key, flag, value string }{
		{"created_start_at", "--created-start-at", flags.createdStartAt},
		{"created_end_at", "--created-end-at", flags.createdEndAt},
		{"updated_start_at", "--updated-start-at", flags.updatedStartAt},
		{"updated_end_at", "--updated-end-at", flags.updatedEndAt},
	} {
		if strings.TrimSpace(entry.value) == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339, entry.value)
		if err != nil {
			return nil, cerr.Usage("%s must be an RFC3339 timestamp: %v", entry.flag, err)
		}
		query.Set(entry.key, parsed.Format(time.RFC3339Nano))
	}
	if flags.limit > 0 {
		query.Set("limit", strconv.FormatInt(flags.limit, 10))
	}
	return query, nil
}

func collectProjectSearchPages(ctx context.Context, cursor string, fetch func(context.Context, string) (mgmt.ProjectSearchPage, error)) (mgmt.ProjectSearchPage, error) {
	seen := map[string]struct{}{}
	combined, err := fetch(ctx, cursor)
	if err != nil {
		return mgmt.ProjectSearchPage{}, err
	}
	for combined.NextCursor != "" {
		next := combined.NextCursor
		if _, ok := seen[next]; ok {
			return mgmt.ProjectSearchPage{}, cerr.New(cerr.ExitFailure, "pagination cursor repeated: %q", next)
		}
		seen[next] = struct{}{}
		page, err := fetch(ctx, next)
		if err != nil {
			return mgmt.ProjectSearchPage{}, err
		}
		combined.Items = append(combined.Items, page.Items...)
		combined.NextCursor = page.NextCursor
	}
	return combined, nil
}

func writeProjectSearchResult(p output.Printer, page mgmt.ProjectSearchPage, active string) error {
	if p.Format == output.FormatJSON || p.Format == output.FormatYAML {
		return p.Object(page, nil)
	}
	list := output.List[api.Raw[gen.Project]]{Items: page.Items, NextCursor: page.NextCursor}
	if err := listOutRaw(p, list, func(ps []gen.Project) output.Table { return projectTable(ps, active) }); err != nil {
		return err
	}
	relation := "exact"
	if page.TotalRelation == "gte" {
		relation = "at least"
	}
	_, err := fmt.Fprintf(p.W, "\n%d matches (%s)\n", page.Total, relation)
	return err
}
