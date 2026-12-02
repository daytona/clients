// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package mgmt

import (
	"context"
	"net/http"
	"net/url"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
)

func orgRegionsPath(orgID string) string {
	return "/orgs/" + url.PathEscape(orgID) + "/regions"
}

func orgRegionPath(orgID, regionID string) string {
	return orgRegionsPath(orgID) + "/" + url.PathEscape(regionID)
}

// OrgRegionsPage reads one page of GET /orgs/{org_id}/regions.
func OrgRegionsPage(ctx context.Context, c *api.Client, orgID, cursor string, limit int64) (Page[gen.OrganizationRegion], error) {
	return getPage[gen.OrganizationRegion](ctx, c, orgRegionsPath(orgID), "regions", cursor, limit)
}

func GetOrgRegion(ctx context.Context, c *api.Client, orgID, regionID string) (*api.Raw[gen.OrganizationRegion], error) {
	var resp api.Raw[gen.OrganizationRegion]
	if err := do(ctx, c, http.MethodGet, orgRegionPath(orgID, regionID), nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func CreateOrgRegion(ctx context.Context, c *api.Client, orgID string, req gen.CreateOrganizationRegionRequest) (*api.Raw[gen.OrganizationRegion], error) {
	var resp api.Raw[gen.OrganizationRegion]
	if err := do(ctx, c, http.MethodPost, orgRegionsPath(orgID), nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// UpdateOrgRegion sends body as given: an omitted field keeps its value and a
// JSON null clears `preview_domain` or `toolbox_proxy_url`, which the
// generated request type cannot express.
func UpdateOrgRegion(ctx context.Context, c *api.Client, orgID, regionID string, body map[string]any) (*api.Raw[gen.OrganizationRegion], error) {
	var resp api.Raw[gen.OrganizationRegion]
	if err := do(ctx, c, http.MethodPatch, orgRegionPath(orgID, regionID), nil, body, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func DeleteOrgRegion(ctx context.Context, c *api.Client, orgID, regionID string) error {
	return do(ctx, c, http.MethodDelete, orgRegionPath(orgID, regionID), nil, nil, nil)
}

func GetOrgRegionInstallation(ctx context.Context, c *api.Client, orgID, regionID string) (*api.Raw[gen.RegionInstallation], error) {
	var resp api.Raw[gen.RegionInstallation]
	if err := do(ctx, c, http.MethodGet, orgRegionPath(orgID, regionID)+"/installation", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RegistrationTokensPage reads one page of a region's live registration
// tokens. The API never returns a token's secret after its create.
func RegistrationTokensPage(ctx context.Context, c *api.Client, orgID, regionID, cursor string, limit int64) (Page[gen.RegistrationToken], error) {
	return getPage[gen.RegistrationToken](ctx, c, orgRegionPath(orgID, regionID)+"/registration-tokens", "registration_tokens", cursor, limit)
}

func CreateRegistrationToken(ctx context.Context, c *api.Client, orgID, regionID string, req gen.CreateRegionRegistrationTokenRequest) (*api.Raw[gen.RegistrationTokenWithToken], error) {
	var resp api.Raw[gen.RegistrationTokenWithToken]
	if err := do(ctx, c, http.MethodPost, orgRegionPath(orgID, regionID)+"/registration-tokens", nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func DeleteRegistrationToken(ctx context.Context, c *api.Client, orgID, regionID, tokenID string) error {
	return do(ctx, c, http.MethodDelete, orgRegionPath(orgID, regionID)+"/registration-tokens/"+url.PathEscape(tokenID), nil, nil, nil)
}

// ProxyTokensPage reads one page of a region's live proxy tokens. The API
// never returns a token's secret after its create or rotation.
func ProxyTokensPage(ctx context.Context, c *api.Client, orgID, regionID, cursor string, limit int64) (Page[gen.RegionProxyToken], error) {
	return getPage[gen.RegionProxyToken](ctx, c, orgRegionPath(orgID, regionID)+"/proxy-tokens", "proxy_tokens", cursor, limit)
}

func CreateProxyToken(ctx context.Context, c *api.Client, orgID, regionID string, req gen.CreateRegionProxyTokenRequest) (*api.Raw[gen.RegionProxyTokenWithToken], error) {
	var resp api.Raw[gen.RegionProxyTokenWithToken]
	if err := do(ctx, c, http.MethodPost, orgRegionPath(orgID, regionID)+"/proxy-tokens", nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func RotateProxyToken(ctx context.Context, c *api.Client, orgID, regionID, tokenID string, req gen.RotateRegionProxyTokenRequest) (*api.Raw[gen.RegionProxyTokenWithToken], error) {
	var resp api.Raw[gen.RegionProxyTokenWithToken]
	if err := do(ctx, c, http.MethodPost, orgRegionPath(orgID, regionID)+"/proxy-tokens/"+url.PathEscape(tokenID)+"/rotation", nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func DeleteProxyToken(ctx context.Context, c *api.Client, orgID, regionID, tokenID string) error {
	return do(ctx, c, http.MethodDelete, orgRegionPath(orgID, regionID)+"/proxy-tokens/"+url.PathEscape(tokenID), nil, nil, nil)
}

// RegionRunnersPage reads one page of a region's runners.
func RegionRunnersPage(ctx context.Context, c *api.Client, orgID, regionID, cursor string, limit int64) (Page[gen.OrganizationRunner], error) {
	return getPage[gen.OrganizationRunner](ctx, c, orgRegionPath(orgID, regionID)+"/runners", "runners", cursor, limit)
}

func regionRunnerPath(orgID, regionID, runnerID string) string {
	return orgRegionPath(orgID, regionID) + "/runners/" + url.PathEscape(runnerID)
}

func GetRegionRunner(ctx context.Context, c *api.Client, orgID, regionID, runnerID string) (*api.Raw[gen.OrganizationRunner], error) {
	var resp api.Raw[gen.OrganizationRunner]
	if err := do(ctx, c, http.MethodGet, regionRunnerPath(orgID, regionID, runnerID), nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func DeleteRegionRunner(ctx context.Context, c *api.Client, orgID, regionID, runnerID string) error {
	return do(ctx, c, http.MethodDelete, regionRunnerPath(orgID, regionID, runnerID), nil, nil, nil)
}

// SetRegionRunnerCordon cordons (true) or uncordons (false) a runner.
func SetRegionRunnerCordon(ctx context.Context, c *api.Client, orgID, regionID, runnerID string, cordon bool) (*api.Raw[gen.OrganizationRunner], error) {
	action := "/uncordon"
	if cordon {
		action = "/cordon"
	}
	var resp api.Raw[gen.OrganizationRunner]
	if err := do(ctx, c, http.MethodPost, regionRunnerPath(orgID, regionID, runnerID)+action, nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
