// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"net/http"
	"net/url"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
)

// v0HintTimeout bounds the Daytona v0 check after an empty `sandbox list`.
var v0HintTimeout = 5 * time.Second

// v0HintMaxPages bounds the pages of the Daytona v0 list the check reads.
const v0HintMaxPages = 5

const v0SandboxesHint = "note: no Daytona v2 sandboxes in this project, but this organization still has sandboxes on Daytona v0. List them with the 0.x CLI, `daytona-v0 sandbox list` (" + app.LegacyCLIInstall + "), or see which ones can be imported with the API route `GET /migration/v0/sandboxes`."

// hasV0Sandboxes reports whether the organization still has Daytona v0
// sandboxes. Any failure reads as false: the migration routes answer only a
// credential of the organization's `default` project (403
// V0_MIGRATION_DEFAULT_PROJECT_ONLY otherwise), and the check must never
// change the list's output or exit code.
func hasV0Sandboxes(ctx context.Context, home *api.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, v0HintTimeout)
	defer cancel()
	client := home.WithoutExchange()
	var summary gen.V0MigrationSummary
	if err := client.Do(ctx, http.MethodGet, "/migration/v0/summary", nil, nil, &summary); err != nil || !summary.FromV0 {
		return false
	}
	// A page can be empty without being the last: only a null cursor ends the list.
	query := url.Values{"limit": {"1"}}
	for range v0HintMaxPages {
		var page gen.V0SandboxPage
		if err := client.Do(ctx, http.MethodGet, "/migration/v0/sandboxes", query, nil, &page); err != nil {
			return false
		}
		if len(page.Sandboxes) > 0 {
			return true
		}
		if page.NextCursor == nil || *page.NextCursor == "" || *page.NextCursor == query.Get("cursor") {
			return false
		}
		query.Set("cursor", *page.NextCursor)
	}
	return false
}
