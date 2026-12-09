// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package apitools exposes the reviewed workload API through bounded MCP tools.
package apitools

import (
	"context"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/workload"
)

// Deps belongs to one connection. API and Resolve return fresh authenticated
// clients, without automatic retries of writes. Resolve uses the CLI's regional
// resolver; clients may target only the configured API or its region catalog.
type Deps interface {
	API(context.Context) (*api.Client, error)
	Resolve(context.Context, string) (workload.ResolvedSandbox, error)
	// CredentialKind returns api_key, oauth, or profile. A signed-in profile
	// exposes platform_token operations; an API-key profile returns api_key.
	CredentialKind() string
	WritesEnabled() bool
	HTTPTransport() bool
	// LifetimeMaximum returns the organization's maximum seconds, or zero
	// when unavailable. Failure keeps the default with the safe 400 fallback.
	LifetimeMaximum(context.Context) (int64, error)
}
