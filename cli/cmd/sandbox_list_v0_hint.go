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
)

// v0HintTimeout bounds the Daytona v0 check after an empty `sandbox list`.
var v0HintTimeout = 5 * time.Second

const v0SandboxesHint = "note: no Daytona v2 sandboxes in this project, but this organization still has sandboxes on Daytona v0. List them with `daytona-v0 sandbox list`, or see which ones can be imported with the API route `GET /migration/v0/sandboxes`."

// hasV0Sandboxes reports whether the organization still has Daytona v0
// sandboxes. Any failure reads as false: the migration routes answer only a
// credential of the organization's `default` project (403
// V0_MIGRATION_DEFAULT_PROJECT_ONLY otherwise), and the check must never
// change the list's output or exit code.
func hasV0Sandboxes(ctx context.Context, home *api.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, v0HintTimeout)
	defer cancel()
	client := *home
	// A hint never mints or exchanges a credential.
	client.OnUnauthorized = nil
	client.RetryForbidden = false
	var summary gen.V0MigrationSummary
	if err := client.Do(ctx, http.MethodGet, "/migration/v0/summary", nil, nil, &summary); err != nil || !summary.FromV0 {
		return false
	}
	var page gen.V0SandboxPage
	if err := client.Do(ctx, http.MethodGet, "/migration/v0/sandboxes", url.Values{"limit": {"1"}}, nil, &page); err != nil {
		return false
	}
	return len(page.Sandboxes) > 0
}
