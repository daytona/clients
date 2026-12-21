// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/config"
)

func staticCred(k string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return k, nil }
}

// SetCredentialResolver installs the profile-credential resolver (auth pkg)
// unless an explicit credential already won.
func (a *App) SetCredentialResolver(source string, fn func(ctx context.Context) (string, error)) {
	if a.credentialFn != nil {
		return
	}
	a.CredentialSource = source
	a.credentialFn = fn
	a.savedCredential = true
}

// credentialURLError refuses the profile's saved credential when this
// invocation's API URL is not the one it was issued for: it is never sent,
// refreshed or exchanged at another URL. An explicit credential (--api-key /
// DAYTONA_API_KEY) is the way to call another API.
func (a *App) credentialURLError() error {
	if !a.savedCredential || sameAPIURL(a.APIURL(), a.savedAPIURL) {
		return nil
	}
	return cerr.Usage("profile %q's saved credential was issued for %s; it is not sent to %s", a.Profile.Name, a.savedAPIURL, a.APIURL()).
		WithHint("pass --api-key / DAYTONA_API_KEY for that API, sign in there with `daytona login --api-url %s --profile NAME`, or drop --api-url / DAYTONA_V2_API_URL", a.APIURL())
}

// SavedCredentialOrigin is the API URL the profile's saved credential pc was
// saved for: the one saved with it, else (credentials saved by earlier
// releases) the profile's saved API URL in c.
func SavedCredentialOrigin(c *config.Config, profile string, pc config.ProfileCredentials) string {
	if strings.TrimSpace(pc.APIURL) != "" {
		return resolveAPIURL(pc.APIURL)
	}
	if c != nil {
		if p, ok := c.Profile(profile); ok {
			return resolveAPIURL(p.APIURL)
		}
	}
	return DefaultAPIURL
}

// CheckSavedCredential refuses the profile's saved credential pc, read with
// c under the store lock, when it was saved for another API URL than this
// invocation's: the profile was signed in to another API after this
// invocation loaded it, or a login stopped between its two writes.
func (a *App) CheckSavedCredential(c *config.Config, pc config.ProfileCredentials) error {
	origin := SavedCredentialOrigin(c, a.Profile.Name, pc)
	if sameAPIURL(origin, a.APIURL()) {
		return nil
	}
	return cerr.New(cerr.ExitAuth, "profile %q's saved credential is for %s; it is not sent to %s", a.Profile.Name, origin, a.APIURL()).
		WithHint("the profile was signed in to another API: run the command again, or sign in to %s with `daytona login --profile %s`", a.APIURL(), a.Profile.Name)
}

// SavedLogin identifies the saved credential this invocation follows: the
// profile's login session or saved token, the API URL it was saved for and
// the account the profile's context was saved for. It changes when the
// profile is signed in again (also when login's second write selects the new
// account's organization) or logged out, and is empty for an explicit
// credential, which the profile cannot change.
func (a *App) SavedLogin() (string, error) {
	if a.HasExplicitCredential() {
		return "", nil
	}
	var id string
	err := a.Store.Update(func(c *config.Config, cr *config.Credentials) (bool, bool, error) {
		id = a.savedLoginID(c, cr)
		return false, false, nil
	})
	return id, err
}

func (a *App) savedLoginID(c *config.Config, cr *config.Credentials) string {
	identity := ""
	if p, ok := c.Profile(a.Profile.Name); ok {
		identity = p.Identity
	}
	pc, ok := cr.Profiles[a.Profile.Name]
	if !ok || (pc.OIDC == nil && pc.Token == "") {
		return "none\n" + identity
	}
	token := sha256.Sum256([]byte(pc.Token))
	return strings.Join([]string{SavedCredentialOrigin(c, a.Profile.Name, pc), pc.KeySession, hex.EncodeToString(token[:]), identity}, "\n")
}

// RecordLoadedLogin records which saved login this App was loaded with: the
// profile as Load read it and the credentials cr the saved credential was
// installed from. A long-running process compares it with SavedLogin to
// notice a login that happened after it started.
func (a *App) RecordLoadedLogin(cr *config.Credentials) {
	if a.HasExplicitCredential() || a.Config == nil {
		return
	}
	id := a.savedLoginID(a.Config, cr)
	a.loadedLogin = &id
}

// LoadedLogin returns what RecordLoadedLogin recorded (ok=false: nothing).
func (a *App) LoadedLogin() (string, bool) {
	if a.loadedLogin == nil {
		return "", false
	}
	return *a.loadedLogin, true
}

// ReloadSavedProfile makes a long-running process (`daytona mcp`) follow the
// profile after its login changed: it reads the profile's saved organization
// and project again (keeping --org / --project and their variables), forgets
// what it learned about the previous credential, and installs the saved
// credential that is there now, whatever its kind. The API URL stays the
// invocation's, so a credential saved for another API is still refused. An
// explicit credential is left as it is.
func (a *App) ReloadSavedProfile() error {
	if a.HasExplicitCredential() {
		return nil
	}
	cfg, err := a.Store.LoadConfig()
	if err != nil {
		return err
	}
	a.Config = cfg
	saved := config.Profile{Name: a.Profile.Name}
	if p, ok := cfg.Profile(a.Profile.Name); ok {
		saved = *p
	}
	if !a.orgPinned {
		a.Profile.OrgID = saved.OrgID
		a.orgFromOverride, a.orgIDResolved = false, false
		projects := make(map[string]string, len(saved.ProjectByOrg)+1)
		for org, project := range saved.ProjectByOrg {
			projects[org] = project
		}
		if a.projectOverride != "" {
			projects[a.Profile.OrgID] = a.projectOverride
		}
		a.Profile.ProjectByOrg = projects
	} else if a.projectOverride == "" {
		a.Profile.ProjectByOrg = map[string]string{a.Profile.OrgID: saved.ProjectByOrg[a.Profile.OrgID]}
	}
	a.Profile.Identity, a.Profile.Credential, a.Profile.OIDCClientID = saved.Identity, saved.Credential, saved.OIDCClientID
	a.staticKeyProject = nil
	a.CredentialSource, a.credentialFn, a.savedCredential = "", nil, false
	if a.ReinstallSavedCredential != nil {
		a.ReinstallSavedCredential()
	}
	return nil
}

// ClientWithCredential returns an API client for this invocation's API URL
// that sends cred, a credential the caller resolved from the saved profile.
func (a *App) ClientWithCredential(cred string) (*api.Client, error) {
	if err := a.credentialURLError(); err != nil {
		return nil, err
	}
	if err := a.checkCredential(cred); err != nil {
		return nil, err
	}
	return a.newClient(a.APIURL(), cred), nil
}

// ReplaceCredentialResolver installs a resolver unconditionally. Used only by
// `login`, whose whole purpose is to change the credential for the rest of
// the invocation (the context-setup calls that follow must use the tokens
// just saved, not a previously stored static credential).
func (a *App) ReplaceCredentialResolver(source string, fn func(ctx context.Context) (string, error)) {
	a.CredentialSource = source
	a.credentialFn = fn
	a.savedCredential = true
	a.savedAPIURL = a.APIURL()
}

// HasExplicitCredential reports whether --api-key / DAYTONA_API_KEY was given.
func (a *App) HasExplicitCredential() bool {
	return a.CredentialSource == "flag" || a.CredentialSource == "env"
}

// SessionCredential reports whether this invocation's credential is a login
// session: the profile's saved login, or a bearer shaped like a JWT passed
// with --api-key or DAYTONA_API_KEY. Routes that admit only a login session
// (user_jwt) refuse every API key with a 401, so callers send them only this.
func (a *App) SessionCredential(ctx context.Context) bool {
	switch a.CredentialSource {
	case "profile-oidc":
		return true
	case "flag", "env", "profile-token":
		cred, err := a.Credential(ctx)
		return err == nil && LooksLikeJWT(strings.TrimSpace(cred))
	}
	return false
}

// LooksLikeJWT reports whether s has a JWT's shape: three non-empty
// base64url segments separated by dots. Daytona API keys contain no dot.
func LooksLikeJWT(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, ch := range part {
			if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return false
			}
		}
	}
	return true
}

// ErrNotLoggedIn is wrapped by the error for an invocation with no
// credential at all, so a command can tailor its hint.
var ErrNotLoggedIn = errors.New("not logged in")

// notLoggedIn is the error for an invocation with no credential at all. When
// the only configuration is the 0.x CLI's, the hint says so.
func (a *App) notLoggedIn() error {
	return &cerr.Error{Code: cerr.ExitAuth, Msg: "not logged in", Err: ErrNotLoggedIn, Hint: a.WithLegacyConfigHint("run `daytona login`, or pass --api-key / set DAYTONA_API_KEY")}
}

// WithLegacyConfigHint appends LegacyConfigHint to hint when there is one.
func (a *App) WithLegacyConfigHint(hint string) string {
	if legacy := a.LegacyConfigHint(); legacy != "" {
		return hint + "; " + legacy
	}
	return hint
}

// LegacyCLIInstall says where the 0.x CLI, available as `daytona-v0`, comes from.
const LegacyCLIInstall = "Homebrew: `brew install daytonaio/cli/daytona@0`"

// LegacyConfigHint points at the 0.x CLI when this CLI has no saved profile
// and the 0.x CLI's config.json exists, and is empty otherwise. Profile
// selection does not change: the 0.x file is never read.
func (a *App) LegacyConfigHint() string {
	if a.Config == nil || len(a.Config.Profiles) > 0 {
		return ""
	}
	getenv := a.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	path, ok := config.LegacyConfigFile(getenv)
	if !ok {
		return ""
	}
	return fmt.Sprintf("found the 0.x CLI's configuration (%s), which this CLI does not read; the 0.x CLI is available as `daytona-v0` ("+LegacyCLIInstall+")", path)
}

// Credential returns the bearer for this invocation.
func (a *App) Credential(ctx context.Context) (string, error) {
	if err := a.credentialURLError(); err != nil {
		return "", err
	}
	if a.credentialFn == nil {
		return "", a.notLoggedIn()
	}
	cred, err := a.credentialFn(ctx)
	if err != nil {
		return "", err
	}
	if err := a.checkCredential(cred); err != nil {
		return "", err
	}
	return cred, nil
}

// checkCredential refuses a credential that is not printable ASCII
// (api.CredentialProblem) before any request, naming where it came from but
// never its value. A static credential is otherwise sent exactly as given.
func (a *App) checkCredential(cred string) error {
	problem := api.CredentialProblem(cred)
	if problem == "" {
		return nil
	}
	switch a.CredentialSource {
	case "flag":
		return cerr.Usage("--api-key contains %s", problem).
			WithHint("pass the credential without it (the value is never printed)")
	case "env":
		return cerr.Usage("DAYTONA_API_KEY contains %s", problem).
			WithHint("check how DAYTONA_API_KEY is set: a value read from a file can keep its line break (the value is never printed)")
	case "profile-token":
		return cerr.Usage("profile %q's saved credential contains %s", a.Profile.Name, problem).
			WithHint("save it again with `daytona login --token`, or sign in with `daytona login`")
	}
	return cerr.Usage("the login's access token contains %s", problem).
		WithHint("sign in again with `daytona login`")
}

// Client returns an authenticated API client against the profile's base URL.
func (a *App) Client(ctx context.Context) (*api.Client, error) {
	base := a.APIURL()
	cred, err := a.Credential(ctx)
	if err != nil {
		return nil, err
	}
	c := api.New(base, cred, Version)
	if a.Globals.Debug {
		c.Debug = func(format string, args ...any) { fmt.Fprintf(a.Stderr, "debug: "+format+"\n", args...) }
	}
	return c, nil
}

// WorkloadClient returns a client for sandbox/toolbox routes of the selected
// project: the explicit/static credential as-is, or the OIDC profile's
// cached/minted project key. `pick` is the interactive project picker.
func (a *App) WorkloadClient(ctx context.Context, pick func(ctx context.Context) (string, error)) (*api.Client, string, error) {
	base := a.APIURL()
	if err := a.credentialURLError(); err != nil {
		return nil, "", err
	}
	if a.HasExplicitCredential() || a.CredentialSource == "profile-token" {
		// A static credential is sent as-is on every route, and the server's
		// answer stands: the CLI never mints, caches or substitutes another
		// key for it, and never falls back to a saved login. Usually it IS a
		// project key, bound server-side to its project, so no project
		// selection is required.
		cred, err := a.Credential(ctx)
		if err != nil {
			return nil, "", err
		}
		project, err := a.resolveSelectedProject(ctx)
		if err != nil {
			return nil, "", err
		}
		if err := a.checkStaticKeyProject(ctx, project); err != nil {
			return nil, "", err
		}
		return a.newClient(base, cred), project, nil
	}
	// "Not logged in" is the root cause when there is no credential at all;
	// report it (exit 3) before asking for a project (exit 2), so an agent
	// gets the actionable diagnosis first.
	if a.CredentialSource == "" || a.WorkloadCredentialFn == nil {
		return nil, "", a.notLoggedIn()
	}
	project, err := a.RequireProject(ctx, pick)
	if err != nil {
		return nil, "", err
	}
	// Platform token first: on an issuer
	// deployment the login's JWT is exchanged for a 300 s project-scoped
	// token — the same bearer the dashboard uses — instead of minting a
	// long-lived key. A 401 on it (expired between check and use, or the
	// signing key rotated) drops it and exchanges once more; a 403 is a
	// permission answer under the caller's own effective permissions and
	// stands. Not an issuer → the key path below.
	if a.PlatformTokenFn != nil {
		tok, ok, err := a.PlatformTokenFn(ctx, project, "")
		if err != nil {
			return nil, "", err
		}
		if ok {
			c := a.newClient(base, tok)
			// The refused token is the client's current one, which a
			// long command (a copy that re-arms it) may have replaced
			// since: drop that one, not the first.
			c.OnUnauthorized = func(ctx context.Context, rejected string) (string, error) {
				fresh, _, err := a.PlatformTokenFn(ctx, project, rejected)
				return fresh, err
			}
			return c, project, nil
		}
	}
	return a.workloadKeyClient(ctx, base, project)
}

// StaticKeyProjectContext describes the static credential's project once per
// invocation (ok=false when it is not a project API key, or no describer is
// installed).
func (a *App) StaticKeyProjectContext(ctx context.Context) (StaticKeyProject, bool, error) {
	if a.StaticKeyProjectFn == nil {
		return StaticKeyProject{}, false, nil
	}
	if a.staticKeyProject == nil {
		project, ok, err := a.StaticKeyProjectFn(ctx)
		a.staticKeyProject = &staticKeyProjectResult{project: project, ok: ok, err: err}
	}
	r := a.staticKeyProject
	return r.project, r.ok, r.err
}

// checkStaticKeyProject refuses a --project / DAYTONA_PROJECT that names
// another project than the one a project API key acts in: the server would
// act in the key's project whatever the selection says.
func (a *App) checkStaticKeyProject(ctx context.Context, selected string) error {
	if !a.projectFromOverride || selected == "" {
		return nil
	}
	key, ok, err := a.StaticKeyProjectContext(ctx)
	if err != nil || !ok {
		return err
	}
	if strings.EqualFold(selected, key.ID) || strings.EqualFold(selected, key.Name) {
		return nil
	}
	return cerr.Usage("--project %q is not the project this API key acts in (%s, %s)", selected, key.Name, key.ID).
		WithHint("a project API key always acts in its own project: drop --project / DAYTONA_PROJECT, or use a key of project %s", selected)
}

// workloadKeyClient returns a client that uses a project key for the
// selected project; the CLI sends sandbox requests (and mints sandbox access
// tokens for the toolbox) with it when it cannot use the login's platform
// token, and signs `sandbox cp` transfers with it.
func (a *App) workloadKeyClient(ctx context.Context, base, project string) (*api.Client, string, error) {
	// Cache first (no GET /orgs or key-mint request): use an unexpired key
	// the login minted earlier. Its
	// ceiling may be narrower than the org's CURRENT ceiling — widening
	// never fails a call that was already allowed, and a call the wider
	// ceiling would newly allow answers 403, which routes back here to drop
	// the key and mint under the current ceiling (one retry, then the 403
	// stands). The key expires with the JWT, bounding the drift.
	if a.CachedWorkloadKeyFn != nil {
		if cached := a.CachedWorkloadKeyFn(project); cached != "" {
			c := a.newClient(base, cached)
			c.RetryForbidden = true
			c.OnUnauthorized = func(ctx context.Context, rejected string) (string, error) {
				return a.WorkloadCredentialFn(ctx, project, rejected)
			}
			return c, project, nil
		}
	}
	cred, err := a.WorkloadCredentialFn(ctx, project, "")
	if err != nil {
		return nil, "", err
	}
	// A fresh key is authoritative: a 401/403 on it is an error, not a
	// re-mint loop.
	return a.newClient(base, cred), project, nil
}

// SigningClient returns the client that mints pre-signed toolbox file URLs
// (`POST /sandboxes/{id}/files/sign`) for `sandbox cp`: the explicit or
// profile credential as is, else a project key minted under the login,
// against the API base URL.
func (a *App) SigningClient(ctx context.Context, apiClient *api.Client, project string) (*api.Client, error) {
	if a.HasExplicitCredential() || a.CredentialSource == "profile-token" || a.PlatformTokenFn == nil || project == "" {
		return apiClient, nil
	}
	keyed, _, err := a.workloadKeyClient(ctx, apiClient.BaseURL, project)
	if err != nil {
		return nil, err
	}
	keyed.Debug = apiClient.Debug
	keyed.ConfiguredURL = apiClient.ConfiguredURL
	return keyed, nil
}

func (a *App) newClient(base, cred string) *api.Client {
	c := api.New(base, cred, Version)
	if a.Globals.Debug {
		c.Debug = func(format string, args ...any) { fmt.Fprintf(a.Stderr, "debug: "+format+"\n", args...) }
	}
	return c
}

// AnonClient returns an unauthenticated client (GET /config, OIDC discovery).
func (a *App) AnonClient() *api.Client {
	return api.New(a.APIURL(), "", Version)
}
