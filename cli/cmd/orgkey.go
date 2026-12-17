// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/spf13/cobra"
)

func newOrgKeyCmd() *cobra.Command {
	var assignableCSV string
	var revokeMintedKeys bool
	return newKeyCommand(keyCommandSpec[gen.OrganizationApiKeyWithToken, gen.OrganizationApiKey]{
		use:               "org-key",
		short:             "Organization API keys: mint, list, get, revoke",
		mintShort:         "Mint an organization API key",
		requireName:       true,
		listShort:         "List organization API keys",
		revokeShort:       "Revoke an organization API key",
		getShort:          "Show one organization API key",
		permissionHelp:    "organization permission (required, at least one; repeatable or comma-separated)",
		revokeTargetLabel: "org key",
		allowServiceAcct:  true,
		serviceAcctHelp:   "service account id or name that owns the key; needs --assignable-project-permissions and an expiry (--expires or --expires-at, at most 365 days out)",
		requireScope: func(a *app.App, ctx context.Context) (string, error) {
			return a.RequireOrg(ctx, pickOrg(a))
		},
		mintFlags: func(cmd *cobra.Command) {
			addCSVListFlag(cmd.Flags(), &assignableCSV, "assignable-project-permissions",
				"with --service-account: the project permissions the key may grant to the project API keys it creates (required, at least one; repeatable or comma-separated)")
		},
		checkMint: func(cmd *cobra.Command, in *keyMintInput) error {
			return checkOrgKeyMint(cmd, assignableCSV, in)
		},
		buildMint: func(ctx context.Context, a *app.App, mc *mgmtClient, orgID string, in keyMintInput) (*api.Raw[gen.OrganizationApiKeyWithToken], error) {
			req := gen.CreateOrganizationApiKeyRequest{Name: in.name, OrgPermissions: in.permissions, ExpiresAt: in.expiresAt}
			if in.serviceAccount != "" {
				if err := checkProjectPermissions(ctx, mc, in.assignableProjectPermissions); err != nil {
					return nil, err
				}
				serviceAccountID, err := resolveKeyServiceAccountID(ctx, a, mc, in.serviceAccount)
				if err != nil {
					return nil, err
				}
				req.ServiceAccountId = serviceAccountID
				req.AssignableProjectPermissions = &in.assignableProjectPermissions
			}
			return mgmt.CreateOrgKey(ctx, mc, orgID, req)
		},
		list: mgmt.OrgKeysPage,
		revokeFlags: func(cmd *cobra.Command) {
			cmd.Flags().BoolVar(&revokeMintedKeys, "revoke-minted-keys", false,
				"also revoke every active project API key this key created (only for a key a service account owns; works on a key already revoked or expired)")
		},
		revokeTarget: func(id string) string {
			if revokeMintedKeys {
				return "org key " + id + " and every active project API key it created"
			}
			return "org key " + id
		},
		revoke: func(ctx context.Context, mc *mgmtClient, orgID, keyID string) error {
			return mgmt.RevokeOrgKey(ctx, mc, orgID, keyID, revokeMintedKeys)
		},
		get:   mgmt.GetOrgKey,
		token: func(resp *gen.OrganizationApiKeyWithToken) string { return resp.Token },
		createdKV: func(resp *gen.OrganizationApiKeyWithToken) [][2]string {
			kv := [][2]string{{"id", resp.Id.String()}, {"name", resp.Name}, {"org_id", resp.OrgId.String()}, {"key_prefix", formatPtr(resp.KeyPrefix)}, {"org_permissions", joinComma(resp.OrgPermissions)}, {"expires_at", formatTimePtr(resp.ExpiresAt)}}
			return append(kv, serviceAccountKeyKV(resp.ServiceAccountId != nil, formatUUIDPtr(resp.ServiceAccountId), resp.AssignableProjectPermissions, resp.MintedKeyCount)...)
		},
		listTable: orgKeyListTable,
		detailKV: func(key gen.OrganizationApiKey) [][2]string {
			kv := [][2]string{
				{"id", key.Id.String()}, {"name", key.Name}, {"org_id", key.OrgId.String()},
				{"key_prefix", formatPtr(key.KeyPrefix)}, {"key_suffix", formatPtr(key.KeySuffix)},
				{"org_permissions", joinComma(key.OrgPermissions)},
				{"created_at", key.CreatedAt.Format(time.RFC3339)}, {"created_by", formatUUIDPtr(key.CreatedBy)},
				{"expires_at", formatTimePtr(key.ExpiresAt)}, {"last_used_at", formatTimePtr(key.LastUsedAt)}, {"revoked_at", formatTimePtr(key.RevokedAt)},
			}
			return append(kv, serviceAccountKeyKV(isServiceAccountKey(key), formatUUIDPtr(key.ServiceAccountId), key.AssignableProjectPermissions, key.MintedKeyCount)...)
		},
	})
}

// checkOrgKeyMint applies the API's own rules for a key a service account
// owns before any request: --service-account needs
// --assignable-project-permissions and an expiry, and
// --assignable-project-permissions needs --service-account. The 365-day
// bound and every other rule are left to the API.
func checkOrgKeyMint(cmd *cobra.Command, assignableCSV string, in *keyMintInput) error {
	hasAssignable := cmd.Flags().Changed("assignable-project-permissions")
	in.serviceAccount = strings.TrimSpace(in.serviceAccount)
	if cmd.Flags().Changed("service-account") && in.serviceAccount == "" {
		return cerr.Usage("--service-account must not be empty")
	}
	if in.serviceAccount == "" {
		if hasAssignable {
			return cerr.Usage("--assignable-project-permissions applies only with --service-account")
		}
		return nil
	}
	if !hasAssignable {
		return cerr.Usage("--assignable-project-permissions is required with --service-account").
			WithHint("name the project permissions the key may grant, e.g. --assignable-project-permissions read:sandboxes,write:sandboxes")
	}
	assignable, err := splitCSV(assignableCSV, "--assignable-project-permissions")
	if err != nil {
		return err
	}
	if in.expiresAt == nil {
		return cerr.Usage("a key owned by a service account must expire: pass --expires or --expires-at (at most 365 days out)")
	}
	in.assignableProjectPermissions = assignable
	return nil
}

// checkProjectPermissions refuses permissions the API's project permission
// catalog does not list, naming every one, before the key is created. When
// the catalog is unavailable (not served, its scope refused, rate limited, a
// server or network failure, an unreadable answer), the API checks them
// instead; any other refusal, such as a rejected credential, is the
// command's error.
func checkProjectPermissions(ctx context.Context, mc *mgmtClient, permissions []string) error {
	catalog, err := getRawWhole[gen.Permission](ctx, mc, "/permissions", url.Values{"scope": {"project"}}, "permissions")
	if err != nil {
		if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
			return ctxErr
		}
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != http.StatusBadRequest && apiErr.Status != http.StatusNotFound && apiErr.Status != http.StatusTooManyRequests {
			return err
		}
		return nil
	}
	known := make(map[string]bool, len(catalog.Items))
	for _, item := range catalog.Items {
		known[item.V.Id] = true
	}
	var unknown []string
	for _, permission := range permissions {
		if !known[permission] {
			unknown = append(unknown, permission)
		}
	}
	if len(unknown) > 0 {
		return cerr.Usage("--assignable-project-permissions: unknown project permission: %s", strings.Join(unknown, ", ")).
			WithHint("project permissions look like read:sandboxes or write:sandboxes; `daytona role list` shows them in each role")
	}
	return nil
}

func isServiceAccountKey(key gen.OrganizationApiKey) bool {
	return key.ServiceAccountId != nil || key.AssignableProjectPermissions != nil || key.MintedKeyCount != nil
}

// serviceAccountKeyKV is the detail rows of a key a service account owns,
// none for a key a person owns (or from an API that does not report them).
// The owning account can be gone while the key still carries its limits.
func serviceAccountKeyKV(owned bool, serviceAccountID string, assignable *[]string, minted *int64) [][2]string {
	if !owned && assignable == nil && minted == nil {
		return nil
	}
	return [][2]string{
		{"service_account_id", serviceAccountID},
		{"assignable_project_permissions", joinCommaPtr(assignable)},
		{"minted_key_count", formatInt64Ptr(minted)},
	}
}

// orgKeyListTable adds the service-account columns only when a listed key
// carries them, so a list of keys people own reads as before.
func orgKeyListTable(rows []gen.OrganizationApiKey) output.Table {
	withServiceAccount := false
	for _, row := range rows {
		if isServiceAccountKey(row) {
			withServiceAccount = true
			break
		}
	}
	headers := []string{"ID", "NAME", "PERMISSIONS", "EXPIRES_AT", "REVOKED_AT"}
	if withServiceAccount {
		headers = append(headers, "SERVICE_ACCOUNT", "ASSIGNABLE_PROJECT_PERMISSIONS", "MINTED_KEYS")
	}
	tableRows := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := []string{row.Id.String(), row.Name, joinComma(row.OrgPermissions), formatTimePtr(row.ExpiresAt), formatTimePtr(row.RevokedAt)}
		if withServiceAccount {
			cells = append(cells, formatUUIDPtr(row.ServiceAccountId), joinCommaPtr(row.AssignableProjectPermissions), formatInt64Ptr(row.MintedKeyCount))
		}
		tableRows = append(tableRows, cells)
	}
	return output.Table{Headers: headers, Rows: tableRows}
}

func joinCommaPtr(values *[]string) string {
	if values == nil {
		return ""
	}
	return joinComma(*values)
}
