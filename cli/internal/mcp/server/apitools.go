// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/apitools"
	"github.com/daytona/clients/cli/internal/mcp/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type apiDependencies struct{ *tools.Runtime }

func (d apiDependencies) API(ctx context.Context) (*api.Client, error) {
	return d.Credentials.API(ctx)
}
func (d apiDependencies) CredentialKind() string { return string(d.Credentials.Kind()) }
func (d apiDependencies) WritesEnabled() bool    { return d.APIWrites }
func (d apiDependencies) HTTPTransport() bool    { return d.HTTP }

// RegisterAPITools is the single adapter to the separately owned API-tool package.
func RegisterAPITools(server *mcp.Server, runtime *tools.Runtime) error {
	apitools.Register(server, apiDependencies{Runtime: runtime})
	return nil
}
