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
}

func NewProfile(a *app.App) *Profile {
	p := &Profile{app: a, permissions: NewCache[[32]byte, bool](1)}
	p.resolver = NewSandboxResolver(p)
	return p
}

func (p *Profile) Kind() Kind {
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
	ctx = WithClientIdentity(ctx, ClientIdentity(ctx))
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.app
	// WorkloadClient performs the saved-URL binding and static-key project check.
	// Its mutable client is discarded; only its resolved credential is used.
	c, project, err := a.WorkloadClient(ctx, nil)
	if err != nil {
		return nil, err
	}
	p.project = Project{ID: project, OrgID: a.Profile.OrgID, Name: project}
	static := a.HasExplicitCredential() || a.CredentialSource == "profile-token"
	token := c.Credential
	if static {
		key, ok, keyErr := a.StaticKeyProjectContext(ctx)
		if keyErr != nil {
			return nil, keyErr
		}
		if ok {
			p.project = Project{ID: key.ID, Name: key.Name, OrgID: key.OrgID}
		}
	} else if p.rejected != "" {
		switch {
		case a.PlatformTokenFn != nil:
			fresh, ok, refreshErr := a.PlatformTokenFn(ctx, project, p.rejected)
			if refreshErr != nil {
				return nil, refreshErr
			}
			if ok {
				token = fresh
			} else if a.WorkloadCredentialFn != nil {
				token, err = a.WorkloadCredentialFn(ctx, project, p.rejected)
			}
		case a.WorkloadCredentialFn != nil:
			token, err = a.WorkloadCredentialFn(ctx, project, p.rejected)
		default:
			return nil, cerr.New(cerr.ExitAuth, "run `daytona login` to renew this credential")
		}
		if err != nil {
			return nil, err
		}
		p.rejected = ""
	}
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
	return fresh, nil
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
