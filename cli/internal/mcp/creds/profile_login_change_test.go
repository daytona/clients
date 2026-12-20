// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"encoding/json"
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
		write(map[string]any{"access_token": "pt-" + bearer, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer", "expires_in": 300})
	case r.URL.Path == "/orgs":
		write(map[string]any{"organizations": []map[string]any{{"id": loginChangeOrg, "name": "org", "membership": map[string]any{"grantable_project_permissions": []string{"write:sandboxes"}}}}})
	case r.Method == http.MethodPost && r.URL.Path == "/projects/"+loginChangeProject+"/api-keys":
		write(map[string]any{"id": uuid.NewString(), "name": "cli", "token": "key-" + bearer, "expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339)})
	case r.URL.Path == "/sandboxes/s1":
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

// signInAgain writes what `daytona login` in another invocation writes.
func signInAgain(t *testing.T, a *app.App, apiURL, accessToken string) {
	t.Helper()
	require.NoError(t, a.Store.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		p, ok := c.Profile(a.Profile.Name)
		require.True(t, ok)
		p.APIURL = apiURL
		cr.Profiles[a.Profile.Name] = config.ProfileCredentials{APIURL: apiURL, KeySession: uuid.NewString(), OIDC: &config.Tokens{AccessToken: accessToken, ExpiresAt: time.Now().Add(time.Hour)}}
		return true, true, nil
	}))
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

			// Then the call uses a sandbox token minted under the new login.
			require.NoError(t, err)
			require.Equal(t, tc.second, access.Token)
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

	// When a tool call needs the API or a sandbox.
	_, apiErr := profile.API(t.Context())
	_, sandboxErr := profile.Sandbox(t.Context(), "s1")

	// Then both are refused and A receives no credential of B's login.
	require.Error(t, apiErr)
	require.Error(t, sandboxErr)
	for _, got := range apiA.credentials() {
		require.NotContains(t, got, "jwt-b")
	}
}
