// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	clitoolbox "github.com/daytona/clients/cli/internal/toolbox"
	"github.com/daytona/clients/cli/internal/workload"
)

// APIProvider is the part of Credentials needed to resolve and mint sandbox access.
type APIProvider interface {
	API(context.Context) (*api.Client, error)
	APIForRegion(context.Context, string) (*api.Client, error)
	InvalidateAPI(string)
	Project() Project
	Kind() Kind
}

type sandboxRoute struct {
	detail gen.Sandbox
	base   string
	url    string
}

type sandboxMintResult struct {
	access    SandboxAccess
	callerErr error
}

// generationalAPI is a provider whose credential can be replaced underneath
// it (the CLI profile, when the profile is signed in again): the client comes
// with the login generation it belongs to, and the provider calls reset on a
// change, before it returns a client of the new generation.
type generationalAPI interface {
	apiGeneration(context.Context) (*api.Client, uint64, error)
	// loginGeneration reads the saved login again and returns its generation.
	loginGeneration() (uint64, error)
}

// SandboxResolver belongs to one credential context; it never shares private
// access between connections. HTTP front ends may retain one per cache identity.
type SandboxResolver struct {
	provider APIProvider
	routes   *Cache[string, sandboxRoute]
	tokens   *Cache[string, SandboxAccess]
	catalogs *Cache[string, *workload.CatalogCache]
	flights  singleflight.Group
	mu       sync.Mutex
	epoch    uint64
	// generation is the provider's login generation the caches belong to.
	generation uint64
	// waiting, when set, runs once a call waits on a mint (tests).
	waiting func()
}

// errLoginChanged ends a call whose provider kept changing login meanwhile.
var errLoginChanged = errors.New("the profile's login changed during the call; run it again")

// reset drops every route, token and catalog obtained under an earlier
// login and keeps mints still in flight from caching their result.
func (s *SandboxResolver) reset(generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation = generation
	s.epoch++
	s.routes.Clear()
	s.tokens.Clear()
	s.catalogs.Clear()
}

// cached returns the cached access for id while generation is still the
// current login generation; reset holds the same lock, so a token of an
// earlier login is never returned once the change was seen.
func (s *SandboxResolver) cached(id string, generation uint64) (SandboxAccess, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.generation {
		return SandboxAccess{}, false
	}
	return s.tokens.Get(id)
}

// api returns the provider's client with its login generation and the cache
// epoch taken while that generation is current.
func (s *SandboxResolver) api(ctx context.Context) (*api.Client, uint64, uint64, error) {
	for range 3 {
		var client *api.Client
		var generation uint64
		var err error
		if g, ok := s.provider.(generationalAPI); ok {
			client, generation, err = g.apiGeneration(ctx)
		} else {
			client, err = s.provider.API(ctx)
		}
		if err != nil {
			return nil, 0, 0, err
		}
		s.mu.Lock()
		current, epoch := generation == s.generation, s.epoch
		s.mu.Unlock()
		if current {
			return client, generation, epoch, nil
		}
	}
	return nil, 0, 0, errLoginChanged
}

func NewSandboxResolver(provider APIProvider) *SandboxResolver {
	return &SandboxResolver{
		provider: provider,
		routes:   NewCache[string, sandboxRoute](10000),
		tokens:   NewCache[string, SandboxAccess](10000),
		catalogs: NewCache[string, *workload.CatalogCache](10000),
	}
}

func (s *SandboxResolver) Sandbox(ctx context.Context, id string) (SandboxAccess, error) {
	if err := ctx.Err(); err != nil {
		return SandboxAccess{}, err
	}
	// Resolve the caller's API credential before consulting derived access.
	client, generation, epoch, err := s.api(ctx)
	if err != nil {
		return SandboxAccess{}, err
	}
	if cached, ok := s.cached(id, generation); ok {
		return cached, nil
	}
	// A mint started under another login is never shared with this call.
	flight := strconv.FormatUint(generation, 10) + "/" + id
	for {
		ch := s.flights.DoChan(flight, func() (any, error) {
			if cached, ok := s.cached(id, generation); ok {
				return sandboxMintResult{access: cached}, nil
			}
			// Requests of one connection share this mint; its error is
			// scrubbed with the initiator's credentials before they see it.
			mintCtx := WithTokenRedaction(ctx, "")
			access, err := s.mint(mintCtx, client, id, epoch)
			return sandboxMintResult{access: access, callerErr: ctx.Err()}, ShareableError(mintCtx, err)
		})
		if s.waiting != nil {
			s.waiting()
		}
		select {
		case <-ctx.Done():
			return SandboxAccess{}, ctx.Err()
		case result := <-ch:
			minted, ok := result.Val.(sandboxMintResult)
			if !ok {
				return SandboxAccess{}, fmt.Errorf("%w: unexpected sandbox access", errAccess)
			}
			// A shared mint uses its initiating caller's context. Its cancellation
			// must not end another caller whose own deadline has not elapsed.
			if result.Err != nil && minted.callerErr != nil && ctx.Err() == nil {
				continue
			}
			if result.Err != nil {
				return SandboxAccess{}, result.Err
			}
			// A mint that the profile's login outlived is not handed out.
			if g, ok := s.provider.(generationalAPI); ok {
				current, err := g.loginGeneration()
				if err != nil {
					return SandboxAccess{}, err
				}
				if current != generation {
					return SandboxAccess{}, errLoginChanged
				}
			}
			return minted.access, nil
		}
	}
}

func (s *SandboxResolver) mint(ctx context.Context, home *api.Client, id string, epoch uint64) (SandboxAccess, error) {
	route, ok := s.routes.Get(id)
	if !ok {
		org := s.provider.Project().OrgID
		catalog, exists := s.catalogs.Get(org)
		if !exists {
			catalog = workload.NewCatalogCache()
			// A catalog of an earlier login is not kept for the next one.
			s.mu.Lock()
			if s.epoch == epoch {
				s.catalogs.Set(org, catalog, time.Now().Add(10*time.Minute))
			}
			s.mu.Unlock()
		}
		resolved, err := workload.ResolveSandboxID(ctx, home, catalog, id)
		if err != nil {
			// A failed resolution drops the catalog; the next call fetches it again.
			s.catalogs.DeleteIf(org, func(current *workload.CatalogCache) bool { return current == catalog })
			return SandboxAccess{}, err
		}
		target, err := clitoolbox.TargetFromDetail(resolved.Detail, resolved.Client.ConfiguredURL)
		if err != nil {
			return SandboxAccess{}, err
		}
		route = sandboxRoute{detail: resolved.Detail, base: resolved.Client.BaseURL, url: target.ToolboxBaseURL}
		s.mu.Lock()
		if s.epoch == epoch {
			s.routes.Set(id, route, time.Now().Add(10*time.Minute))
		}
		s.mu.Unlock()
	}
	client, err := s.provider.APIForRegion(ctx, route.base)
	if err != nil {
		return SandboxAccess{}, err
	}
	// Refresh only when minting, not while an already-minted token is usable.
	if expiry := TokenExpiry(client.Credential); s.provider.Kind() != KindAPIKey && !expiry.IsZero() && time.Until(expiry) < 180*time.Second {
		s.provider.InvalidateAPI(client.Credential)
		client, err = s.provider.APIForRegion(ctx, route.base)
		if err != nil {
			return SandboxAccess{}, err
		}
	}
	request := clitoolbox.AccessTokenRequest{
		Operations: []string{clitoolbox.OperationExec, clitoolbox.OperationFS},
		Ports:      []int32{},
	}
	token, err := clitoolbox.MintAccessToken(ctx, client, id, request)
	if Unauthorized(err) && s.provider.Kind() != KindAPIKey {
		refusal := err
		rejected := client.Credential
		s.provider.InvalidateAPI(rejected)
		client, err = s.provider.APIForRegion(ctx, route.base)
		if err == nil && client.Credential != rejected {
			token, err = clitoolbox.MintAccessToken(ctx, client, id, request)
		} else if err == nil {
			err = refusal
		}
	}
	if err != nil {
		return SandboxAccess{}, err
	}
	now := time.Now()
	expires := token.ExpiresAt
	if expires.IsZero() || !expires.After(now) {
		return SandboxAccess{}, errAccess
	}
	margin := min(5*time.Minute, expires.Sub(now)/5)
	if s.provider.Kind() != KindAPIKey {
		margin = time.Minute
		if exp := TokenExpiry(client.Credential); !exp.IsZero() && exp.Before(expires) {
			expires = exp
		}
		// The sandbox token is not used past the credential that minted it.
		if !expires.After(now) {
			return SandboxAccess{}, errAccess
		}
	}
	access := SandboxAccess{URL: route.url, Token: token.Token, ExpiresAt: expires,
		APIBase: client.BaseURL, Detail: route.detail}
	s.mu.Lock()
	if s.epoch == epoch {
		s.tokens.Set(id, access, expires.Add(-margin))
	}
	s.mu.Unlock()
	return access, nil
}

func (s *SandboxResolver) InvalidateSandbox(id, rejected string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.tokens.Get(id); !ok || current.Token == rejected {
		s.epoch++
		s.tokens.Delete(id)
	}
}

func (s *SandboxResolver) ForgetSandbox(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A completed pre-migration mint must not restore the old route or token.
	// A resolver-wide epoch avoids an unbounded per-sandbox invalidation map;
	// unrelated in-flight mints simply skip warming their cache on this turn.
	s.epoch++
	s.routes.Delete(id)
	s.tokens.Delete(id)
	s.flights.Forget(strconv.FormatUint(s.generation, 10) + "/" + id)
}
