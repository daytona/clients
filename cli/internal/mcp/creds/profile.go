// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
)

// Profile serializes the CLI's mutable credential hooks, never network tool calls.
type Profile struct {
	app         *app.App
	mu          sync.Mutex
	project     Project
	rejected    string
	current     string
	resolver    *SandboxResolver
	permissions *Cache[[32]byte, bool]
	// login identifies the saved login the cached state belongs to, and
	// generation counts its changes (app.App.SavedLogin).
	login      string
	followed   bool
	generation uint64
}

func NewProfile(a *app.App) *Profile {
	p := &Profile{app: a, permissions: NewCache[[32]byte, bool](1)}
	p.resolver = NewSandboxResolver(p)
	// The baseline is the login the App was loaded with at process start,
	// so a login between start and the first tool call is followed too.
	p.login, p.followed = a.LoadedLogin()
	return p
}

func (p *Profile) Kind() Kind {
	// The credential kind can change when the profile's login changes.
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.app.HasExplicitCredential() || p.app.CredentialSource == "profile-token" {
		return KindAPIKey
	}
	return KindProfile
}
func (p *Profile) Project() Project {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.project
}

func (p *Profile) API(ctx context.Context) (*api.Client, error) {
	c, _, err := p.apiGeneration(ctx)
	return c, err
}

// apiGeneration returns a client with the login generation its credential
// belongs to. When the profile's saved login changed since the last call (a
// new login or a logout in another invocation), every sandbox token, route
// and permission obtained under the previous login is dropped first.
func (p *Profile) apiGeneration(ctx context.Context) (*api.Client, uint64, error) {
	ctx = WithClientIdentity(ctx, ClientIdentity(ctx))
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.app
	for attempt := 0; ; attempt++ {
		before, err := a.SavedLogin()
		if err != nil {
			return nil, 0, err
		}
		if err := p.follow(before); err != nil {
			return nil, 0, err
		}
		c, token, err := p.resolve(ctx)
		if err != nil {
			return nil, 0, err
		}
		after, err := a.SavedLogin()
		if err != nil {
			return nil, 0, err
		}
		// The credential belongs to this login only when no other login
		// was saved while it was resolved.
		if after == before {
			return p.client(ctx, c, token), p.generation, nil
		}
		if err := p.follow(after); err != nil {
			return nil, 0, err
		}
		if attempt == 2 {
			return nil, 0, errLoginChanged
		}
	}
}

// resolve returns the CLI's workload client and the credential to send,
// renewing one the API refused.
func (p *Profile) resolve(ctx context.Context) (*api.Client, string, error) {
	a := p.app
	// WorkloadClient performs the saved-URL binding and static-key project check.
	// Its mutable client is discarded; only its resolved credential is used.
	c, project, err := a.WorkloadClient(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	p.project = Project{ID: project, OrgID: a.Profile.OrgID, Name: project}
	static := a.HasExplicitCredential() || a.CredentialSource == "profile-token"
	token := c.Credential
	if static {
		key, ok, keyErr := a.StaticKeyProjectContext(ctx)
		if keyErr != nil {
			return nil, "", keyErr
		}
		if ok {
			p.project = Project{ID: key.ID, Name: key.Name, OrgID: key.OrgID}
		}
	} else if p.rejected != "" {
		switch {
		case a.PlatformTokenFn != nil:
			fresh, ok, refreshErr := a.PlatformTokenFn(ctx, project, p.rejected)
			if refreshErr != nil {
				return nil, "", refreshErr
			}
			if ok {
				token = fresh
			} else if a.WorkloadCredentialFn != nil {
				token, err = a.WorkloadCredentialFn(ctx, project, p.rejected)
			}
		case a.WorkloadCredentialFn != nil:
			token, err = a.WorkloadCredentialFn(ctx, project, p.rejected)
		default:
			return nil, "", cerr.New(cerr.ExitAuth, "run `daytona login` to renew this credential")
		}
		if err != nil {
			return nil, "", err
		}
		p.rejected = ""
	}
	return c, token, nil
}

func (p *Profile) client(ctx context.Context, c *api.Client, token string) *api.Client {
	fresh := api.New(c.BaseURL, token, app.Version)
	fresh.ConfiguredURL = c.ConfiguredURL
	httpClient := *c.HTTP
	httpClient.Timeout = 0
	fresh.HTTP = &httpClient
	SetIdentity(ctx, fresh)
	fresh.HTTP.Transport = profileTransport{profile: p, next: fresh.HTTP.Transport, retryForbidden: c.RetryForbidden}
	p.current = token
	// A call served from cached sandbox access sends no API request, so the
	// credential is recorded for this request's redaction here, not only when
	// the transport sends it.
	ObserveToken(ctx, token)
	return fresh
}

func (p *Profile) loginGeneration() (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	login, err := p.app.SavedLogin()
	if err != nil {
		return 0, err
	}
	if err := p.follow(login); err != nil {
		return 0, err
	}
	return p.generation, nil
}

// follow moves the cached state to login, dropping it when login is not the
// one it was obtained under, and makes the App follow the profile's current
// login, organization and project. Without a recorded baseline (an App not
// loaded through auth.Install), the first call only records one. login is
// recorded only once the reload succeeded, so a failed reload is tried again
// by the next call.
func (p *Profile) follow(login string) error {
	if !p.followed {
		p.login, p.followed = login, true
		return nil
	}
	if login == p.login {
		return nil
	}
	p.generation++
	p.rejected, p.current = "", ""
	p.permissions.Clear()
	p.resolver.reset(p.generation)
	if err := p.app.ReloadSavedProfile(); err != nil {
		return err
	}
	p.login = login
	return nil
}

func (p *Profile) APIForRegion(ctx context.Context, base string) (*api.Client, error) {
	c, err := p.API(ctx)
	if err != nil {
		return nil, err
	}
	return c.WithBaseURL(base), nil
}

func (p *Profile) InvalidateAPI(rejected string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if rejected == p.current && !p.app.HasExplicitCredential() && p.app.CredentialSource != "profile-token" {
		p.rejected = rejected
	}
}

func (p *Profile) Sandbox(ctx context.Context, id string) (SandboxAccess, error) {
	return p.resolver.Sandbox(ctx, id)
}
func (p *Profile) InvalidateSandbox(id, rejected string) { p.resolver.InvalidateSandbox(id, rejected) }
func (p *Profile) ForgetSandbox(id string)               { p.resolver.ForgetSandbox(id) }

func statusOf(err error) int {
	var ae *api.APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// Do retries an API operation once only for a refused derived credential.
// API 401s are authorization refusals before the operation is dispatched.
func Do(ctx context.Context, c Credentials, action func(*api.Client) error) error {
	client, err := c.API(ctx)
	if err != nil {
		return err
	}
	err = action(client)
	if !Unauthorized(err) || c.Kind() == KindAPIKey || clientOwnsRetries(client) {
		return err
	}
	c.InvalidateAPI(client.Credential)
	rejected := client.Credential
	client, refreshErr := c.API(ctx)
	if refreshErr != nil {
		return fmt.Errorf("refresh API credential: %w", refreshErr)
	}
	if client.Credential == "" || client.Credential == rejected {
		return err
	}
	return action(client)
}
