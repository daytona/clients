// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"slices"
	"strings"
)

func organizationFixture(id, name string, personal bool) map[string]any {
	return map[string]any{
		"id": id, "name": name, "personal": personal, "suspended": false,
		"preview_warning_disabled": false, "budget_stop_grace_seconds": 3600,
		"from_v0": false, "v0_membership_sync_enabled": false, "sso_linked": false, "sso_organization_id": nil,
		"max_sandbox_timeout_seconds": nil,
		"created_at":                  "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	}
}

func organizationMemberFixture(userID, email, name string) map[string]any {
	return map[string]any{
		"user_id": userID, "email": email, "name": name, "roles": []string{"developer"},
		"joined_at": "2026-09-01T00:00:00Z", "org_permissions": []string{"read:organization"},
		"assignable_project_permissions": []string{"read:sandboxes"},
	}
}

// builtInRoleFixture and customRoleFixture are OrganizationRole objects.
func builtInRoleFixture(id, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "description": name + " role", "kind": "built_in",
		"project_permissions": []string{"read:sandboxes"}, "organization_permissions": []string{}, "permissions": []string{"read:sandboxes"},
		"created_at": nil, "updated_at": nil,
	}
}

func customRoleFixture(id, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "description": "", "kind": "custom",
		"project_permissions": []string{"read:sandboxes", "write:sandboxes"}, "organization_permissions": []string{"read:audit"},
		"permissions": []string{"read:sandboxes", "write:sandboxes", "read:audit"},
		"created_at":  "2026-09-01T00:00:00Z", "updated_at": "2026-09-02T00:00:00Z",
	}
}

// orgRolesFixture is GET /orgs/{org_id}/roles with the built-in roles the
// tests name, then the given custom roles by name, as the API orders them.
func orgRolesFixture(custom ...map[string]any) map[string]any {
	custom = slices.Clone(custom)
	slices.SortStableFunc(custom, func(a, b map[string]any) int { return strings.Compare(a["name"].(string), b["name"].(string)) })
	roles := []map[string]any{}
	for _, id := range []string{"admin", "maintainer", "developer", "auditor", "billing"} {
		roles = append(roles, builtInRoleFixture(id, strings.ToUpper(id[:1])+id[1:]))
	}
	return map[string]any{"roles": append(roles, custom...), "max_custom_roles": 20}
}

func serviceAccountFixture(id, orgID, name string) map[string]any {
	return map[string]any{
		"id": id, "org_id": orgID, "name": name, "roles": []string{"developer"},
		"org_permissions": []string{"write:sandboxes"}, "live_key_count": 0,
		"created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	}
}

func archivedServiceAccountFixture(id, orgID, name string) map[string]any {
	account := serviceAccountFixture(id, orgID, name)
	account["archived_at"] = "2026-09-02T00:00:00Z"
	return account
}

func invitationFixture(id, orgID, email string) map[string]any {
	return map[string]any{
		"id": id, "org_id": orgID, "email": email, "roles": []string{"developer"},
		"status": "pending", "created_at": "2026-09-01T00:00:00Z", "expires_at": "2026-10-20T00:00:00Z",
	}
}

func invitationWithAcceptURLFixture(acceptURL string) map[string]any {
	invitation := invitationFixture("11111111-1111-1111-1111-111111111111", testOrgP, "new@example.com")
	invitation["accept_url"] = acceptURL
	return invitation
}
