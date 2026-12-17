// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

const (
	testOrgKeyID    = "33333333-3333-3333-3333-333333333333"
	testOrgKeySAID  = "44444444-4444-4444-4444-444444444444"
	testOrgKeysPath = "/orgs/" + testOrgP + "/api-keys"
)

func projectPermissionCatalogFixture() map[string]any {
	return map[string]any{"permissions": []map[string]any{
		{"id": "read:sandboxes", "name": "View sandboxes", "category": "Sandboxes"},
		{"id": "write:sandboxes", "name": "Create and change sandboxes", "category": "Sandboxes"},
	}}
}

func serviceAccountOrgKeyFixture(token bool) map[string]any {
	key := map[string]any{
		"id": testOrgKeyID, "name": "provisioner", "org_id": testOrgP, "created_at": "2026-09-01T00:00:00Z",
		"key_prefix": "dtno_abc", "org_permissions": []string{"write:projects"}, "expires_at": "2027-06-01T00:00:00Z",
		"service_account_id": testOrgKeySAID, "assignable_project_permissions": []string{"read:sandboxes", "write:sandboxes"},
		"minted_key_count": 2,
	}
	if token {
		key["token"] = "dtno_token"
	}
	return key
}

func personOrgKeyFixture() map[string]any {
	return map[string]any{"id": "55555555-5555-5555-5555-555555555555", "name": "audit", "org_id": testOrgP, "created_at": "2026-09-01T00:00:00Z", "org_permissions": []string{"read:audit"}}
}

func orgKeyAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := newFakeAPI(t)
	f.on("GET", "/orgs/"+testOrgP+"/service-accounts", 200, map[string]any{"service_accounts": []map[string]any{serviceAccountFixture(testOrgKeySAID, testOrgP, "provisioner")}})
	f.on("GET", "/permissions", 200, projectPermissionCatalogFixture())
	f.on("POST", testOrgKeysPath, 201, serviceAccountOrgKeyFixture(true))
	return f
}

func TestOrgKeyMint_serviceAccountKeySendsOwnerLimitsAndExpiry(t *testing.T) {
	f := orgKeyAPI(t)
	expiry := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	out, errb, code := runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "mint", "--name", "provisioner", "--permission", "write:projects",
		"--service-account", "provisioner", "--assignable-project-permissions", "read:sandboxes", "--assignable-project-permissions", "write:sandboxes",
		"--expires-at", expiry.Format(time.RFC3339))
	require.Equal(t, 0, code, errb)
	require.Equal(t, "dtno_token", mustJSON(t, out)["token"])
	require.Equal(t, "scope=project", findRequest(t, f, http.MethodGet, "/permissions").Query)
	body := findRequest(t, f, http.MethodPost, testOrgKeysPath).Body
	require.Equal(t, testOrgKeySAID, body["service_account_id"])
	require.Equal(t, []any{"read:sandboxes", "write:sandboxes"}, body["assignable_project_permissions"])
	require.Equal(t, expiry.Format(time.RFC3339), body["expires_at"])
	require.Equal(t, []any{"write:projects"}, body["org_permissions"])
}

func TestOrgKeyMint_tableShowsServiceAccountRows(t *testing.T) {
	f := orgKeyAPI(t)
	out, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "-o", "table", "--org", testOrgP, "org-key", "mint",
		"--name", "provisioner", "--permission", "write:projects", "--service-account", testOrgKeySAID,
		"--assignable-project-permissions", "read:sandboxes,write:sandboxes", "--expires", "720h")
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "Token (shown once): dtno_token")
	require.Regexp(t, `service_account_id\s+`+testOrgKeySAID, out)
	require.Regexp(t, `assignable_project_permissions\s+read:sandboxes,write:sandboxes`, out)
}

func TestOrgKeyMint_personKeySendsNoServiceAccountFields(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST", testOrgKeysPath, 201, map[string]any{"id": testOrgKeyID, "name": "audit", "org_id": testOrgP, "created_at": "2026-09-01T00:00:00Z", "token": "dtno_token", "org_permissions": []string{"read:audit"}})
	_, errb, code := runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "mint", "--name", "audit", "--permission", "read:audit", "--expires-at", "720h")
	require.Equal(t, 0, code, errb)
	body := findRequest(t, f, http.MethodPost, testOrgKeysPath).Body
	require.NotContains(t, body, "service_account_id")
	require.NotContains(t, body, "assignable_project_permissions")
	require.NotNil(t, body["expires_at"])
	for _, r := range f.requests {
		require.NotEqual(t, "/permissions", r.Path)
	}
}

// The API's own rules for a key a service account owns are checked before
// any request: the limits and an expiry come with the owner, and the limits
// need an owner.
func TestOrgKeyMint_localChecksBeforeAnyRequest(t *testing.T) {
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--service-account", "provisioner", "--expires", "720h"}, "--assignable-project-permissions is required with --service-account"},
		{[]string{"--service-account", "provisioner", "--assignable-project-permissions", "read:sandboxes"}, "must expire"},
		{[]string{"--service-account", "provisioner", "--assignable-project-permissions", " , ", "--expires", "720h"}, "--assignable-project-permissions is required"},
		{[]string{"--assignable-project-permissions", "read:sandboxes"}, "--assignable-project-permissions applies only with --service-account"},
		{[]string{"--service-account", " ", "--assignable-project-permissions", "read:sandboxes", "--expires", "720h"}, "--service-account must not be empty"},
		{[]string{"--expires", "720h", "--expires-at", future}, "--expires and --expires-at both set the expiry"},
		{[]string{"--expires-at", "2020-01-01T00:00:00Z"}, "--expires-at must be in the future"},
		{[]string{"--expires-at", "next week"}, "--expires-at must be a duration or RFC3339 timestamp"},
	} {
		f := newFakeAPI(t)
		args := append([]string{"--org", testOrgP, "org-key", "mint", "--name", "provisioner", "--permission", "write:projects"}, tc.args...)
		_, errb, code := runMgmt(t, f, cfgDir(t), args...)
		require.Equal(t, cerr.ExitUsage, code, "%v: %s", tc.args, errb)
		require.Contains(t, errb, tc.want, tc.args)
		require.Empty(t, f.requests, tc.args)
	}
}

func TestOrgKeyMint_unknownAssignablePermissionIsRefusedBeforeTheCreate(t *testing.T) {
	f := orgKeyAPI(t)
	_, errb, code := runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "mint", "--name", "provisioner", "--permission", "write:projects",
		"--service-account", "provisioner", "--assignable-project-permissions", "read:sandboxes,read:billing,bogus", "--expires", "720h")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "unknown project permission: read:billing, bogus")
	for _, r := range f.requests {
		require.False(t, r.Method == http.MethodPost, "sent %s %s", r.Method, r.Path)
	}
}

// When the permission catalog is unavailable, the API checks the
// permissions instead; a refused catalog read is the command's error.
func TestOrgKeyMint_unavailableCatalogLeavesTheCheckToTheAPI(t *testing.T) {
	for _, tc := range []struct {
		status  int
		code    string
		created bool
	}{
		{500, "INTERNAL_ERROR", true},
		{400, "BAD_REQUEST", true},
		{404, "NOT_FOUND", true},
		{429, "RATE_LIMITED", true},
		{401, "UNAUTHORIZED", false},
	} {
		f := newFakeAPI(t)
		f.on("GET", "/orgs/"+testOrgP+"/service-accounts", 200, map[string]any{"service_accounts": []map[string]any{serviceAccountFixture(testOrgKeySAID, testOrgP, "provisioner")}})
		f.handle("GET", "/permissions", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"code":"` + tc.code + `","message":"refused","source":"DAYTONA_API"}`))
		})
		f.on("POST", testOrgKeysPath, 201, serviceAccountOrgKeyFixture(true))
		_, errb, code := runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "mint", "--name", "provisioner", "--permission", "write:projects",
			"--service-account", "provisioner", "--assignable-project-permissions", "read:sandboxes", "--expires", "720h")
		posted := false
		for _, r := range f.requests {
			posted = posted || (r.Method == http.MethodPost && r.Path == testOrgKeysPath)
		}
		require.Equal(t, tc.created, posted, "%d: %s", tc.status, errb)
		if tc.created {
			require.Equal(t, 0, code, "%d: %s", tc.status, errb)
		} else {
			require.Equal(t, cerr.ExitAuth, code, "%d: %s", tc.status, errb)
		}
	}
}

func TestOrgKeyRevoke_revokeMintedKeys(t *testing.T) {
	f := newFakeAPI(t)
	f.on("DELETE", testOrgKeysPath+"/"+testOrgKeyID, 204, "")
	out, errb, code := runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "revoke", testOrgKeyID, "--revoke-minted-keys", "--yes")
	require.Equal(t, 0, code, errb)
	require.True(t, isAck(t, out, "id", testOrgKeyID, "revoked"), out)
	require.Equal(t, "revoke_minted_keys=true", findRequest(t, f, http.MethodDelete, testOrgKeysPath+"/"+testOrgKeyID).Query)

	_, errb, code = runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "revoke", testOrgKeyID, "--yes")
	require.Equal(t, 0, code, errb)
	require.Empty(t, findRequest(t, f, http.MethodDelete, testOrgKeysPath+"/"+testOrgKeyID).Query)

	_, errb, code = runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "revoke", testOrgKeyID, "--revoke-minted-keys")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "every active project API key it created")
}

func TestOrgKeyRevoke_revokeMintedKeysOnAPersonKeyShowsTheAPIError(t *testing.T) {
	f := newFakeAPI(t)
	f.on("DELETE", testOrgKeysPath+"/"+testOrgKeyID, 400, map[string]any{"code": "BAD_REQUEST", "message": "revoke_minted_keys applies only to a service account key", "source": "DAYTONA_API"})
	_, errb, code := runMgmt(t, f, cfgDir(t), "--org", testOrgP, "org-key", "revoke", testOrgKeyID, "--revoke-minted-keys", "--yes")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "revoke_minted_keys applies only to a service account key")
}

func TestOrgKeyListAndGet_serviceAccountFields(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", testOrgKeysPath, 200, map[string]any{"organization_api_keys": []map[string]any{serviceAccountOrgKeyFixture(false), personOrgKeyFixture()}})
	f.on("GET", testOrgKeysPath+"/"+testOrgKeyID, 200, serviceAccountOrgKeyFixture(false))
	d := cfgDir(t)

	out, errb, code := runMgmt(t, f, d, "--org", testOrgP, "org-key", "list")
	require.Equal(t, 0, code, errb)
	items := mustJSON(t, out)["items"].([]any)
	require.Equal(t, float64(2), items[0].(map[string]any)["minted_key_count"])
	require.NotContains(t, items[1].(map[string]any), "service_account_id")

	out, errb, code = run(t, d, nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "-o", "table", "--org", testOrgP, "org-key", "list")
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "SERVICE_ACCOUNT")
	require.Contains(t, out, "MINTED_KEYS")
	require.Regexp(t, testOrgKeySAID+`\s+read:sandboxes,write:sandboxes\s+2`, out)

	out, errb, code = runMgmt(t, f, d, "--org", testOrgP, "org-key", "get", testOrgKeyID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, testOrgKeySAID, mustJSON(t, out)["service_account_id"])

	out, errb, code = run(t, d, nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "-o", "table", "--org", testOrgP, "org-key", "get", testOrgKeyID)
	require.Equal(t, 0, code, errb)
	require.Regexp(t, `service_account_id\s+`+testOrgKeySAID, out)
	require.Regexp(t, `assignable_project_permissions\s+read:sandboxes,write:sandboxes`, out)
	require.Regexp(t, `minted_key_count\s+2`, out)
}

// An API that does not report the service-account fields (or a key a
// person owns) prints the list and detail as before, with no empty columns.
func TestOrgKeyListAndGet_withoutServiceAccountFieldsOmitThem(t *testing.T) {
	f := newFakeAPI(t)
	person := personOrgKeyFixture()
	f.on("GET", testOrgKeysPath, 200, map[string]any{"organization_api_keys": []map[string]any{person}})
	f.on("GET", testOrgKeysPath+"/"+person["id"].(string), 200, person)
	d := cfgDir(t)

	out, errb, code := run(t, d, nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "-o", "table", "--org", testOrgP, "org-key", "list")
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "REVOKED_AT")
	require.NotContains(t, out, "SERVICE_ACCOUNT")
	require.NotContains(t, out, "MINTED_KEYS")

	out, errb, code = run(t, d, nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "-o", "table", "--org", testOrgP, "org-key", "get", person["id"].(string))
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "read:audit")
	require.NotContains(t, out, "service_account_id")
	require.NotContains(t, out, "minted_key_count")
}

// An organization API key a service account owns can create projects and
// manage project API keys, so those commands send it instead of refusing it.
func TestServiceAccountOrgKeyDrivesProjectAndKeyCommands(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST", "/orgs/"+testOrgP+"/projects", 201, map[string]any{"id": testProjP1, "org_id": testOrgP, "name": "ci", "default": false, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})
	f.on("POST", "/projects/"+testProjP1+"/api-keys", 201, apiKeyFixture("8", testProjP1, "dtn_minted", []string{"read:sandboxes"}))
	f.on("GET", "/projects/"+testProjP1+"/api-keys", 200, map[string]any{"project_api_keys": []map[string]any{}})
	f.on("DELETE", "/projects/"+testProjP1+"/api-keys/"+testOrgKeyID, 204, "")
	base := []string{"--api-url", f.srv.URL, "--api-key", "dtno_provisioning", "-o", "json", "--org", testOrgP, "--project", testProjP1, "--yes"}
	for _, args := range [][]string{
		{"project", "create", "ci"},
		{"key", "mint", "--name", "ci", "--permission", "read:sandboxes"},
		{"key", "list"},
		{"key", "revoke", testOrgKeyID},
	} {
		_, errb, code := run(t, cfgDir(t), nil, append(append([]string{}, base...), args...)...)
		require.Equal(t, 0, code, "%v: %s", args, errb)
	}
	for _, r := range f.requests {
		require.Equal(t, "Bearer dtno_provisioning", r.Auth, "%s %s", r.Method, r.Path)
	}
	require.Len(t, f.requests, 4)
}

// A 401 for a static API key on those commands (a project API key, or an
// organization API key that is invalid, revoked or expired) gets a hint
// naming what they take. The API's 403 for an organization API key no
// service account owns keeps the API's message, and a login session's 401
// (a saved login, or its access token passed as --api-key) keeps the
// generic hint.
func TestOrgKeyCommands401HintNamesWhatTheyTake(t *testing.T) {
	f := newFakeAPI(t)
	unauthorized := map[string]any{"code": "UNAUTHORIZED", "message": "unauthorized", "source": "DAYTONA_API"}
	f.on("GET", "/projects/"+testProjP1+"/api-keys", 401, unauthorized)
	f.on("GET", "/orgs/"+testOrgP+"/projects", 401, unauthorized)
	for _, args := range [][]string{{"--project", testProjP1, "key", "list"}, {"project", "list"}} {
		_, errb, code := run(t, cfgDir(t), nil, append([]string{"--api-url", f.srv.URL, "--api-key", "dtn_project", "--org", testOrgP}, args...)...)
		require.Equal(t, cerr.ExitAuth, code, errb)
		require.Contains(t, errb, orgKeyRejectedHint, args)
	}

	// A login's access token passed as --api-key: sent, refused, generic hint.
	sent := len(f.requests)
	_, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "--org", testOrgP, "project", "list")
	require.Equal(t, cerr.ExitAuth, code, errb)
	require.Greater(t, len(f.requests), sent, "the request must reach the API")
	require.NotContains(t, errb, orgKeyRejectedHint)

	// A saved login session: sent, refused, generic hint.
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	sent = len(f.requests)
	_, errb, code = run(t, d, nil, "--api-url", f.srv.URL, "--org", testOrgP, "project", "list")
	require.Equal(t, cerr.ExitAuth, code, errb)
	require.Greater(t, len(f.requests), sent, "the request must reach the API")
	require.Equal(t, "Bearer jwt", f.requests[len(f.requests)-1].Auth)
	require.NotContains(t, errb, orgKeyRejectedHint)

	require.False(t, takesOrgKeyOnly(mustFind(t, "project", "delete")))
	require.True(t, takesOrgKeyOnly(mustFind(t, "key", "revoke")))
}

func TestOrgKeyCommands403KeepsTheAPIMessage(t *testing.T) {
	f := newFakeAPI(t)
	const refusal = "this route accepts only an organization API key owned by a service account"
	f.on("GET", "/orgs/"+testOrgP+"/projects", 403, map[string]any{"code": "FORBIDDEN", "message": refusal, "source": "DAYTONA_API"})
	_, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "dtno_person", "--org", testOrgP, "project", "list")
	require.Equal(t, cerr.ExitForbidden, code, errb)
	require.Contains(t, errb, refusal)
	require.NotContains(t, errb, orgKeyRejectedHint)
}

func mustFind(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	c, _, err := NewRoot(io.Discard, io.Discard).Find(args)
	require.NoError(t, err)
	return c
}

// The service account lookup admits only a login session, so a static API
// key with --service-account is refused before any request; a login's
// access token passed as --api-key still resolves it.
func TestKeyMint_serviceAccountNeedsALoginSession(t *testing.T) {
	f := newFakeAPI(t)
	_, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "dtno_provisioning", "--org", testOrgP, "--project", testProjP1,
		"key", "mint", "--name", "ci", "--permission", "read:sandboxes", "--service-account", "bot")
	require.Equal(t, cerr.ExitAuth, code, errb)
	require.Contains(t, errb, "--service-account needs a `daytona login` session")
	require.Empty(t, f.requests)
}

// `project use` with an API key and no saved profile says where the
// selection would be saved, instead of "not logged in" after its lookup
// succeeded.
func TestProjectUse_staticKeyWithoutAProfile(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", "/orgs/"+testOrgP+"/projects", 200, projectsFixture(testOrgP, "default", "ci"))
	_, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "dtno_provisioning", "--org", testOrgP, "project", "use", "ci")
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "saves the selection in a profile")
	require.Contains(t, errb, "daytona login --token")
	require.NotContains(t, errb, "not logged in")
}

// A login's access token passed as --api-key with no profile keeps the
// "not logged in" error, whose fix is `daytona login`.
func TestProjectUse_loginBearerWithoutAProfile(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", "/orgs/"+testOrgP+"/projects", 200, projectsFixture(testOrgP, "default", "ci"))
	_, errb, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", testLoginBearer, "--org", testOrgP, "project", "use", "ci")
	require.Equal(t, cerr.ExitAuth, code, errb)
	require.Contains(t, errb, "not logged in")
	require.NotContains(t, errb, "daytona login --token")
}
