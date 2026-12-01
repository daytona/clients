// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func init() {
	Register(newRoleCmd)
}

func newRoleCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "role", Short: "Organization roles: list the catalog, manage custom roles", GroupID: GroupManagement}
	cmd.AddCommand(newRoleListCmd(), newRoleGetCmd(), newRoleCreateCmd(), newRoleUpdateCmd(), newRoleDeleteCmd())
	return cmd
}

func newRoleListCmd() *cobra.Command {
	var custom bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List available roles",
		Long: "List the built-in role catalog.\n" +
			"With --custom, list the selected organization's roles instead: the built-in roles, then the organization's custom roles, with each role's KIND. " +
			"JSON and YAML then also carry max_custom_roles, the most custom roles the organization can define. " +
			"--custom needs a `daytona login` session: an API key is refused before any request.\n" +
			"Examples:\n  daytona role list\n  daytona role list --custom",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a := FromContext(cmd.Context())
			if custom {
				if err := refuseStaticCredentialFor(cmd.Context(), a, "role list --custom"); err != nil {
					return err
				}
				return withLoginOnlyHints(a, listOrgRoles(cmd.Context(), cmd))
			}
			mc, err := a.Client(cmd.Context())
			if err != nil {
				return err
			}
			catalog, err := getRawWhole[gen.Role](cmd.Context(), mc, "/roles", nil, "roles")
			if err != nil {
				return err
			}
			return listOutRaw(a.Printer(), catalog, func(items []gen.Role) output.Table {
				rows := make([][]string, 0, len(items))
				for _, item := range items {
					rows = append(rows, []string{item.Id, item.Name, joinComma(item.Permissions), item.Description})
				}
				return output.Table{Headers: []string{"ID", "NAME", "PERMISSIONS", "DESCRIPTION"}, Rows: rows}
			})
		},
	}
	cmd.Flags().BoolVar(&custom, "custom", false, "list the selected organization's roles, built-in and custom (needs a login session)")
	return cmd
}

// orgRoleListOutput is the list envelope plus the organization's custom-role
// limit.
type orgRoleListOutput struct {
	output.List[api.Raw[gen.OrganizationRole]]
	MaxCustomRoles int64 `json:"max_custom_roles"`
}

func listOrgRoles(ctx context.Context, cmd *cobra.Command) error {
	a := FromContext(cmd.Context())
	orgID, err := a.RequireOrg(ctx, pickOrg(a))
	if err != nil {
		return err
	}
	mc, err := a.Client(ctx)
	if err != nil {
		return err
	}
	roles, err := mgmt.ListOrgRoles(ctx, mc, orgID)
	if err != nil {
		return err
	}
	out := orgRoleListOutput{List: wholeList(roles.Roles), MaxCustomRoles: roles.MaxCustomRoles}
	return a.Printer().TableOf(out, orgRoleTable(api.Values(roles.Roles)))
}

func orgRoleTable(items []gen.OrganizationRole) output.Table {
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, []string{item.Id, item.Name, string(item.Kind), joinComma(item.Permissions), item.Description})
	}
	return output.Table{Headers: []string{"ID", "NAME", "KIND", "PERMISSIONS", "DESCRIPTION"}, Rows: rows}
}

func orgRoleKV(r gen.OrganizationRole) [][2]string {
	return [][2]string{
		{"id", r.Id},
		{"name", r.Name},
		{"kind", string(r.Kind)},
		{"description", r.Description},
		{"project_permissions", joinComma(r.ProjectPermissions)},
		{"organization_permissions", joinComma(r.OrganizationPermissions)},
		{"created_at", formatTimePtr(r.CreatedAt)},
		{"updated_at", formatTimePtr(r.UpdatedAt)},
	}
}

func newRoleGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <role>",
		Short: "Show one role of the selected organization",
		Long:  "Show one role of the selected organization, built-in or custom, by id or name.\nExamples:\n  daytona role get developer\n  daytona role get \"Data Science\"",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			ctx := cmd.Context()
			orgID, err := a.RequireOrg(ctx, pickOrg(a))
			if err != nil {
				return err
			}
			mc, err := a.Client(ctx)
			if err != nil {
				return err
			}
			role, err := resolveOrgRole(ctx, mc, orgID, args[0])
			if err != nil {
				return err
			}
			return a.Printer().Object(role, orgRoleKV(role.V))
		},
	}
}

func newRoleCreateCmd() *cobra.Command {
	var name, description, projectCSV, orgCSV string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a custom role in the selected organization",
		Long: "Create a custom role in the selected organization.\n" +
			"--project-permission and --org-permission take the permissions the role grants (repeatable or comma-separated); a role needs at least one. " +
			"Assign the role with `member update --role`, `invite create --role` or `service-account create --role`, by its id or name.\n" +
			"Examples:\n" +
			"  daytona role create --name \"Sandbox operator\" --project-permission read:sandboxes,write:sandboxes\n" +
			"  daytona role create --name Auditor --org-permission read:audit --description \"Reads the audit log\"",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(name) == "" {
				return cerr.Usage("--name is required")
			}
			projectPermissions, orgPermissions, err := rolePermissionFlags(cmd, projectCSV, orgCSV)
			if err != nil {
				return err
			}
			if len(projectPermissions)+len(orgPermissions) == 0 {
				return cerr.Usage("at least one of --project-permission or --org-permission is required")
			}
			a := FromContext(cmd.Context())
			ctx := cmd.Context()
			orgID, err := a.RequireOrg(ctx, pickOrg(a))
			if err != nil {
				return err
			}
			mc, err := a.Client(ctx)
			if err != nil {
				return err
			}
			req := gen.CreateOrganizationRoleRequest{Name: name, ProjectPermissions: projectPermissions, OrganizationPermissions: orgPermissions}
			if cmd.Flags().Changed("description") {
				req.Description = &description
			}
			role, err := mgmt.CreateOrgRole(ctx, mc, orgID, req)
			if err != nil {
				return err
			}
			return a.Printer().Object(role, orgRoleKV(role.V))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "role name, unique in the organization ignoring case (required)")
	cmd.Flags().StringVar(&description, "description", "", "the role's purpose")
	addCSVListFlag(cmd.Flags(), &projectCSV, "project-permission", "project permission the role grants (repeatable or comma-separated)")
	addCSVListFlag(cmd.Flags(), &orgCSV, "org-permission", "organization permission the role grants (repeatable or comma-separated)")
	return cmd
}

// rolePermissionFlags reads --project-permission and --org-permission: an
// unset flag is an empty set (nil means unset to callers that send only the
// changed fields, so both results are non-nil when set), and a flag given
// with nothing in it is a usage error.
func rolePermissionFlags(cmd *cobra.Command, projectCSV, orgCSV string) (project, org []string, err error) {
	project, org = []string{}, []string{}
	if cmd.Flags().Changed("project-permission") {
		if project, err = splitCSV(projectCSV, "--project-permission"); err != nil {
			return nil, nil, err
		}
	}
	if cmd.Flags().Changed("org-permission") {
		if org, err = splitCSV(orgCSV, "--org-permission"); err != nil {
			return nil, nil, err
		}
	}
	return project, org, nil
}

func newRoleUpdateCmd() *cobra.Command {
	var name, description, projectCSV, orgCSV string
	var clearProject, clearOrg, dryRun bool
	cmd := &cobra.Command{
		Use:   "update <role>",
		Short: "Change a custom role of the selected organization",
		Long: "Change a custom role, by id or name. Only the flags given change: --project-permission and --org-permission replace that whole set, " +
			"and --clear-project-permissions / --clear-org-permissions empty it. Every member, invitation and service account holding the role gets the change; " +
			"API keys that would keep a permission the role no longer grants are revoked.\n" +
			"--dry-run shows what the update would affect (members, service accounts and pending invitations holding the role, and the API keys it would revoke) without changing anything.\n" +
			"Examples:\n" +
			"  daytona role update \"Sandbox operator\" --project-permission read:sandboxes --dry-run\n" +
			"  daytona role update \"Sandbox operator\" --name Operators --description \"Runs sandboxes\"",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			if !flags.Changed("name") && !flags.Changed("description") && !flags.Changed("project-permission") && !flags.Changed("org-permission") && !clearProject && !clearOrg {
				return cerr.Usage("nothing to update: pass --name, --description, --project-permission, --org-permission, --clear-project-permissions or --clear-org-permissions")
			}
			if clearProject && flags.Changed("project-permission") {
				return cerr.Usage("--clear-project-permissions and --project-permission both set the project permissions; pass one")
			}
			if clearOrg && flags.Changed("org-permission") {
				return cerr.Usage("--clear-org-permissions and --org-permission both set the organization permissions; pass one")
			}
			if flags.Changed("name") && strings.TrimSpace(name) == "" {
				return cerr.Usage("--name must not be blank")
			}
			project, org, err := rolePermissionFlags(cmd, projectCSV, orgCSV)
			if err != nil {
				return err
			}
			req := gen.UpdateOrganizationRoleRequest{}
			if flags.Changed("name") {
				req.Name = &name
			}
			if flags.Changed("description") {
				req.Description = &description
			}
			if flags.Changed("project-permission") || clearProject {
				req.ProjectPermissions = &project
			}
			if flags.Changed("org-permission") || clearOrg {
				req.OrganizationPermissions = &org
			}
			a := FromContext(cmd.Context())
			ctx := cmd.Context()
			orgID, err := a.RequireOrg(ctx, pickOrg(a))
			if err != nil {
				return err
			}
			mc, err := a.Client(ctx)
			if err != nil {
				return err
			}
			roleID, err := resolveOrgRoleID(ctx, mc, orgID, args[0])
			if err != nil {
				return err
			}
			if dryRun {
				preview, err := mgmt.PreviewOrgRoleUpdate(ctx, mc, orgID, roleID, gen.PreviewOrganizationRoleUpdateRequest(req))
				if err != nil {
					return err
				}
				return a.Printer().Object(preview, [][2]string{
					{"role_id", roleID},
					{"affected_members", strconv.FormatInt(preview.V.AffectedMembers, 10)},
					{"affected_service_accounts", strconv.FormatInt(preview.V.AffectedServiceAccounts, 10)},
					{"pending_invitations", strconv.FormatInt(preview.V.PendingInvitations, 10)},
					{"revoked_api_keys", strconv.FormatInt(preview.V.RevokedApiKeys, 10)},
				})
			}
			updated, err := mgmt.UpdateOrgRole(ctx, mc, orgID, roleID, req)
			if err != nil {
				return err
			}
			return a.Printer().Object(updated, append(orgRoleKV(updated.V.Role), [2]string{"revoked_api_keys", strconv.FormatInt(updated.V.RevokedApiKeys, 10)}))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "new role name")
	cmd.Flags().StringVar(&description, "description", "", "new role purpose")
	addCSVListFlag(cmd.Flags(), &projectCSV, "project-permission", "the complete new set of project permissions (repeatable or comma-separated)")
	addCSVListFlag(cmd.Flags(), &orgCSV, "org-permission", "the complete new set of organization permissions (repeatable or comma-separated)")
	cmd.Flags().BoolVar(&clearProject, "clear-project-permissions", false, "remove every project permission from the role")
	cmd.Flags().BoolVar(&clearOrg, "clear-org-permissions", false, "remove every organization permission from the role")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what the update would affect without changing the role")
	return cmd
}

func newRoleDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <role>",
		Short: "Delete a custom role of the selected organization",
		Long:  "Delete a custom role, by id or name. The server refuses while a member, invitation or service account still holds the role.\nExamples:\n  daytona role delete \"Sandbox operator\" --yes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			ctx := cmd.Context()
			if err := a.PreflightConfirm("delete", "role "+args[0]); err != nil {
				return err
			}
			orgID, err := a.RequireOrg(ctx, pickOrg(a))
			if err != nil {
				return err
			}
			mc, err := a.Client(ctx)
			if err != nil {
				return err
			}
			roleID, err := resolveOrgRoleID(ctx, mc, orgID, args[0])
			if err != nil {
				return err
			}
			if err := a.Confirm("delete", "role "+args[0]); err != nil {
				return err
			}
			if err := mgmt.DeleteOrgRole(ctx, mc, orgID, roleID); err != nil {
				return err
			}
			return printAck(a, "id", roleID, "deleted", "")
		},
	}
}

// resolveOrgRole returns the organization's role named by ref: a UUID is
// read directly, anything else is matched against the role list by id
// (built-in roles' ids are their slugs) and then by name.
func resolveOrgRole(ctx context.Context, mc *mgmtClient, orgID, ref string) (*api.Raw[gen.OrganizationRole], error) {
	if looksLikeRoleUUID(ref) {
		return mgmt.GetOrgRole(ctx, mc, orgID, strings.TrimSpace(ref))
	}
	roles, err := mgmt.ListOrgRoles(ctx, mc, orgID)
	if err != nil {
		return nil, err
	}
	role, matchErr := matchOrgRole(roles.Roles, ref)
	if matchErr != nil {
		if matchErr.ambiguous {
			return nil, cerr.Usage("%s", matchErr.msg).WithHint("pass the role id instead")
		}
		return nil, cerr.New(cerr.ExitNotFound, "%s", matchErr.msg).WithHint("see `daytona role list --custom`")
	}
	return role, nil
}

// resolveOrgRoleID is resolveOrgRole for commands that need only the id: a
// UUID is used as given, with no request.
func resolveOrgRoleID(ctx context.Context, mc *mgmtClient, orgID, ref string) (string, error) {
	if looksLikeRoleUUID(ref) {
		return strings.TrimSpace(ref), nil
	}
	role, err := resolveOrgRole(ctx, mc, orgID, ref)
	if err != nil {
		return "", err
	}
	return role.V.Id, nil
}

// roleMatchError is matchOrgRole's failure: no role, or several; the callers
// give it its exit code and hint.
type roleMatchError struct {
	msg       string
	ambiguous bool
}

// matchOrgRole finds the one role whose id or name is ref: an id match
// first (case-insensitively, as for every id the CLI resolves), then one
// exact name, else one case-insensitive name. A name is compared with its
// whitespace runs collapsed, as the server stores it.
func matchOrgRole(roles []api.Raw[gen.OrganizationRole], ref string) (*api.Raw[gen.OrganizationRole], *roleMatchError) {
	ref = strings.Join(strings.Fields(ref), " ")
	matches := mgmt.ResolveRefMatches(roles, ref,
		func(r api.Raw[gen.OrganizationRole]) string { return r.V.Id },
		func(r api.Raw[gen.OrganizationRole]) []string {
			return []string{strings.Join(strings.Fields(r.V.Name), " ")}
		},
	)
	switch len(matches) {
	case 0:
		return nil, &roleMatchError{msg: "no role " + strconv.Quote(ref) + " in this organization"}
	case 1:
		return &roles[matches[0]], nil
	}
	ids := make([]string, 0, len(matches))
	for _, i := range matches {
		ids = append(ids, roles[i].V.Id)
	}
	return nil, &roleMatchError{msg: "role " + strconv.Quote(ref) + " is ambiguous (" + strings.Join(ids, ", ") + ")", ambiguous: true}
}

func looksLikeRoleUUID(ref string) bool {
	_, err := uuid.Parse(strings.TrimSpace(ref))
	return err == nil
}

// resolveRoleRefs turns the values of a --role flag into role ids: each is a
// role id (a built-in role's slug or a custom role's UUID) or the name of a
// role of the organization. A value is never sent unresolved: only UUIDs pass
// through without a lookup, and the others are matched against the role list,
// read once. When the login may not read the organization's roles (403), the
// built-in catalog (GET /roles) is read instead, so built-in slugs and names
// still resolve; a value it does not know is refused (exit 4), since it may
// name a custom role that only its UUID can reach.
func resolveRoleRefs(ctx context.Context, mc *mgmtClient, orgID string, refs []string) ([]string, error) {
	needLookup := false
	for _, ref := range refs {
		if !looksLikeRoleUUID(ref) {
			needLookup = true
			break
		}
	}
	if !needLookup {
		return refs, nil
	}
	candidates, forbidden, err := roleCandidates(ctx, mc, orgID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, ref := range refs {
		id := strings.TrimSpace(ref)
		if !looksLikeRoleUUID(ref) {
			role, matchErr := matchOrgRole(candidates, ref)
			switch {
			case matchErr != nil && matchErr.ambiguous:
				return nil, cerr.Usage("--role: %s", matchErr.msg).WithHint("pass the role id instead")
			case matchErr != nil && forbidden != nil:
				return nil, cerr.Wrap(cerr.ExitForbidden, forbidden, "--role %q is not a built-in role, and this login may not read the organization's custom roles to resolve it (403)", strings.TrimSpace(ref)).
					WithHint("pass a custom role by its UUID, or use a login with read:organization")
			case matchErr != nil:
				return nil, cerr.Usage("--role: %s", matchErr.msg).WithHint("see `daytona role list --custom`")
			}
			id = role.V.Id
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// roleCandidates is the role list --role values resolve against: the
// organization's roles, or, when reading them is refused (403), the built-in
// catalog with that refusal returned as forbidden. Any other failure is an
// error naming the lookup.
func roleCandidates(ctx context.Context, mc *mgmtClient, orgID string) (roles []api.Raw[gen.OrganizationRole], forbidden error, err error) {
	org, err := mgmt.ListOrgRoles(ctx, mc, orgID)
	if err == nil {
		return org.Roles, nil, nil
	}
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
		return nil, nil, roleLookupError(ctx, err)
	}
	catalog, catalogErr := getRawWhole[gen.Role](ctx, mc, "/roles", nil, "roles")
	if catalogErr != nil {
		if cerr.FromContext(ctx) != nil {
			return nil, nil, catalogErr
		}
		return nil, nil, cerr.Wrap(cerr.ExitCode(catalogErr), catalogErr, "could not read the built-in role catalog to resolve --role (this login may not read the organization's roles): %s", catalogErr.Error()).
			WithHint("retry, or pass every role by its UUID to skip the lookup")
	}
	for _, r := range catalog.Items {
		roles = append(roles, api.Raw[gen.OrganizationRole]{V: gen.OrganizationRole{Id: r.V.Id, Name: r.V.Name}})
	}
	return roles, err, nil
}

func roleLookupError(ctx context.Context, err error) error {
	if cerr.FromContext(ctx) != nil {
		return err
	}
	return cerr.Wrap(cerr.ExitCode(err), err, "could not read the organization's roles to resolve --role: %s", err.Error()).
		WithHint("a --role value other than a UUID is resolved against the organization's roles: retry, or check the selected --org")
}
