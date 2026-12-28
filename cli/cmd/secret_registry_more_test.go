// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSecretSet_updatesInPlaceWithoutARead(t *testing.T) {
	api := newFakeAPI(t)
	api.on("PATCH", "/secrets/API_KEY", 200, map[string]any{
		"name": "API_KEY", "kind": "value", "allowed_domains": []string{"example.com", "*.corp.test"}, "description": "existing", "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	})

	stdout, stderr, code := runMgmt(t, api, cfgDir(t), "secret", "set", "API_KEY", "--value", "next")
	require.Equal(t, 0, code, stderr)
	// One PATCH with the value only: the server keeps the stored scope and
	// description, so there is no read to race a concurrent update.
	require.Len(t, api.requests, 1)
	require.Equal(t, "PATCH", api.requests[0].Method)
	require.Equal(t, map[string]any{"value": "next"}, api.requests[0].Body)
	require.Equal(t, "existing", mustJSON(t, stdout)["description"])
}

// A value-only update keeps a stored empty scope (a secret from before scopes
// were required), which admits no host: the command succeeds and says so on
// stderr, from the PATCH response, with no extra request.
func TestSecretSet_warnsWhenTheUpdatedSecretHasNoScope(t *testing.T) {
	api := newFakeAPI(t)
	api.on("PATCH", "/secrets/LEGACY", 200, map[string]any{
		"name": "LEGACY", "kind": "value", "allowed_domains": []any{}, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	})
	stdout, stderr, code := runMgmt(t, api, cfgDir(t), "secret", "set", "LEGACY", "--value", "next")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "LEGACY", mustJSON(t, stdout)["name"])
	require.Contains(t, stderr, "warning: secret LEGACY has no scope, so its value reaches no host")
	require.Contains(t, stderr, "--allowed-domain '*'")
	require.Len(t, api.requests, 1)
	_, stderr, code = runMgmt(t, api, cfgDir(t), "-q", "secret", "set", "LEGACY", "--value", "next")
	require.Equal(t, 0, code, stderr)
	require.Contains(t, stderr, "has no scope", "--quiet does not hide it")

	scoped := newFakeAPI(t)
	scoped.on("PATCH", "/secrets/SCOPED", 200, map[string]any{
		"name": "SCOPED", "kind": "value", "allowed_domains": []any{"a.example"}, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	})
	_, stderr, code = runMgmt(t, scoped, cfgDir(t), "secret", "set", "SCOPED", "--value", "next")
	require.Equal(t, 0, code, stderr)
	require.NotContains(t, stderr, "no scope")
}

func TestSecretSet_patchSendsOnlyTheGivenMetadata(t *testing.T) {
	secret := map[string]any{"name": "API_KEY", "kind": "value", "allowed_domains": []string{"a.example"}, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"}
	for _, tc := range []struct {
		name string
		args []string
		body map[string]any
	}{
		{"domains", []string{"--allowed-domain", "a.example,b.example"}, map[string]any{"value": "next", "allowed_domains": []any{"a.example", "b.example"}}},
		{"description", []string{"--description", "R&D"}, map[string]any{"value": "next", "description": "R&D"}},
		{"cleared description", []string{"--description", ""}, map[string]any{"value": "next", "description": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.on("PATCH", "/secrets/API_KEY", 200, secret)
			_, stderr, code := runMgmt(t, api, cfgDir(t), append([]string{"secret", "set", "API_KEY", "--value", "next"}, tc.args...)...)
			require.Equal(t, 0, code, stderr)
			require.Len(t, api.requests, 1)
			require.Equal(t, tc.body, api.requests[0].Body)
		})
	}
}

func TestRegistrySet_preservesExistingDescriptionWhenPasswordOnly(t *testing.T) {
	api := newFakeAPI(t)
	api.on("GET", "/registries/ghcr.io", 200, map[string]any{
		"host":        "ghcr.io",
		"kind":        "ghcr",
		"username":    "me",
		"description": "existing",
		"created_at":  "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	})
	api.on("PUT", "/registries/ghcr.io", 200, map[string]any{
		"host": "ghcr.io", "kind": "ghcr", "username": "me", "description": "existing", "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z",
	})

	_, stderr, code := runMgmt(t, api, cfgDir(t), "--project", "proj-1", "registry", "set", "ghcr.io", "--username", "me", "--password", "pw")
	require.Equal(t, 0, code, stderr)
	put := findRequest(t, api, "PUT", "/registries/ghcr.io")
	require.Equal(t, "existing", put.Body["description"])
	require.Equal(t, "pw", put.Body["password"])
	// `kind` is carried over too: the flag default (`basic`) must not
	// silently downgrade a ghcr registry on a password rotation.
	require.Equal(t, "ghcr", put.Body["kind"])

	// An explicit --kind still wins.
	api2 := newFakeAPI(t)
	api2.on("GET", "/registries/ghcr.io", 200, map[string]any{"host": "ghcr.io", "kind": "ghcr", "username": "me", "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})
	api2.on("PUT", "/registries/ghcr.io", 200, map[string]any{"host": "ghcr.io", "kind": "basic", "username": "me", "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})
	_, stderr, code = runMgmt(t, api2, cfgDir(t), "--project", "proj-1", "registry", "set", "ghcr.io", "--username", "me", "--password", "pw", "--kind", "basic")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "basic", findRequest(t, api2, "PUT", "/registries/ghcr.io").Body["kind"])
}

func TestSecretSet_createWithoutAllowedDomainExitsBeforePut(t *testing.T) {
	api := newFakeAPI(t)
	// No PATCH registered — fakeAPI returns 404, so the secret does not exist.
	_, stderr, code := runMgmt(t, api, cfgDir(t), "secret", "set", "NEW_KEY", "--value", "v")
	require.Equal(t, 2, code, "expected usage error exit code 2")
	require.Contains(t, stderr, "--allowed-domain '*'")
	require.Len(t, api.requests, 1, "only the PATCH should have been sent; no PUT")
	require.Equal(t, "PATCH", api.requests[0].Method)
}

func TestSecretSet_patchErrorOtherThanNotFoundIsReported(t *testing.T) {
	api := newFakeAPI(t)
	api.on("PATCH", "/secrets/API_KEY", 400, map[string]any{"code": "BAD_REQUEST", "message": "bad scope", "source": "DAYTONA_API"})
	_, stderr, code := runMgmt(t, api, cfgDir(t), "secret", "set", "API_KEY", "--value", "v", "--allowed-domain", "*")
	require.NotEqual(t, 0, code)
	require.Contains(t, stderr, "bad scope")
	require.Len(t, api.requests, 1, "no create after a refused update")
}

func TestSecretSet_createWithAllowedDomainSucceeds(t *testing.T) {
	api := newFakeAPI(t)
	// No PATCH registered — fakeAPI returns 404 (create case).
	api.on("PUT", "/secrets/NEW_KEY", 201, map[string]any{"name": "NEW_KEY", "kind": "value", "allowed_domains": []any{"*"}, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})

	_, stderr, code := runMgmt(t, api, cfgDir(t), "--project", "proj-1", "secret", "set", "NEW_KEY", "--value", "v", "--allowed-domain", "*", "--description", "d")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, []string{"PATCH", "PUT"}, secretMethods(api))
	put := findRequest(t, api, "PUT", "/secrets/NEW_KEY")
	require.Equal(t, map[string]any{"value": "v", "allowed_domains": []any{"*"}, "description": "d"}, put.Body)
}

// kind ecr_role takes the role ARN as --username and needs no password: the
// PUT omits `password`. Other kinds still demand one.
func TestRegistrySet_ecrRoleNeedsNoPassword(t *testing.T) {
	const host = "123456789012.dkr.ecr.us-east-1.amazonaws.com"
	const role = "arn:aws:iam::123456789012:role/pull"
	api := newFakeAPI(t)
	api.on("GET", "/registries/"+host, 404, map[string]any{"code": "NOT_FOUND", "message": "not found", "source": "DAYTONA_API"})
	api.on("PUT", "/registries/"+host, 201, map[string]any{"host": host, "kind": "ecr_role", "username": role, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})
	_, stderr, code := runMgmt(t, api, cfgDir(t), "--project", "proj-1", "registry", "set", host, "--kind", "ecr_role", "--username", role)
	require.Equal(t, 0, code, stderr)
	put := findRequest(t, api, "PUT", "/registries/"+host)
	require.Equal(t, "ecr_role", put.Body["kind"])
	require.Equal(t, role, put.Body["username"])
	_, hasPassword := put.Body["password"]
	require.False(t, hasPassword, "no password is sent for ecr_role")

	_, _, code = runMgmt(t, newFakeAPI(t), cfgDir(t), "--project", "proj-1", "registry", "set", "ghcr.io", "--username", "me")
	require.NotEqual(t, 0, code, "basic still needs a password")

	// Rotating an existing ecr_role registry without restating --kind.
	api2 := newFakeAPI(t)
	api2.on("GET", "/registries/"+host, 200, map[string]any{"host": host, "kind": "ecr_role", "username": role, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})
	api2.on("PUT", "/registries/"+host, 200, map[string]any{"host": host, "kind": "ecr_role", "username": role, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"})
	_, stderr, code = runMgmt(t, api2, cfgDir(t), "--project", "proj-1", "registry", "set", host, "--username", role)
	require.Equal(t, 0, code, stderr)
	put2 := findRequest(t, api2, "PUT", "/registries/"+host)
	require.Equal(t, "ecr_role", put2.Body["kind"])
	_, hasPassword = put2.Body["password"]
	require.False(t, hasPassword)
}

func TestSecretCommands_usePlatformTokenOnShortRoutes(t *testing.T) {
	api := newFakeAPI(t)
	issuer := installIssuer(t, api, 300)
	secret := map[string]any{"name": "API_KEY", "kind": "value", "allowed_domains": []string{"example.com"}, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"}
	api.on(http.MethodGet, "/secrets", http.StatusOK, map[string]any{"secrets": []any{secret}, "next_cursor": "next-secret"})
	api.on(http.MethodGet, "/secrets/API_KEY", http.StatusOK, secret)
	api.on(http.MethodPatch, "/secrets/API_KEY", http.StatusOK, secret)
	api.on(http.MethodDelete, "/secrets/API_KEY", http.StatusNoContent, "")
	api.on(http.MethodDelete, "/secrets/missing", http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "secret not found", "source": "DAYTONA_API"})
	api.on(http.MethodGet, "/registries", http.StatusOK, map[string]any{"registries": []any{}, "next_cursor": nil})
	dir := cfgDir(t)
	oidcProfile(t, dir, api.srv.URL, time.Hour)

	stdout, stderr, code := run(t, dir, nil, "-o", "json", "secret", "list", "--limit", "1", "--cursor", "cursor-secret")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "next-secret", mustJSON(t, stdout)["next_cursor"])
	_, stderr, code = run(t, dir, nil, "-o", "json", "secret", "get", "API_KEY")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = run(t, dir, nil, "-o", "json", "secret", "set", "API_KEY", "--value", "next")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = run(t, dir, nil, "-o", "json", "secret", "delete", "API_KEY", "--yes")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = run(t, dir, nil, "-o", "json", "secret", "delete", "missing", "--yes")
	require.Equal(t, 5, code)
	require.Contains(t, stderr, "NOT_FOUND")
	_, stderr, code = run(t, dir, nil, "-o", "json", "registry", "list")
	require.Equal(t, 0, code, stderr)

	require.Len(t, issuer.exchanges, 1)
	require.Equal(t, "cursor=cursor-secret&limit=1", findRequest(t, api, http.MethodGet, "/secrets").Query)
	for _, request := range api.requests {
		if request.Path == "/secrets" || strings.HasPrefix(request.Path, "/secrets/") || request.Path == "/registries" {
			require.True(t, strings.HasPrefix(request.Auth, "Bearer pt_"), "%s used %q", request.Path, request.Auth)
		}
		require.NotContains(t, request.Path, "/projects/")
	}
}

func TestRegistryCommands_useExplicitProjectKeyOnShortRoutes(t *testing.T) {
	api := newFakeAPI(t)
	registry := map[string]any{"host": "ghcr.io", "kind": "ghcr", "username": "me", "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"}
	api.on(http.MethodGet, "/registries", http.StatusOK, map[string]any{"registries": []any{registry}, "next_cursor": "next-registry"})
	api.on(http.MethodGet, "/registries/ghcr.io", http.StatusOK, registry)
	api.on(http.MethodPut, "/registries/ghcr.io", http.StatusOK, registry)
	api.on(http.MethodDelete, "/registries/ghcr.io", http.StatusNoContent, "")
	api.on(http.MethodDelete, "/registries/missing", http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "registry not found", "source": "DAYTONA_API"})
	api.on(http.MethodGet, "/registries/123456789012.dkr.ecr.us-east-1.amazonaws.com", http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "registry not found", "source": "DAYTONA_API"})
	api.on(http.MethodPut, "/registries/123456789012.dkr.ecr.us-east-1.amazonaws.com", http.StatusBadRequest, map[string]any{"code": "ECR_ACCOUNT_MISMATCH", "message": "credentials belong to another AWS account", "source": "DAYTONA_API"})
	api.on(http.MethodGet, "/secrets", http.StatusOK, map[string]any{"secrets": []any{}, "next_cursor": nil})
	dir := cfgDir(t)
	base := []string{"--api-url", api.srv.URL, "--api-key", "dtn_explicit", "--project", testProjP1, "-o", "json"}
	runCommand := func(args ...string) (string, string, int) {
		return run(t, dir, nil, append(base, args...)...)
	}

	stdout, stderr, code := runCommand("registry", "list", "--limit", "2", "--cursor", "cursor-registry")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, "next-registry", mustJSON(t, stdout)["next_cursor"])
	_, stderr, code = runCommand("registry", "get", "ghcr.io")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = runCommand("registry", "set", "ghcr.io", "--username", "me", "--password", "pw")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = runCommand("registry", "delete", "ghcr.io", "--yes")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = runCommand("registry", "delete", "missing", "--yes")
	require.Equal(t, 5, code)
	require.Contains(t, stderr, "NOT_FOUND")
	_, stderr, code = runCommand("registry", "set", "123456789012.dkr.ecr.us-east-1.amazonaws.com", "--kind", "ecr", "--username", "AWS", "--password", "pw")
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "ECR_ACCOUNT_MISMATCH")
	_, stderr, code = runCommand("secret", "list")
	require.Equal(t, 0, code, stderr)

	require.Equal(t, "cursor=cursor-registry&limit=2", findRequest(t, api, http.MethodGet, "/registries").Query)
	for _, request := range api.requests {
		if request.Path == "/registries" || strings.HasPrefix(request.Path, "/registries/") || request.Path == "/secrets" {
			require.Equal(t, "Bearer dtn_explicit", request.Auth, request.Path)
		}
		require.NotContains(t, request.Path, "/projects/")
	}
}

func TestSecretInputValue_stripsExactlyOneTrailingNewlineFromFile(t *testing.T) {
	t.Run("lf", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "secret.txt")
		require.NoError(t, os.WriteFile(file, []byte("v\n\n"), 0o600))
		value, err := secretInputValue("", file, true, false)
		require.NoError(t, err)
		require.Equal(t, "v\n", value)
	})
	t.Run("single newline becomes empty", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "secret.txt")
		require.NoError(t, os.WriteFile(file, []byte("\n"), 0o600))
		value, err := secretInputValue("", file, true, false)
		require.NoError(t, err)
		require.Equal(t, "", value)
	})
	t.Run("crlf", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "secret.txt")
		require.NoError(t, os.WriteFile(file, []byte("v\r\n"), 0o600))
		value, err := secretInputValue("", file, true, false)
		require.NoError(t, err)
		require.Equal(t, "v", value)
	})
}

func TestSecretInputValue_stripsExactlyOneTrailingNewlineFromStdin(t *testing.T) {
	stdinFile := filepath.Join(t.TempDir(), "stdin.txt")
	require.NoError(t, os.WriteFile(stdinFile, []byte("v\n\n"), 0o600))
	opened, err := os.Open(stdinFile)
	require.NoError(t, err)
	defer opened.Close()
	oldStdin := os.Stdin
	os.Stdin = opened
	defer func() { os.Stdin = oldStdin }()

	value, err := secretInputValue("", "", false, true)
	require.NoError(t, err)
	require.Equal(t, "v\n", value)
}

// A create is conditional (If-None-Match: *), so a secret another caller
// created after the PATCH found none is reported, not overwritten; an update
// is a PATCH, which carries no condition.
func TestSecretSet_createIsConditionalAndUpdateIsNot(t *testing.T) {
	api := newFakeAPI(t)
	var createHeader string
	api.handle("PUT", "/secrets/NEW_KEY", func(w http.ResponseWriter, r *http.Request) {
		createHeader = r.Header.Get("If-None-Match")
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte(`{"code":"SECRET_ALREADY_EXISTS","message":"the secret already exists","source":"DAYTONA_API"}`))
	})
	_, stderr, code := runMgmt(t, api, cfgDir(t), "--project", "proj-1", "secret", "set", "NEW_KEY", "--value", "v", "--allowed-domain", "*")
	require.NotEqual(t, 0, code)
	require.Contains(t, stderr, "SECRET_ALREADY_EXISTS")
	require.Equal(t, "*", createHeader)

	api2 := newFakeAPI(t)
	existing := map[string]any{"name": "EXISTING", "kind": "value", "allowed_domains": []any{"example.com"}, "created_at": "2026-09-01T00:00:00Z", "updated_at": "2026-09-01T00:00:00Z"}
	updateHeader := "unset"
	api2.handle("PATCH", "/secrets/EXISTING", func(w http.ResponseWriter, r *http.Request) {
		updateHeader = r.Header.Get("If-None-Match")
		_ = json.NewEncoder(w).Encode(existing)
	})
	_, stderr, code = runMgmt(t, api2, cfgDir(t), "--project", "proj-1", "secret", "set", "EXISTING", "--value", "v")
	require.Equal(t, 0, code, stderr)
	require.Empty(t, updateHeader)
	require.Equal(t, []string{"PATCH"}, secretMethods(api2))
}

// secretMethods lists the methods of the requests sent to /secrets routes.
func secretMethods(api *fakeAPI) []string {
	var methods []string
	for _, r := range api.requests {
		if strings.HasPrefix(r.Path, "/secrets/") {
			methods = append(methods, r.Method)
		}
	}
	return methods
}
