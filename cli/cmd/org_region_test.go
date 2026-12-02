// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/spf13/cobra"
)

const (
	testOrgRegionID  = "reg-factory-1"
	testRunnerID     = "runner-1"
	testRegTokenID   = "44444444-4444-4444-8444-444444444444"
	testProxyTokenID = "55555555-5555-4555-8555-555555555555"
	testTokenSecret  = "region-secret-value-not-a-real-token" // gitleaks:allow
)

func orgRegionPath(parts ...string) string {
	return "/orgs/" + testOrgA + "/regions" + strings.Join(append([]string{""}, parts...), "/")
}

func orgRegionFixture() map[string]any {
	return map[string]any{
		"id": testOrgRegionID, "name": "factory-1", "parent_region_id": "us", "status": "active",
		"sandbox_cidr": "10.213.0.0/16", "subnet_prefix_length": 24, "runner_count": 2,
		"toolbox_proxy_url": nil, "preview_domain": "preview.example.com",
		"created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-02T00:00:00Z",
	}
}

func registrationTokenFixture() map[string]any {
	return map[string]any{
		"id": testRegTokenID, "region_id": testOrgRegionID, "name": "rack-1", "expires_at": "2026-12-08T00:00:00Z",
		"max_uses": 10, "uses": 1, "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
	}
}

func proxyTokenFixture() map[string]any {
	return map[string]any{
		"id": testProxyTokenID, "region_id": testOrgRegionID, "name": "edge", "expires_at": nil, "last_used_at": nil, "rotated_from": nil,
		"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
	}
}

func regionRunnerFixture(adminState string) map[string]any {
	return map[string]any{
		"id": testRunnerID, "region_id": testOrgRegionID, "node_name": "node-a", "status": "online", "admin_state": adminState,
		"sandbox_count": 3, "billed_cores": 8, "version": "1.2.3", "last_seen_at": "2026-12-01T00:00:00Z",
		"enrolled_at": "2026-11-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
	}
}

func withSecret(m map[string]any) map[string]any {
	out := map[string]any{"token": testTokenSecret}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// runOrgRegion runs with a static API key: the organization-region routes
// admit an organization API key, so these commands are not login-only.
func runOrgRegion(t *testing.T, f *fakeAPI, format string, args ...string) (string, string, int) {
	t.Helper()
	base := []string{"--api-url", f.srv.URL, "--api-key", "dtno_static", "--org", testOrgA, "-o", format, "org", "region"}
	return run(t, cfgDir(t), nil, append(base, args...)...)
}

func TestOrgRegion_listGetInstallationAcceptAnAPIKey(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRegionPath(), 200, map[string]any{"regions": []map[string]any{orgRegionFixture()}, "next_cursor": "c2"})
	f.on("GET", orgRegionPath(testOrgRegionID), 200, orgRegionFixture())
	f.on("GET", orgRegionPath(testOrgRegionID, "installation"), 200, map[string]any{"region_id": testOrgRegionID, "chart": "oci://charts.example.com/runner", "chart_version": nil})

	out, errb, code := runOrgRegion(t, f, "json", "list", "--limit", "5")
	require.Equal(t, 0, code, errb)
	require.Equal(t, "c2", mustJSON(t, out)["next_cursor"])
	require.Equal(t, "limit=5", f.requests[0].Query)
	require.Equal(t, "Bearer dtno_static", f.requests[0].Auth)

	out, errb, code = runOrgRegion(t, f, "table", "list")
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "SANDBOX_CIDR")
	require.Contains(t, out, "factory-1")

	out, errb, code = runOrgRegion(t, f, "json", "get", testOrgRegionID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, "preview.example.com", mustJSON(t, out)["preview_domain"])

	out, errb, code = runOrgRegion(t, f, "json", "installation", testOrgRegionID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, "oci://charts.example.com/runner", mustJSON(t, out)["chart"])
}

func TestOrgRegionCreate_sendsOnlyTheGivenFields(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST", orgRegionPath(), 201, orgRegionFixture())
	_, errb, code := runOrgRegion(t, f, "json", "create", "--name", "factory-1", "--parent", "us")
	require.Equal(t, 0, code, errb)
	require.Equal(t, map[string]any{"name": "factory-1", "parent_region_id": "us"}, f.requests[0].Body)

	_, errb, code = runOrgRegion(t, f, "json", "create", "--name", "lab", "--parent", "eu", "--sandbox-cidr", "10.40.0.0/16", "--subnet-prefix-length", "26")
	require.Equal(t, 0, code, errb)
	require.Equal(t, map[string]any{"name": "lab", "parent_region_id": "eu", "sandbox_cidr": "10.40.0.0/16", "subnet_prefix_length": float64(26)}, f.requests[1].Body)

	for _, args := range [][]string{{"create", "--parent", "us"}, {"create", "--name", "x"}, {"create", "--name", "x", "--parent", "us", "--sandbox-cidr", " "}} {
		f := newFakeAPI(t)
		_, errb, code := runOrgRegion(t, f, "json", args...)
		require.Equal(t, cerr.ExitUsage, code, errb)
		require.Empty(t, f.requests)
	}
}

func TestOrgRegionUpdate_clearsWithAnExplicitNull(t *testing.T) {
	f := newFakeAPI(t)
	f.on("PATCH", orgRegionPath(testOrgRegionID), 200, orgRegionFixture())
	_, errb, code := runOrgRegion(t, f, "json", "update", testOrgRegionID, "--toolbox-proxy-url", "https://proxy.example.com", "--clear-preview-domain")
	require.Equal(t, 0, code, errb)
	body := f.requests[0].Body
	require.Equal(t, "https://proxy.example.com", body["toolbox_proxy_url"])
	value, present := body["preview_domain"]
	require.True(t, present, "a cleared field is sent as null, not left out")
	require.Nil(t, value)
	require.NotContains(t, body, "name")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"update", testOrgRegionID}, "nothing to update"},
		{[]string{"update", testOrgRegionID, "--preview-domain", "a.example.com", "--clear-preview-domain"}, "pass one"},
		{[]string{"update", testOrgRegionID, "--toolbox-proxy-url", ""}, "use --clear-toolbox-proxy-url"},
	} {
		f := newFakeAPI(t)
		_, errb, code := runOrgRegion(t, f, "json", tc.args...)
		require.Equal(t, cerr.ExitUsage, code, errb)
		require.Contains(t, errb, tc.want)
		require.Empty(t, f.requests)
	}
}

func TestOrgRegionDeletes_needYes(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		path  string
		ackID string
	}{
		{[]string{"delete", testOrgRegionID}, orgRegionPath(testOrgRegionID), testOrgRegionID},
		{[]string{"registration-token", "delete", testOrgRegionID, testRegTokenID}, orgRegionPath(testOrgRegionID, "registration-tokens", testRegTokenID), testRegTokenID},
		{[]string{"proxy-token", "delete", testOrgRegionID, testProxyTokenID}, orgRegionPath(testOrgRegionID, "proxy-tokens", testProxyTokenID), testProxyTokenID},
		{[]string{"runner", "delete", testOrgRegionID, testRunnerID}, orgRegionPath(testOrgRegionID, "runners", testRunnerID), testRunnerID},
	} {
		f := newFakeAPI(t)
		f.on("DELETE", tc.path, 204, "")
		_, errb, code := runOrgRegion(t, f, "json", tc.args...)
		require.Equal(t, cerr.ExitUsage, code, "%v: %s", tc.args, errb)
		require.Contains(t, errb, "--yes")
		require.Empty(t, f.requests)

		out, errb, code := runOrgRegion(t, f, "json", append(tc.args, "--yes")...)
		require.Equal(t, 0, code, "%v: %s", tc.args, errb)
		require.True(t, isAck(t, out, "id", tc.ackID, "deleted"), out)
		require.Equal(t, 1, countRequests(f.requests, http.MethodDelete, tc.path))
	}
}

func TestRegistrationToken_secretOnlyOnCreate(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST", orgRegionPath(testOrgRegionID, "registration-tokens"), 201, withSecret(registrationTokenFixture()))
	f.on("GET", orgRegionPath(testOrgRegionID, "registration-tokens"), 200, map[string]any{"registration_tokens": []map[string]any{withSecret(registrationTokenFixture())}})

	out, errb, code := runOrgRegion(t, f, "table", "registration-token", "create", testOrgRegionID, "--name", "rack-1", "--expires-in", "24h", "--max-uses", "10")
	require.Equal(t, 0, code, errb)
	require.Equal(t, 1, strings.Count(out, testTokenSecret), out)
	require.Contains(t, out, "Token (shown once): "+testTokenSecret)
	require.Equal(t, map[string]any{"name": "rack-1", "expires_in_seconds": float64(86400), "max_uses": float64(10)}, f.requests[0].Body)

	out, errb, code = runOrgRegion(t, f, "json", "registration-token", "create", testOrgRegionID, "--name", "rack-1")
	require.Equal(t, 0, code, errb)
	require.Equal(t, testTokenSecret, mustJSON(t, out)["token"])
	require.Equal(t, map[string]any{"name": "rack-1"}, f.requests[1].Body)

	for _, format := range []string{"json", "table"} {
		out, errb, code = runOrgRegion(t, f, format, "registration-token", "list", testOrgRegionID)
		require.Equal(t, 0, code, errb)
		require.NotContains(t, out, testTokenSecret, "a list never prints a token's secret")
		require.Contains(t, out, "rack-1")
	}

	_, errb, code = runOrgRegion(t, f, "json", "registration-token", "create", testOrgRegionID)
	require.Equal(t, cerr.ExitUsage, code, errb)
	require.Contains(t, errb, "--name is required")
}

func TestProxyToken_createRotateAndList(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST", orgRegionPath(testOrgRegionID, "proxy-tokens"), 201, withSecret(proxyTokenFixture()))
	rotated := withSecret(proxyTokenFixture())
	rotated["rotated_from"] = testProxyTokenID
	f.on("POST", orgRegionPath(testOrgRegionID, "proxy-tokens", testProxyTokenID, "rotation"), 201, rotated)
	f.on("GET", orgRegionPath(testOrgRegionID, "proxy-tokens"), 200, map[string]any{"proxy_tokens": []map[string]any{withSecret(proxyTokenFixture())}})

	out, errb, code := runOrgRegion(t, f, "table", "proxy-token", "create", testOrgRegionID, "--name", "edge", "--no-expiry")
	require.Equal(t, 0, code, errb)
	require.Equal(t, 1, strings.Count(out, testTokenSecret), out)
	require.Equal(t, map[string]any{"name": "edge", "no_expiry": true}, f.requests[0].Body)

	_, errb, code = runOrgRegion(t, f, "json", "proxy-token", "create", testOrgRegionID, "--expires", "2099-01-01T00:00:00Z")
	require.Equal(t, 0, code, errb)
	require.Equal(t, map[string]any{"expires_at": "2099-01-01T00:00:00Z"}, f.requests[1].Body)

	out, errb, code = runOrgRegion(t, f, "json", "proxy-token", "rotate", testOrgRegionID, testProxyTokenID, "--no-expiry", "--overlap", "1h")
	require.Equal(t, 0, code, errb)
	require.Equal(t, testProxyTokenID, mustJSON(t, out)["rotated_from"])
	require.Equal(t, map[string]any{"no_expiry": true, "overlap_seconds": float64(3600)}, f.requests[2].Body)

	_, errb, code = runOrgRegion(t, f, "json", "--yes", "proxy-token", "rotate", testOrgRegionID, testProxyTokenID, "--no-expiry", "--overlap", "0s")
	require.Equal(t, 0, code, errb)
	require.Equal(t, map[string]any{"no_expiry": true, "overlap_seconds": float64(0)}, f.requests[3].Body)

	out, errb, code = runOrgRegion(t, f, "json", "proxy-token", "list", testOrgRegionID)
	require.Equal(t, 0, code, errb)
	require.NotContains(t, out, testTokenSecret)

	for _, args := range [][]string{
		{"proxy-token", "create", testOrgRegionID},
		{"proxy-token", "create", testOrgRegionID, "--expires", "24h", "--no-expiry"},
		{"proxy-token", "rotate", testOrgRegionID, testProxyTokenID, "--expires", "1h30.5s"},
	} {
		f := newFakeAPI(t)
		_, errb, code := runOrgRegion(t, f, "json", args...)
		require.Equal(t, cerr.ExitUsage, code, "%v: %s", args, errb)
		require.Empty(t, f.requests)
	}
}

func TestRegionRunner_listGetCordonUncordon(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRegionPath(testOrgRegionID, "runners"), 200, map[string]any{"runners": []map[string]any{regionRunnerFixture("active")}})
	f.on("GET", orgRegionPath(testOrgRegionID, "runners", testRunnerID), 200, regionRunnerFixture("active"))
	f.on("POST", orgRegionPath(testOrgRegionID, "runners", testRunnerID, "cordon"), 200, regionRunnerFixture("cordoned"))
	f.on("POST", orgRegionPath(testOrgRegionID, "runners", testRunnerID, "uncordon"), 200, regionRunnerFixture("active"))

	out, errb, code := runOrgRegion(t, f, "table", "runner", "list", testOrgRegionID)
	require.Equal(t, 0, code, errb)
	require.Contains(t, out, "ADMIN_STATE")
	require.Contains(t, out, "node-a")

	out, errb, code = runOrgRegion(t, f, "json", "runner", "get", testOrgRegionID, testRunnerID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, "node-a", mustJSON(t, out)["node_name"])

	out, errb, code = runOrgRegion(t, f, "json", "runner", "cordon", testOrgRegionID, testRunnerID)
	require.Equal(t, 0, code, errb, "cordon is reversible and needs no --yes")
	require.Equal(t, "cordoned", mustJSON(t, out)["admin_state"])

	out, errb, code = runOrgRegion(t, f, "json", "runner", "uncordon", testOrgRegionID, testRunnerID)
	require.Equal(t, 0, code, errb)
	require.Equal(t, "active", mustJSON(t, out)["admin_state"])
}

func TestOrgRegion_commandsAreNotLoginOnly(t *testing.T) {
	leaves := loginOnlyLeaves(t)
	for path := range leaves {
		require.False(t, strings.HasPrefix(path, "org region"), "%s admits an organization API key", path)
	}
	for _, path := range []string{"role get", "role create", "role update", "role delete"} {
		require.Contains(t, leaves, path)
	}
	require.NotContains(t, leaves, "role list")
}

// A rotation with no overlap ends the replaced token at once, so it asks
// first, like a revoke; one that keeps the old token working does not.
func TestProxyTokenRotate_withoutOverlapNeedsYes(t *testing.T) {
	rotated := withSecret(proxyTokenFixture())
	rotated["rotated_from"] = testProxyTokenID
	path := orgRegionPath(testOrgRegionID, "proxy-tokens", testProxyTokenID, "rotation")
	for _, extra := range [][]string{nil, {"--overlap", "0s"}} {
		f := newFakeAPI(t)
		f.on("POST", path, 201, rotated)
		args := append([]string{"proxy-token", "rotate", testOrgRegionID, testProxyTokenID, "--no-expiry"}, extra...)
		_, errb, code := runOrgRegion(t, f, "json", args...)
		require.Equal(t, cerr.ExitUsage, code, "%v: %s", extra, errb)
		require.Contains(t, errb, "--yes")
		require.Contains(t, errb, "stops working at once")
		require.Empty(t, f.requests)

		_, errb, code = runOrgRegion(t, f, "json", append([]string{"--yes"}, args...)...)
		require.Equal(t, 0, code, errb)
		require.Equal(t, 1, countRequests(f.requests, http.MethodPost, path))
	}
	f := newFakeAPI(t)
	f.on("POST", path, 201, rotated)
	_, errb, code := runOrgRegion(t, f, "json", "proxy-token", "rotate", testOrgRegionID, testProxyTokenID, "--no-expiry", "--overlap", "10m")
	require.Equal(t, 0, code, errb)
	require.Equal(t, map[string]any{"no_expiry": true, "overlap_seconds": float64(600)}, f.requests[0].Body)
}

// orgRegionCallArgs are arguments that pass each organization-region
// command's local checks; the others take placeholder arguments.
var orgRegionCallArgs = map[string][]string{
	"org region create":                    {"--name", "factory-1", "--parent", "us"},
	"org region update":                    {testOrgRegionID, "--name", "renamed"},
	"org region registration-token create": {testOrgRegionID, "--name", "rack-1"},
	"org region proxy-token create":        {testOrgRegionID, "--no-expiry"},
	"org region proxy-token rotate":        {testOrgRegionID, testProxyTokenID, "--no-expiry"},
}

// Every request an organization-region command sends goes to an operation
// that admits an organization API key: the reason `org region` is exempt
// from the login-only refusal. Each leaf runs with a static key, --yes and
// arguments that pass its local checks.
func TestOrgRegionCommandsSendOnlyToOrgKeyOperations(t *testing.T) {
	apiRouter, _ := loadContracts(t)
	schemes := contractSecurity(t)
	var leaves []*cobra.Command
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
		}
		if strings.HasPrefix(commandPath(c), "org region ") && c.Runnable() && !c.HasSubCommands() {
			leaves = append(leaves, c)
		}
	}
	walk(NewRoot(io.Discard, io.Discard))
	require.Len(t, leaves, 18)
	for _, c := range leaves {
		path := commandPath(c)
		args, ok := orgRegionCallArgs[path]
		if !ok {
			args = []string{testOrgRegionID, testRunnerID}[:len(usePositionals(c.Use))]
		}
		f := newFakeAPI(t)
		cmdArgs := append([]string{"--api-url", f.srv.URL, "--api-key", "dtno_static", "--org", testOrgA, "--yes", "-o", "json"}, strings.Fields(path)...)
		_, errb, _ := run(t, cfgDir(t), nil, append(cmdArgs, args...)...)
		require.NotEmpty(t, f.requests, "%s sent no request: %s", path, errb)
		for _, r := range f.requests {
			req, err := http.NewRequest(r.Method, "http://contract"+r.Path, nil)
			require.NoError(t, err)
			route, _, err := apiRouter.FindRoute(req)
			require.NoError(t, err, "%s: %s %s is not in the contract", path, r.Method, r.Path)
			require.Contains(t, schemes(route.Path, strings.ToLower(r.Method)), "org_key", "%s sends %s %s, which refuses an organization API key", path, r.Method, route.Path)
			require.Contains(t, schemes(route.Path, strings.ToLower(r.Method)), "user_jwt", "%s sends %s %s, which refuses a login session", path, r.Method, route.Path)
		}
	}
}

// A 401 on an organization-region command names both credentials it takes.
func TestOrgRegion401HintNamesTheOrganizationKey(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET", orgRegionPath(), 401, map[string]any{"code": "UNAUTHORIZED", "message": "unauthorized", "source": "DAYTONA_API"})
	_, errb, code := runOrgRegion(t, f, "json", "list")
	require.Equal(t, cerr.ExitAuth, code, errb)
	require.Contains(t, errb, "organization API key")
	require.Contains(t, errb, "a project API key is not accepted here")
}

// A "." or ".." id is refused before any request: the server or a proxy
// could resolve it to another route.
func TestOrgRegion_refusesDotSegments(t *testing.T) {
	for _, args := range [][]string{{"get", ".."}, {"get", "."}, {"runner", "get", testOrgRegionID, ".."}, {"--yes", "proxy-token", "delete", "..", testProxyTokenID}} {
		f := newFakeAPI(t)
		_, errb, code := runOrgRegion(t, f, "json", args...)
		require.Equal(t, cerr.ExitUsage, code, "%v: %s", args, errb)
		require.Contains(t, errb, "must not be blank")
		require.Empty(t, f.requests)
	}
}
