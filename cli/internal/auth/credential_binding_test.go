// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/config"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// bindingAPI is one fixture API with its own identity provider under /idp. It
// records every credential it receives: bearer headers, token-exchange
// subject tokens and refresh tokens.
type bindingAPI struct {
	srv       *httptest.Server
	mu        sync.Mutex
	received  []string
	issuer    bool
	onToken   func()
	exchanges int
}

func newBindingAPI(t *testing.T, issuer bool) *bindingAPI {
	t.Helper()
	f := &bindingAPI{issuer: issuer}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *bindingAPI) record(credential string) {
	if credential == "" {
		return
	}
	f.mu.Lock()
	f.received = append(f.received, credential)
	f.mu.Unlock()
}

func (f *bindingAPI) credentials() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.received...)
}

func (f *bindingAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.record(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	w.Header().Set("Content-Type", "application/json")
	base := "http://" + r.Host
	write := func(v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			http.Error(w, "fixture encoding failed", http.StatusInternalServerError)
		}
	}
	switch {
	case r.URL.Path == "/config":
		write(map[string]any{
			"billing_enabled": false, "ssh_gateway": nil, "analytics": nil,
			"version": "2.0.0", "build_sha": "0123456789abcdef0123456789abcdef01234567", "built_at": "2026-10-02T14:03:11Z",
			"oidc": map[string]any{"provider": "oidc", "issuer": base + "/idp", "audience": "aud", "scope": "openid", "cli_client_id": "native"},
		})
	case r.URL.Path == "/idp/.well-known/openid-configuration":
		write(map[string]string{"issuer": base + "/idp", "authorization_endpoint": base + "/idp/authorize", "token_endpoint": base + "/idp/token"})
	case r.URL.Path == "/idp/token":
		if err := r.ParseForm(); err == nil {
			f.record(r.PostForm.Get("refresh_token"))
		}
		write(map[string]any{"access_token": "jwt-refreshed", "refresh_token": "rt-refreshed", "expires_in": 3600})
	case r.URL.Path == "/.well-known/oauth-authorization-server":
		if !f.issuer {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		write(map[string]string{"issuer": base})
	case r.Method == http.MethodPost && r.URL.Path == "/auth/token":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			if subject, ok := body["subject_token"].(string); ok {
				f.record(subject)
			}
		}
		f.mu.Lock()
		f.exchanges++
		f.mu.Unlock()
		if f.onToken != nil {
			f.onToken()
		}
		write(map[string]any{"access_token": "platform-token", "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer", "expires_in": 300})
	case r.URL.Path == "/orgs":
		write(map[string]any{"organizations": []map[string]any{{"id": lifecycleOrg, "name": "org", "membership": map[string]any{"grantable_project_permissions": []string{"read:sandboxes"}}}}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// bindingApp is an invocation that loaded profile "default", signed in to
// apiURL with the given access token, before anything else happens.
func bindingApp(t *testing.T, apiURL, accessToken string, expiresIn time.Duration) *app.App {
	t.Helper()
	a := newSessionTestApp(t, apiURL)
	a.Profile.OrgID = lifecycleOrg
	a.Profile.ProjectByOrg = map[string]string{lifecycleOrg: lifecycleProject}
	require.NoError(t, a.Store.Update(func(_ *config.Config, cr *config.Credentials) (bool, bool, error) {
		cr.Profiles[a.Profile.Name] = config.ProfileCredentials{
			KeySession: uuid.NewString(),
			OIDC:       &config.Tokens{AccessToken: accessToken, RefreshToken: "rt-" + accessToken, ExpiresAt: time.Now().Add(expiresIn)},
		}
		return false, true, nil
	}))
	Install(a)
	InstallPlatformToken(a)
	InstallWorkload(a)
	return a
}

// signIn writes what `daytona login` writes when it signs the profile in to
// apiURL with accessToken: the profile's URL, a new session and new tokens,
// with every cached derived credential cleared. It reports failures with
// t.Errorf, so fixture handlers may call it.
func signIn(t *testing.T, a *app.App, apiURL, accessToken string, expiresIn time.Duration) {
	t.Helper()
	err := a.Store.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		p, ok := c.Profile(a.Profile.Name)
		if !ok {
			return false, false, errors.New("profile missing")
		}
		p.APIURL = apiURL
		p.Credential = "oidc"
		pc := cr.Profiles[a.Profile.Name]
		pc.KeySession = uuid.NewString()
		pc.WorkloadKeys, pc.PlatformTokens, pc.Token = nil, nil, ""
		pc.OIDC = &config.Tokens{AccessToken: accessToken, RefreshToken: "rt-" + accessToken, ExpiresAt: time.Now().Add(expiresIn)}
		cr.Profiles[a.Profile.Name] = pc
		return true, true, nil
	})
	if err != nil {
		t.Errorf("sign in: %v", err)
	}
}

// requireNoneOf fails when api received any of the given credentials.
func requireNoneOf(t *testing.T, api *bindingAPI, credentials ...string) {
	t.Helper()
	for _, got := range api.credentials() {
		require.NotContains(t, credentials, got, "a credential saved for another API reached this one")
	}
}

func TestSavedLoginIsNotSentToThePreviousAPIAfterReloginElsewhere(t *testing.T) {
	// Given an invocation that loaded the profile for API A, and a login that
	// then signs the same profile in to API B.
	apiA, apiB := newBindingAPI(t, false), newBindingAPI(t, false)
	a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Hour)
	signIn(t, a, apiB.srv.URL, "jwt-b", time.Hour)

	// When the invocation needs its credential, an account client or a key.
	_, credentialErr := a.Credential(t.Context())
	_, clientErr := a.Client(t.Context())
	_, workloadErr := WorkloadCredential(t.Context(), a, lifecycleProject, "")

	// Then each is refused before any request, and A receives nothing of B's.
	for _, err := range []error{credentialErr, clientErr, workloadErr} {
		require.Error(t, err)
		require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
	}
	require.Contains(t, credentialErr.Error(), apiB.srv.URL)
	requireNoneOf(t, apiA, "jwt-b", "rt-jwt-b")
	require.Empty(t, apiA.credentials())
}

func TestExpiredSavedLoginIsNotRefreshedAtThePreviousAPI(t *testing.T) {
	// Given an invocation for API A, and a re-login to API B whose access
	// token is about to expire.
	apiA, apiB := newBindingAPI(t, false), newBindingAPI(t, false)
	a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Hour)
	signIn(t, a, apiB.srv.URL, "jwt-b", time.Second)

	// When the invocation resolves its access token.
	_, err := AccessToken(t.Context(), a)

	// Then neither A nor the issuer A names receives B's refresh token, and
	// the saved tokens are unchanged.
	require.Error(t, err)
	require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
	requireNoneOf(t, apiA, "jwt-b", "rt-jwt-b")
	cr, err := a.Store.LoadCredentials()
	require.NoError(t, err)
	require.Equal(t, "jwt-b", cr.Profiles[a.Profile.Name].OIDC.AccessToken)
}

func TestSavedLoginIsNotExchangedAtThePreviousAPI(t *testing.T) {
	// Given API A issues platform tokens, and the profile is signed in to B
	// after the invocation loaded it for A.
	apiA, apiB := newBindingAPI(t, true), newBindingAPI(t, true)
	a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Hour)
	signIn(t, a, apiB.srv.URL, "jwt-b", time.Hour)

	// When the invocation asks for a platform token.
	_, _, err := PlatformToken(t.Context(), a, lifecycleProject, "")

	// Then B's login is never exchanged at A.
	require.Error(t, err)
	require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
	requireNoneOf(t, apiA, "jwt-b", "rt-jwt-b")
	require.Zero(t, apiA.exchanges)
}

// writeStoreFiles writes config.yaml and credentials.yaml as given, the way
// a profile looks on disk.
func writeStoreFiles(t *testing.T, dir, configYAML, credentialsYAML string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(configYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "credentials.yaml"), []byte(credentialsYAML), 0o600))
}

func loadStoreApp(t *testing.T, dir string) *app.App {
	t.Helper()
	a, err := app.Load(app.Globals{}, io.Discard, io.Discard, func(key string) string {
		if key == "DAYTONA_CONFIG_DIR" {
			return dir
		}
		return ""
	})
	require.NoError(t, err)
	Install(a)
	InstallPlatformToken(a)
	InstallWorkload(a)
	return a
}

func TestSavedCredentialForAnotherAPIThanTheProfileIsRefused(t *testing.T) {
	// Given the state an interrupted login leaves: the credentials were saved
	// for API B, while the profile still names API A.
	apiA, apiB := newBindingAPI(t, true), newBindingAPI(t, true)
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct{ name, credential string }{
		{"login", "    oidc:\n      access_token: jwt-b\n      refresh_token: rt-jwt-b\n      expires_at: " + expires + "\n"},
		{"token", "    token: static-b\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeStoreFiles(t, dir,
				"active_profile: default\nprofiles:\n  - name: default\n    api_url: "+apiA.srv.URL+"\n    org_id: "+lifecycleOrg+"\n    project_by_org:\n      "+lifecycleOrg+": "+lifecycleProject+"\n",
				"profiles:\n  default:\n    api_url: "+apiB.srv.URL+"\n    key_session: s1\n"+tc.credential)
			a := loadStoreApp(t, dir)

			// When a command needs the credential.
			_, err := a.Client(t.Context())
			_, _, workloadErr := a.WorkloadClient(t.Context(), nil)

			// Then it is refused before any request.
			require.Error(t, err)
			require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
			require.Error(t, workloadErr)
			require.Empty(t, apiA.credentials())
		})
	}
}

func TestSavedCredentialWithoutAnOriginBelongsToTheProfileURL(t *testing.T) {
	// Given credentials saved by an earlier release, which carry no API URL.
	apiA := newBindingAPI(t, false)
	dir := t.TempDir()
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	writeStoreFiles(t, dir,
		"active_profile: default\nprofiles:\n  - name: default\n    api_url: "+apiA.srv.URL+"\n",
		"profiles:\n  default:\n    oidc:\n      access_token: jwt-a\n      expires_at: "+expires+"\n")
	a := loadStoreApp(t, dir)

	// When a command needs the credential.
	cred, err := a.Credential(t.Context())

	// Then the login keeps working against the profile's API URL.
	require.NoError(t, err)
	require.Equal(t, "jwt-a", cred)
}

func TestLoginReplacementDuringExchangeDiscardsThePlatformToken(t *testing.T) {
	// Given a platform-token exchange in flight when the same profile is
	// signed in again (another account, same API).
	apiA := newBindingAPI(t, true)
	a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Hour)
	apiA.onToken = func() { signIn(t, a, apiA.srv.URL, "jwt-other", time.Hour) }

	// When the exchange returns.
	token, ok, err := PlatformToken(t.Context(), a, lifecycleProject, "")

	// Then its token is neither returned nor saved for the new login.
	require.Error(t, err)
	require.Equal(t, cerr.ExitAuth, cerr.ExitCode(err))
	require.False(t, ok)
	require.Empty(t, token)
	cr, err := a.Store.LoadCredentials()
	require.NoError(t, err)
	require.Empty(t, cr.Profiles[a.Profile.Name].PlatformTokens)
	require.Equal(t, "jwt-other", cr.Profiles[a.Profile.Name].OIDC.AccessToken)
}

func TestLogoutDuringExchangeWritesNoPlatformToken(t *testing.T) {
	// Given a platform-token exchange in flight when the profile logs out.
	apiA := newBindingAPI(t, true)
	a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Hour)
	apiA.onToken = func() {
		if err := Logout(t.Context(), a); err != nil {
			t.Errorf("logout: %v", err)
		}
	}

	// When the exchange returns.
	token, _, err := PlatformToken(t.Context(), a, lifecycleProject, "")

	// Then nothing is written back and nothing is returned.
	require.Error(t, err)
	require.Empty(t, token)
	cr, err := a.Store.LoadCredentials()
	require.NoError(t, err)
	require.NotContains(t, cr.Profiles, a.Profile.Name)
}

func TestPlatformTokenCachedByAnotherLoginIsNotReused(t *testing.T) {
	for _, session := range []string{"earlier-session", ""} {
		t.Run("session "+strconv.Quote(session), func(t *testing.T) {
			// Given a cached platform token that belongs to an earlier login
			// session of the profile, or carries no session (as written by
			// earlier releases).
			apiA := newBindingAPI(t, true)
			a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Hour)
			require.NoError(t, a.Store.Update(func(_ *config.Config, cr *config.Credentials) (bool, bool, error) {
				pc := cr.Profiles[a.Profile.Name]
				require.NotEqual(t, session, pc.KeySession)
				pc.PlatformTokens = []config.PlatformToken{{ProjectID: lifecycleProject, Token: "earlier-login", ExpiresAt: time.Now().Add(4 * time.Minute), APIURL: apiA.srv.URL, Session: session}}
				cr.Profiles[a.Profile.Name] = pc
				return false, true, nil
			}))

			// When the invocation asks for a platform token.
			token, ok, err := PlatformToken(t.Context(), a, lifecycleProject, "")

			// Then it exchanges its own login's token instead.
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, "platform-token", token)
			require.Equal(t, 1, apiA.exchanges)
		})
	}
}

func TestRefreshedLoginIsNotSavedAfterReloginElsewhere(t *testing.T) {
	// Given a refresh in flight at API A's issuer when the profile is signed
	// in to API B.
	apiA, apiB := newBindingAPI(t, false), newBindingAPI(t, false)
	a := bindingApp(t, apiA.srv.URL, "jwt-a", time.Second)
	var once sync.Once
	wrapped := apiA.srv.Config.Handler
	apiA.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/idp/token" {
			once.Do(func() { signIn(t, a, apiB.srv.URL, "jwt-b", time.Hour) })
		}
		wrapped.ServeHTTP(w, r)
	})

	// When the refresh returns.
	_, err := AccessToken(t.Context(), a)

	// Then A's refreshed tokens do not replace B's login.
	require.Error(t, err)
	cr, err := a.Store.LoadCredentials()
	require.NoError(t, err)
	require.Equal(t, "jwt-b", cr.Profiles[a.Profile.Name].OIDC.AccessToken)
}
