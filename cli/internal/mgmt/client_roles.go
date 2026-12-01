// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package mgmt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
)

func orgRolesPath(orgID string) string {
	return "/orgs/" + url.PathEscape(orgID) + "/roles"
}

func orgRolePath(orgID, roleID string) string {
	return orgRolesPath(orgID) + "/" + url.PathEscape(roleID)
}

// OrgRoles is GET /orgs/{org_id}/roles: the built-in roles, then the
// organization's custom roles, each as the API sent it.
type OrgRoles struct {
	Roles          []api.Raw[gen.OrganizationRole]
	MaxCustomRoles int64
}

// ListOrgRoles reads every role of the organization (the route is not paged).
func ListOrgRoles(ctx context.Context, c *api.Client, orgID string) (*OrgRoles, error) {
	path := orgRolesPath(orgID)
	var body json.RawMessage
	if err := do(ctx, c, http.MethodGet, path, nil, nil, &body); err != nil {
		return nil, err
	}
	page, err := api.DecodePage[gen.OrganizationRole](body, "roles")
	if err != nil {
		return nil, fmt.Errorf("decode GET %s response: %w", path, err)
	}
	var envelope struct {
		MaxCustomRoles int64 `json:"max_custom_roles"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode GET %s response: %w", path, err)
	}
	return &OrgRoles{Roles: page.Items, MaxCustomRoles: envelope.MaxCustomRoles}, nil
}

func GetOrgRole(ctx context.Context, c *api.Client, orgID, roleID string) (*api.Raw[gen.OrganizationRole], error) {
	var resp api.Raw[gen.OrganizationRole]
	if err := do(ctx, c, http.MethodGet, orgRolePath(orgID, roleID), nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func CreateOrgRole(ctx context.Context, c *api.Client, orgID string, req gen.CreateOrganizationRoleRequest) (*api.Raw[gen.OrganizationRole], error) {
	var resp api.Raw[gen.OrganizationRole]
	if err := do(ctx, c, http.MethodPost, orgRolesPath(orgID), nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func UpdateOrgRole(ctx context.Context, c *api.Client, orgID, roleID string, req gen.UpdateOrganizationRoleRequest) (*api.Raw[gen.OrganizationRoleUpdate], error) {
	var resp api.Raw[gen.OrganizationRoleUpdate]
	if err := do(ctx, c, http.MethodPatch, orgRolePath(orgID, roleID), nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func PreviewOrgRoleUpdate(ctx context.Context, c *api.Client, orgID, roleID string, req gen.PreviewOrganizationRoleUpdateRequest) (*api.Raw[gen.RoleChangeImpact], error) {
	var resp api.Raw[gen.RoleChangeImpact]
	if err := do(ctx, c, http.MethodPost, orgRolePath(orgID, roleID)+"/update-preview", nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func DeleteOrgRole(ctx context.Context, c *api.Client, orgID, roleID string) error {
	return do(ctx, c, http.MethodDelete, orgRolePath(orgID, roleID), nil, nil, nil)
}
