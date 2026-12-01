// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// resolveProjectID resolves an id-or-name within the selected org and returns
// the account API client too.
func resolveProjectID(cmd *cobra.Command, ref string) (*gen.Project, string, *mgmtClient, error) {
	a := FromContext(cmd.Context())
	ctx := cmd.Context()
	mc, err := a.Client(ctx)
	if err != nil {
		return nil, "", nil, err
	}
	org, err := a.RequireOrg(ctx, pickOrg(a))
	if err != nil {
		return nil, "", nil, err
	}
	if looksLikeProjectUUID(ref) {
		id, parseErr := uuid.Parse(ref)
		if parseErr != nil {
			return nil, "", nil, parseErr
		}
		return &gen.Project{Id: id, Name: ref}, org, mc, nil
	}
	ps, err := mgmt.ListProjects(ctx, mc, org)
	if err != nil {
		return nil, "", nil, err
	}
	p, err := mgmt.ResolveProject(ps, ref)
	if err != nil {
		return nil, "", nil, err
	}
	return p, org, mc, nil
}

type mgmtClient = api.Client

func resolveProjectLookupID(cmd *cobra.Command, mc *mgmtClient, ref string) (string, error) {
	if id, err := uuid.Parse(ref); err == nil {
		return id.String(), nil
	}
	a := FromContext(cmd.Context())
	org, err := a.RequireOrg(cmd.Context(), pickOrg(a))
	if err != nil {
		return "", err
	}
	ps, err := mgmt.ListProjects(cmd.Context(), mc, org)
	if err != nil {
		return "", err
	}
	p, err := mgmt.ResolveProject(ps, ref)
	if err != nil {
		return "", err
	}
	return p.Id.String(), nil
}

func looksLikeProjectUUID(ref string) bool {
	_, err := uuid.Parse(ref)
	return err == nil
}
