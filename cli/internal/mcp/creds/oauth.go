// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/daytona/clients/cli/internal/api"
)

// OAuth is a request-scoped verified bearer backed by process-wide caches.
type OAuth struct {
	auth      *Authenticator
	bearer    string
	claims    oauthClaims
	requested string
	mu        sync.Mutex
	project   Project
	refusal   error
}

func (a *Authenticator) authenticateOAuth(ctx context.Context, bearer, project string) (Credentials, LogIdentity, error) {
	claims, err := a.oauth.verify(ctx, bearer, a.options.MCPAudience)
	if err != nil {
		return nil, LogIdentity{}, err
	}
	if id, parseErr := uuid.Parse(project); parseErr == nil {
		project = id.String()
	}
	provider := &OAuth{auth: a, bearer: bearer, claims: claims, requested: project, project: Project{ID: project}}
	_, err = provider.token(ctx)
	if err != nil {
		switch statusOf(err) {
		case http.StatusForbidden, http.StatusNotFound:
			if a.options.RequiredScope != "" && refusedForScope(err) && !claims.grants(a.options.RequiredScope) {
				// The platform says the scope is missing, and the client's
				// own token lacks it, so authorizing again can help: say so
				// in the form clients act on, rather than as a tool error.
				// Any other refusal keeps its own message.
				return nil, LogIdentity{}, insufficientScope()
			}
			// The bearer is authentic. Surface project admission errors through
			// tools/call rather than prompting an unrelated OAuth login loop.
			provider.refusal = &ExchangeRefusal{Err: err}
		case http.StatusUnauthorized:
			return nil, LogIdentity{}, invalidBearer()
		case http.StatusTooManyRequests:
			return nil, LogIdentity{}, authLimited(apiRetryAfter(err))
		default:
			if failure, ok := err.(*AuthenticationError); ok {
				return nil, LogIdentity{}, failure
			}
			return nil, LogIdentity{}, authUnavailable()
		}
	}
	resolved := provider.Project()
	return provider, LogIdentity{Kind: KindOAuth, ID: claims.Subject, ClientID: claims.ClientID,
		OrgID: resolved.OrgID, ProjectID: resolved.ID}, nil
}

func (*OAuth) Kind() Kind { return KindOAuth }

func (o *OAuth) Project() Project {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.project
}

func (o *OAuth) token(ctx context.Context) (*oauthProjectToken, error) {
	ObserveToken(ctx, o.bearer)
	if o.refusal != nil {
		return nil, o.refusal
	}
	token, err := o.auth.oauth.projectToken(ctx, o)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	o.project = token.project
	o.mu.Unlock()
	return token, nil
}

func (o *OAuth) API(ctx context.Context) (*api.Client, error) {
	return o.APIForRegion(ctx, o.auth.options.APIBase)
}

func (o *OAuth) APIForRegion(ctx context.Context, base string) (*api.Client, error) {
	token, err := o.token(ctx)
	if err != nil {
		return nil, err
	}
	client := o.auth.apiClient(ctx, token.token, base)
	client.HTTP.Transport = oauthRetryTransport{provider: o,
		next: callerTransport{next: client.HTTP.Transport}}
	// Regional copies keep the single retry and the empty caller address, on
	// a transport bound to their own base.
	client.TransportForBase = func(regionalBase string) http.RoundTripper {
		return oauthRetryTransport{provider: o,
			next: callerTransport{next: boundedTransport{next: o.auth.options.APITransport(regionalBase)}}}
	}
	return client, nil
}

func (o *OAuth) InvalidateAPI(rejected string) {
	identity := o.claims.identity()
	deleteHostedEntries(o.auth.oauth.projects, func(key oauthProjectKey, current *oauthProjectToken) bool {
		return key.identity == identity && current.token == rejected
	})
}

func (o *OAuth) Sandbox(ctx context.Context, id string) (SandboxAccess, error) {
	token, err := o.token(ctx)
	if err != nil {
		return SandboxAccess{}, err
	}
	key := hostedSandboxKey{identity: o.claims.identity(), project: token.project.ID, sandbox: id}
	access, err := o.auth.sandboxes.access(ctx, key, oauthSandboxSource{provider: o})
	if err != nil {
		return SandboxAccess{}, err
	}
	access.ExpiresAt = earlier(access.ExpiresAt, time.Unix(o.claims.Expires, 0))
	if !o.auth.options.Now().Before(access.ExpiresAt) {
		return SandboxAccess{}, invalidBearer()
	}
	return access, nil
}

func (o *OAuth) InvalidateSandbox(id, rejected string) {
	key := hostedSandboxKey{identity: o.claims.identity(), project: o.Project().ID, sandbox: id}
	o.auth.sandboxes.invalidate(key, rejected)
}

func (o *OAuth) ForgetSandbox(id string) { o.auth.sandboxes.forget(id) }

// ExchangeRefusal is the platform's refusal of a connection's credential
// exchange. It wraps the API's error, which it reports as its own.
type ExchangeRefusal struct{ Err error }

func (e *ExchangeRefusal) Error() string { return e.Err.Error() }

func (e *ExchangeRefusal) Unwrap() error { return e.Err }

// refusedForScope reports whether the platform refused an exchange because
// the connection lacks the sandbox access scope. The platform answers that
// refusal, and only that one, with this code and exact message; a reworded
// message falls back to a tool error, never to a misleading step-up.
func refusedForScope(err error) bool {
	var refused *api.APIError
	return errors.As(err, &refused) && refused.Status == http.StatusForbidden &&
		refused.Code == "FORBIDDEN" && refused.Message == InsufficientScopeMessage
}
