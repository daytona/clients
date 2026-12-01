// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

const testOtherCustomRoleID = "99999999-9999-4999-8999-999999999999"

func orgRolesPath(org string) string { return "/orgs/" + org + "/roles" }

func runRole(t *testing.T, f *fakeAPI, args ...string) (string, string, int) {
	t.Helper()
	base := []string{"--api-url", f.srv.URL, "--api-key", testLoginBearer, "--org", testOrgA, "-o", "json"}
	return run(t, cfgDir(t), nil, append(base, args...)...)
}

func TestRoleList_withoutCustomKeepsTheCatalogAndAcceptsAnAPIKey(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", "/roles", 200, map[string]any{"roles": []map[string]any{{"id": "developer", "name": "Developer", "description": "Dev", "permissions": []string{"read:sandboxes"}}}})
	out, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "dtn_static", "-o", "json", "role", "list")
	require.Equal(t, 0, code, errb)
	require.Len(t, mustJSON(t, out)["items"], 1)
	require.NotContains(t, mustJSON(t, out), "max_custom_roles")
	require.Len(t, f.requests, 1)
	require.Equal(t, "/roles", f.requests[0].Path)
}

func TestRoleListCustom_listsTheOrganizationRolesWithTheirKind(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Operators")))
	out, errb, code := runRole(t, f, "role", "list", "--custom")
	require.Equal(t, 0, code, errb)
	got := mustJSON(t, out)
	require.Equal(t, float64(20), got["max_custom_roles"])
	items := got["items"].([]any)
	require.Len(t, items, 6)
	require.Equal(t, "custom", items[5].(map[string]any)["kind"])

	out, errb, code = run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "--org", testOrgA, "-o", "table", "role", "list", "--custom")
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "KIND")
	require.Contains(t, out, "Operators")
}

func TestRoleListCustom_refusesAStaticCredentialBeforeAnyRequest(t *testing.T) {
	f := newFakeAPI(t)
	_, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "dtn_static", "--org", testOrgA, "role", "list", "--custom")
	require.Equal(t, cerr.ExitAuth, code, errb)
	require.Contains(t, errb, "`daytona role list --custom` needs a `daytona login` session")
	require.Empty(t, f.requests)
}

func TestRoleGet_resolvesNamesIdsAndUUIDs(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Data  Science")))
	f.on("GET", orgRolesPath(testOrgA)+"/"+testCustomRoleID, 200, customRoleFixture(testCustomRoleID, "Data Science"))

	out, errb, code := runRole(t, f, "role", "get", "data science")
	require.Equal(t, 0, code, errb)
	require.Equal(t, testCustomRoleID, mustJSON(t, out)["id"])

	out, errb, code = runRole(t, f, "role", "get", "developer")
	require.Equal(t, 0, code, errb)
	require.Equal(t, "built_in", mustJSON(t, out)["kind"])

	before := len(f.requests)
	out, errb, code = runRole(t, f, "role", "get", testCustomRoleID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, testCustomRoleID, mustJSON(t, out)["id"])
	require.Len(t, f.requests, before+1, "a UUID is read directly")

	_, errb, code = runRole(t, f, "role", "get", "nobody")
	require.Equal(t, cerr.ExitNotFound, code, errb)
	require.Contains(t, errb, `no role "nobody" in this organization`)
	require.Contains(t, errb, "daytona role list --custom")
}

func TestRoleGet_ambiguousNameIsAUsageError(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Ops"), customRoleFixture(testOtherCustomRoleID, "OPS")))
	_, errb, code := runRole(t, f, "role", "get", "ops")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "is ambiguous")
	require.Contains(t, errb, testCustomRoleID)
	require.Contains(t, errb, testOtherCustomRoleID)

	out, errb, code := runRole(t, f, "role", "get", "Ops")
	require.Equal(t, 0, code, errb, "an exact name wins over a case-folded one")
	require.Equal(t, testCustomRoleID, mustJSON(t, out)["id"])
}

func TestRoleCreate_sendsBothPermissionSets(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST", orgRolesPath(testOrgA), 201, customRoleFixture(testCustomRoleID, "Operators"))

	out, errb, code := runRole(t, f, "role", "create", "--name", "Operators", "--project-permission", "read:sandboxes", "--project-permission", "write:sandboxes")
	require.Equal(t, 0, code, errb)
	require.Equal(t, testCustomRoleID, mustJSON(t, out)["id"])
	body := findRequest(t, f, http.MethodPost, orgRolesPath(testOrgA)).Body
	require.Equal(t, "Operators", body["name"])
	require.Equal(t, []any{"read:sandboxes", "write:sandboxes"}, body["project_permissions"])
	require.Equal(t, []any{}, body["organization_permissions"], "an unset set is sent empty, never null")
	require.NotContains(t, body, "description")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"role", "create", "--project-permission", "read:sandboxes"}, "--name is required"},
		{[]string{"role", "create", "--name", "x"}, "at least one of --project-permission or --org-permission"},
		{[]string{"role", "create", "--name", "x", "--org-permission", " , "}, "--org-permission is required"},
	} {
		f := newFakeAPI(t)
		_, errb, code := runRole(t, f, tc.args...)
		require.Equal(t, cerr.ExitUsage, code, errb)
		require.Contains(t, errb, tc.want)
		require.Empty(t, f.requests)
	}
}

func TestRoleUpdate_sendsOnlyTheChangedFieldsAndPreviewsWithDryRun(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Operators")))
	f.on("PATCH", orgRolesPath(testOrgA)+"/"+testCustomRoleID, 200, map[string]any{"role": customRoleFixture(testCustomRoleID, "Operators"), "revoked_api_keys": 2})
	f.on("POST", orgRolesPath(testOrgA)+"/"+testCustomRoleID+"/update-preview", 200, map[string]any{"revoked_api_keys": 2, "affected_members": 3, "affected_service_accounts": 1, "pending_invitations": 4})

	out, errb, code := runRole(t, f, "role", "update", "operators", "--org-permission", "read:audit", "--clear-project-permissions", "--dry-run")
	require.Equal(t, 0, code, errb)
	require.Equal(t, float64(3), mustJSON(t, out)["affected_members"])
	preview := findRequest(t, f, http.MethodPost, orgRolesPath(testOrgA)+"/"+testCustomRoleID+"/update-preview").Body
	require.Equal(t, map[string]any{"organization_permissions": []any{"read:audit"}, "project_permissions": []any{}}, preview)
	require.Zero(t, countRequests(f.requests, http.MethodPatch, orgRolesPath(testOrgA)+"/"+testCustomRoleID))

	out, errb, code = runRole(t, f, "role", "update", testCustomRoleID, "--description", "")
	require.Equal(t, 0, code, errb)
	require.Equal(t, float64(2), mustJSON(t, out)["revoked_api_keys"])
	require.Equal(t, map[string]any{"description": ""}, findRequest(t, f, http.MethodPatch, orgRolesPath(testOrgA)+"/"+testCustomRoleID).Body)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"role", "update", "x"}, "nothing to update"},
		{[]string{"role", "update", "x", "--clear-org-permissions", "--org-permission", "read:audit"}, "pass one"},
		{[]string{"role", "update", "x", "--name", " "}, "--name must not be blank"},
	} {
		f := newFakeAPI(t)
		_, errb, code := runRole(t, f, tc.args...)
		require.Equal(t, cerr.ExitUsage, code, errb)
		require.Contains(t, errb, tc.want)
		require.Empty(t, f.requests)
	}
}

func TestRoleDelete_needsYesAndResolvesTheName(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Operators")))
	f.on("DELETE", orgRolesPath(testOrgA)+"/"+testCustomRoleID, 204, "")

	_, errb, code := runRole(t, f, "role", "delete", "Operators")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "--yes")
	require.Empty(t, f.requests)

	out, errb, code := runRole(t, f, "--yes", "role", "delete", "Operators")
	require.Equal(t, 0, code, errb)
	require.True(t, isAck(t, out, "id", testCustomRoleID, "deleted"), out)
	require.Equal(t, 1, countRequests(f.requests, http.MethodDelete, orgRolesPath(testOrgA)+"/"+testCustomRoleID))
}

func TestRoleFlags_acceptCustomRoleNames(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", "/orgs/"+testOrgA+"/members", 200, map[string]any{"members": []map[string]any{organizationMemberFixture(testUserID, "a@example.com", "Alice")}})
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Data Science")))
	f.on("PATCH", "/orgs/"+testOrgA+"/members/"+testUserID, 200, organizationMemberFixture(testUserID, "a@example.com", "Alice"))
	f.on("POST", "/orgs/"+testOrgA+"/invitations", 201, invitationFixture("11111111-1111-1111-1111-111111111111", testOrgA, "new@example.com"))
	f.on("POST", "/orgs/"+testOrgA+"/service-accounts", 201, serviceAccountFixture(testServiceAccountID, testOrgA, "bot"))

	_, errb, code := runRole(t, f, "member", "update", "a@example.com", "--role", "developer,data science", "--role", testCustomRoleID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, []any{"developer", testCustomRoleID}, findRequest(t, f, http.MethodPatch, "/orgs/"+testOrgA+"/members/"+testUserID).Body["roles"], "names map to ids, duplicates collapse")

	_, errb, code = runRole(t, f, "invite", "create", "new@example.com", "--role", "Data Science")
	require.Equal(t, 0, code, errb)
	require.Equal(t, []any{testCustomRoleID}, findRequest(t, f, http.MethodPost, "/orgs/"+testOrgA+"/invitations").Body["roles"])

	_, errb, code = runRole(t, f, "service-account", "create", "bot", "--role", "DATA SCIENCE")
	require.Equal(t, 0, code, errb)
	require.Equal(t, []any{testCustomRoleID}, findRequest(t, f, http.MethodPost, "/orgs/"+testOrgA+"/service-accounts").Body["roles"])

	_, errb, code = runRole(t, f, "member", "update", "a@example.com", "--role", "nope")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, `--role: no role "nope" in this organization`)
}

func TestRoleFlags_ambiguousNameIsRefused(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "ops"), customRoleFixture(testOtherCustomRoleID, "OPS")))
	_, errb, code := runRole(t, f, "invite", "create", "new@example.com", "--role", "Ops")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "is ambiguous")
	require.Contains(t, errb, "pass the role id instead")
	require.Zero(t, countRequests(f.requests, http.MethodPost, "/orgs/"+testOrgA+"/invitations"))
}

// Ids need no lookup, no --role needs none, and a login that may not read the
// role list sends the values as given, as before names were resolved.
func TestRoleFlags_lookUpTheRoleListOnlyWhenNeeded(t *testing.T) {
	invitation := invitationFixture("11111111-1111-1111-1111-111111111111", testOrgA, "new@example.com")
	f := newFakeAPI(t)
	f.on("POST", "/orgs/"+testOrgA+"/invitations", 201, invitation)
	_, errb, code := runRole(t, f, "invite", "create", "new@example.com", "--role", testCustomRoleID)
	require.Equal(t, 0, code, errb)
	_, errb, code = runRole(t, f, "invite", "create", "new@example.com")
	require.Equal(t, 0, code, errb)
	require.Zero(t, countRequests(f.requests, http.MethodGet, orgRolesPath(testOrgA)))

}

// When the login may not read the organization's roles (403), built-in
// slugs and names resolve from the catalog, and any other value is refused:
// a name is never sent unresolved.
func TestRoleFlags_aForbiddenRoleListFallsBackToTheBuiltInCatalog(t *testing.T) {
	invitation := invitationFixture("11111111-1111-1111-1111-111111111111", testOrgA, "new@example.com")
	f := newFakeAPI(t)
	f.on("POST", "/orgs/"+testOrgA+"/invitations", 201, invitation)
	f.on("GET", orgRolesPath(testOrgA), 403, map[string]any{"code": "FORBIDDEN", "message": "missing read:organization", "source": "DAYTONA_API"})
	f.on("GET", "/roles", 200, map[string]any{"roles": []map[string]any{{"id": "developer", "name": "Developer", "description": "Dev", "permissions": []string{"read:sandboxes"}}}})

	_, errb, code := runRole(t, f, "invite", "create", "new@example.com", "--role", "Developer", "--role", testCustomRoleID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, []any{"developer", testCustomRoleID}, findRequest(t, f, http.MethodPost, "/orgs/"+testOrgA+"/invitations").Body["roles"])

	posts := countRequests(f.requests, http.MethodPost, "/orgs/"+testOrgA+"/invitations")
	_, errb, code = runRole(t, f, "invite", "create", "new@example.com", "--role", "Data Science")
	require.Equal(t, cerr.ExitForbidden, code, errb)
	require.Contains(t, errb, `--role "Data Science" is not a built-in role`)
	require.Contains(t, errb, "pass a custom role by its UUID")
	require.Equal(t, posts, countRequests(f.requests, http.MethodPost, "/orgs/"+testOrgA+"/invitations"), "no write is sent")
}

func TestServiceAccountUpdate_acceptsACustomRoleName(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 200, orgRolesFixture(customRoleFixture(testCustomRoleID, "Data Science")))
	f.on("PATCH", "/orgs/"+testOrgA+"/service-accounts/"+testServiceAccountID, 200, serviceAccountFixture(testServiceAccountID, testOrgA, "bot"))
	_, errb, code := runRole(t, f, "service-account", "update", testServiceAccountID, "--role", "data science")
	require.Equal(t, 0, code, errb)
	require.Equal(t, []any{testCustomRoleID}, findRequest(t, f, http.MethodPatch, "/orgs/"+testOrgA+"/service-accounts/"+testServiceAccountID).Body["roles"])
}

// A failed read of the role list stops the change and says what the read
// was for, keeping the server's status.
func TestRoleFlags_aFailedRoleListReadNamesTheLookup(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", "/orgs/"+testOrgA+"/members", 200, map[string]any{"members": []map[string]any{organizationMemberFixture(testUserID, "a@example.com", "Alice")}})
	f.on("GET", orgRolesPath(testOrgA), 404, map[string]any{"code": "NOT_FOUND", "message": "organization not found", "source": "DAYTONA_API"})
	_, errb, code := runRole(t, f, "member", "update", "a@example.com", "--role", "developer")
	require.Equal(t, cerr.ExitNotFound, code, errb)
	require.Contains(t, errb, "could not read the organization's roles to resolve --role")
	require.Contains(t, errb, "check the selected --org")
	require.NotContains(t, errb, "a resource in another project")
	require.Zero(t, countRequests(f.requests, http.MethodPatch, "/orgs/"+testOrgA+"/members/"+testUserID))
}

// When the organization's roles are refused (403) and the built-in catalog
// read then fails too, the error names the catalog read, not --org.
func TestRoleFlags_aFailedCatalogFallbackNamesTheCatalog(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRolesPath(testOrgA), 403, map[string]any{"code": "FORBIDDEN", "message": "missing read:organization", "source": "DAYTONA_API"})
	f.on("GET", "/roles", 503, map[string]any{"code": "SERVICE_UNAVAILABLE", "message": "try again", "source": "DAYTONA_API"})
	_, errb, code := runRole(t, f, "invite", "create", "new@example.com", "--role", "developer")
	require.NotZero(t, code, errb)
	require.Contains(t, errb, "could not read the built-in role catalog to resolve --role")
	require.Contains(t, errb, "GET /roles")
	require.NotContains(t, errb, "check the selected --org")
	require.Zero(t, countRequests(f.requests, http.MethodPost, "/orgs/"+testOrgA+"/invitations"))
}
