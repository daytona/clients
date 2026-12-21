// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/auth"
	"github.com/daytona/clients/cli/internal/config"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	loginChangeOrg     = "11111111-1111-1111-1111-111111111111"
	loginChangeProject = "22222222-2222-2222-2222-222222222222"
)

// loginAPI is a fixture API that derives every credential it issues from
// the bearer it was asked with, so a test can tell which login a sandbox
// token was minted under: an exchanged platform token is "pt-<login token>",
// a minted project key "key-<login token>", and a sandbox token
// "sbx-<bearer>".
type loginAPI struct {
	srv      *httptest.Server
	issuer   bool
	mu       sync.Mutex
	received []string
	mints    []string
	details  []string
	projects []string
	onMint   func()
}

func newLoginAPI(t *testing.T, issuer bool) *loginAPI {
	t.Helper()
	f := &loginAPI{issuer: issuer}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *loginAPI) serve(w http.ResponseWriter, r *http.Request) {
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	if bearer != "" {
		f.received = append(f.received, bearer)
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	write := func(v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			http.Error(w, "fixture encoding failed", http.StatusInternalServerError)
		}
	}
	switch {
	case r.URL.Path == "/.well-known/oauth-authorization-server":
		if !f.issuer {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		write(map[string]string{"issuer": "http://" + r.Host})
	case r.Method == http.MethodPost && r.URL.Path == "/auth/token":
		var body struct {
			ProjectID string `json:"project_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.projects = append(f.projects, body.ProjectID)
		f.mu.Unlock()
		write(map[string]any{"access_token": "pt-" + bearer, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer", "expires_in": 300})
	case r.URL.Path == "/orgs":
		write(map[string]any{"organizations": []map[string]any{{"id": loginChangeOrg, "name": "org", "membership": map[string]any{"grantable_project_permissions": []string{"write:sandboxes"}}}}})
	case r.Method == http.MethodPost && r.URL.Path == "/projects/"+loginChangeProject+"/api-keys":
		write(map[string]any{"id": uuid.NewString(), "name": "cli", "token": "key-" + bearer, "expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339)})
	case r.URL.Path == "/sandboxes/s1":
		f.mu.Lock()
		f.details = append(f.details, bearer)
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"https://proxy.example.test"}`)
	case r.URL.Path == "/sandboxes/s1/access-token":
		f.mu.Lock()
		f.mints = append(f.mints, bearer)
		onMint := f.onMint
		f.mu.Unlock()
		if onMint != nil {
			onMint()
		}
		_, _ = fmt.Fprintf(w, `{"access_token":"sbx-%s","expires_at":%q}`, bearer, time.Now().Add(time.Hour).Format(time.RFC3339))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *loginAPI) credentials() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.received...)
}

// loginProfileApp is a `daytona mcp` process's App for profile "default",
// signed in to apiURL with accessToken.
func loginProfileApp(t *testing.T, apiURL, accessToken string) *app.App {
	t.Helper()
	dir := t.TempDir()
	st, err := config.Open(dir)
	require.NoError(t, err)
	require.NoError(t, st.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		require.NoError(t, c.Upsert(config.Profile{Name: "default", APIURL: apiURL, Credential: "oidc", OrgID: loginChangeOrg, ProjectByOrg: map[string]string{loginChangeOrg: loginChangeProject}}))
		c.ActiveProfile = "default"
		cr.Profiles["default"] = config.ProfileCredentials{APIURL: apiURL, KeySession: uuid.NewString(), OIDC: &config.Tokens{AccessToken: accessToken, ExpiresAt: time.Now().Add(time.Hour)}}
		return true, true, nil
	}))
	a, err := app.Load(app.Globals{}, io.Discard, io.Discard, func(key string) string {
		if key == "DAYTONA_CONFIG_DIR" {
			return dir
		}
		return ""
	})
	require.NoError(t, err)
	auth.Install(a)
	auth.InstallWorkload(a)
	auth.InstallPlatformToken(a)
	return a
}

// signInAgain writes what `daytona login` in another invocation writes, as
// the account identity: the credential and the saved context. It reports
// failures with t.Errorf, so fixture handlers may call it.
func signInAgain(t *testing.T, a *app.App, apiURL, accessToken string) {
	t.Helper()
	err := a.Store.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		p, ok := c.Profile(a.Profile.Name)
		if !ok {
			return false, false, errors.New("profile missing")
		}
		p.APIURL = apiURL
		p.Identity = accessToken
		cr.Profiles[a.Profile.Name] = config.ProfileCredentials{APIURL: apiURL, KeySession: uuid.NewString(), OIDC: &config.Tokens{AccessToken: accessToken, ExpiresAt: time.Now().Add(time.Hour)}}
		return true, true, nil
	})
	if err != nil {
		t.Errorf("sign in: %v", err)
	}
}

func TestProfileDropsSandboxTokensWhenTheLoginChanges(t *testing.T) {
	for _, tc := range []struct {
		name          string
		issuer        bool
		first, second string
	}{
		{"platform token", true, "sbx-pt-jwt-a", "sbx-pt-jwt-b"},
		{"project key", false, "sbx-key-jwt-a", "sbx-key-jwt-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a running MCP process that minted a sandbox token under
			// the first login.
			api := newLoginAPI(t, tc.issuer)
			a := loginProfileApp(t, api.srv.URL, "jwt-a")
			profile := NewProfile(a)
			access, err := profile.Sandbox(t.Context(), "s1")
			require.NoError(t, err)
			require.Equal(t, tc.first, access.Token)

			// When the profile is signed in as another user and a tool
			// call reaches the same sandbox.
			signInAgain(t, a, api.srv.URL, "jwt-b")
			access, err = profile.Sandbox(t.Context(), "s1")

			// Then the call uses a sandbox token minted under the new login,
			// for a sandbox route read again under it.
			require.NoError(t, err)
			require.Equal(t, tc.second, access.Token)
			api.mu.Lock()
			details := append([]string(nil), api.details...)
			api.mu.Unlock()
			require.Len(t, details, 2)
			require.Contains(t, details[1], "jwt-b")
		})
	}
}

func TestProfileDoesNotCacheAMintThatOutlivedTheLogin(t *testing.T) {
	// Given a sandbox-token mint in flight when the profile is signed in as
	// another user.
	api := newLoginAPI(t, true)
	a := loginProfileApp(t, api.srv.URL, "jwt-a")
	profile := NewProfile(a)
	var once sync.Once
	api.onMint = func() { once.Do(func() { signInAgain(t, a, api.srv.URL, "jwt-b") }) }

	// When that call returns, and the next tool call reaches the same sandbox.
	_, firstErr := profile.Sandbox(t.Context(), "s1")
	access, err := profile.Sandbox(t.Context(), "s1")

	// Then the first call does not hand out the earlier login's token, and
	// the next one gets a token minted under the new login.
	require.ErrorIs(t, firstErr, errLoginChanged)
	require.NoError(t, err)
	require.Equal(t, "sbx-pt-jwt-b", access.Token)
}

func TestProfileSendsNothingToTheFirstAPIAfterSigningInToAnother(t *testing.T) {
	// Given a running MCP process for API A, and the profile then signed in
	// to API B.
	apiA, apiB := newLoginAPI(t, true), newLoginAPI(t, true)
	a := loginProfileApp(t, apiA.srv.URL, "jwt-a")
	profile := NewProfile(a)
	_, err := profile.API(t.Context())
	require.NoError(t, err)
	signInAgain(t, a, apiB.srv.URL, "jwt-b")
	before := len(apiA.credentials())

	// When a tool call needs the API or a sandbox.
	_, apiErr := profile.API(t.Context())
	_, sandboxErr := profile.Sandbox(t.Context(), "s1")

	// Then both are refused and A receives no further request with any
	// credential, the earlier login's included.
	require.Error(t, apiErr)
	require.Error(t, sandboxErr)
	require.Len(t, apiA.credentials(), before)
}

const otherProject = "33333333-3333-3333-3333-333333333333"

// switchAccount writes what `daytona login` as another account writes after
// its second step: a new credential and that account's saved project.
func switchAccount(t *testing.T, a *app.App, accessToken, project string) {
	t.Helper()
	signInAgain(t, a, a.APIURL(), accessToken)
	require.NoError(t, a.Store.Update(func(c *config.Config, _ *config.Credentials) (bool, bool, error) {
		p, ok := c.Profile(a.Profile.Name)
		require.True(t, ok)
		p.ProjectByOrg = map[string]string{loginChangeOrg: project}
		return true, false, nil
	}))
}

func TestProfileFollowsTheSavedProjectOfANewAccount(t *testing.T) {
	// Given a running MCP process, and the profile signed in as another
	// account whose saved project is another one.
	api := newLoginAPI(t, true)
	a := loginProfileApp(t, api.srv.URL, "jwt-a")
	profile := NewProfile(a)
	_, err := profile.API(t.Context())
	require.NoError(t, err)
	switchAccount(t, a, "jwt-b", otherProject)

	// When the next tool call needs the API.
	_, err = profile.API(t.Context())

	// Then it works in the new account's saved project.
	require.NoError(t, err)
	require.Equal(t, otherProject, profile.Project().ID)
	api.mu.Lock()
	defer api.mu.Unlock()
	require.Equal(t, []string{loginChangeProject, otherProject}, api.projects)
}

func TestProfileKeepsAnExplicitProjectAcrossANewAccount(t *testing.T) {
	// Given a running MCP process started with --project.
	api := newLoginAPI(t, true)
	a := loginProfileApp(t, api.srv.URL, "jwt-a")
	reloaded, err := app.Load(app.Globals{Project: loginChangeProject}, io.Discard, io.Discard, func(key string) string {
		if key == "DAYTONA_CONFIG_DIR" {
			return a.Store.Dir
		}
		return ""
	})
	require.NoError(t, err)
	auth.Install(reloaded)
	auth.InstallWorkload(reloaded)
	auth.InstallPlatformToken(reloaded)
	profile := NewProfile(reloaded)
	_, err = profile.API(t.Context())
	require.NoError(t, err)

	// When the profile is signed in as another account with another saved
	// project, and the next tool call needs the API.
	switchAccount(t, reloaded, "jwt-b", otherProject)
	_, err = profile.API(t.Context())

	// Then the explicit project still applies.
	require.NoError(t, err)
	require.Equal(t, loginChangeProject, profile.Project().ID)
}

func TestProfileFollowsALoginReplacedByASavedToken(t *testing.T) {
	// Given a running MCP process on a browser login.
	api := newLoginAPI(t, true)
	a := loginProfileApp(t, api.srv.URL, "jwt-a")
	profile := NewProfile(a)
	_, err := profile.API(t.Context())
	require.NoError(t, err)
	require.Equal(t, KindProfile, profile.Kind())

	// When the profile is switched to a saved token (`login --token`).
	saveToken(t, a, api.srv.URL, "static-key")
	client, err := profile.API(t.Context())

	// Then the next call uses the saved token, as an API key.
	require.NoError(t, err)
	require.Equal(t, "static-key", client.Credential)
	require.Equal(t, KindAPIKey, profile.Kind())
}

// saveToken writes what `login --token` writes.
func saveToken(t *testing.T, a *app.App, apiURL, token string) {
	t.Helper()
	require.NoError(t, a.Store.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		p, ok := c.Profile(a.Profile.Name)
		require.True(t, ok)
		*p = config.Profile{Name: p.Name, APIURL: apiURL, Credential: "token", OIDCClientID: p.OIDCClientID}
		cr.Profiles[a.Profile.Name] = config.ProfileCredentials{APIURL: apiURL, Token: token}
		return true, true, nil
	}))
}

func TestProfileFollowsANewAccountSignedInBeforeTheFirstCall(t *testing.T) {
	// Given an MCP process started on one account, and the profile signed in
	// as another account, with another saved project, before any tool call.
	api := newLoginAPI(t, true)
	a := loginProfileApp(t, api.srv.URL, "jwt-a")
	profile := NewProfile(a)
	switchAccount(t, a, "jwt-b", otherProject)

	// When the first tool call needs the API.
	_, err := profile.API(t.Context())

	// Then it uses the new account in its saved project.
	require.NoError(t, err)
	require.Equal(t, otherProject, profile.Project().ID)
	api.mu.Lock()
	defer api.mu.Unlock()
	require.Equal(t, []string{otherProject}, api.projects)
}

func TestProfileFollowsABrowserLoginThatReplacedATokenBeforeTheFirstCall(t *testing.T) {
	// Given an MCP process started on a saved token, and the profile signed
	// in with a browser login before any tool call.
	api := newLoginAPI(t, true)
	dir := t.TempDir()
	st, err := config.Open(dir)
	require.NoError(t, err)
	require.NoError(t, st.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		require.NoError(t, c.Upsert(config.Profile{Name: "default", APIURL: api.srv.URL, Credential: "token"}))
		c.ActiveProfile = "default"
		cr.Profiles["default"] = config.ProfileCredentials{APIURL: api.srv.URL, Token: "static-key"}
		return true, true, nil
	}))
	a, err := app.Load(app.Globals{}, io.Discard, io.Discard, func(key string) string {
		if key == "DAYTONA_CONFIG_DIR" {
			return dir
		}
		return ""
	})
	require.NoError(t, err)
	auth.Install(a)
	auth.InstallWorkload(a)
	auth.InstallPlatformToken(a)
	profile := NewProfile(a)
	require.Equal(t, KindAPIKey, profile.Kind())
	switchAccount(t, a, "jwt-b", loginChangeProject)
	require.NoError(t, a.Store.Update(func(c *config.Config, _ *config.Credentials) (bool, bool, error) {
		p, _ := c.Profile("default")
		p.Credential, p.OrgID = "oidc", loginChangeOrg
		return true, false, nil
	}))

	// When the first tool call needs the API.
	client, err := profile.API(t.Context())

	// Then it uses a platform token of the browser login.
	require.NoError(t, err)
	require.Equal(t, KindProfile, profile.Kind())
	require.Equal(t, "pt-jwt-b", client.Credential)
}
