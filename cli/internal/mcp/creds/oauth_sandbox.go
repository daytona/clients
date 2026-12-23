// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/daytona/clients/cli/internal/workload"
)

type hostedSandboxKey struct {
	apiKey     [32]byte
	identity   oauthIdentity
	project    string
	sandbox    string
	generation uint64
}

// All retained entries are values, never request providers or contexts. Even
// resolved detail is keyed by identity because it may include private fields.
type hostedSandboxes struct {
	auth           *Authenticator
	tokens         *Cache[hostedSandboxKey, SandboxAccess]
	routes         *Cache[hostedSandboxKey, sandboxRoute]
	catalogs       *Cache[string, *workload.CatalogCache]
	mu             sync.Mutex
	epoch          uint64
	generations    *Cache[string, uint64]
	nextGeneration uint64
	flights        authFlights[SandboxAccess]
}

func newHostedSandboxes(a *Authenticator) *hostedSandboxes {
	return &hostedSandboxes{auth: a,
		tokens:      authCache[hostedSandboxKey, SandboxAccess](a, 10000),
		routes:      authCache[hostedSandboxKey, sandboxRoute](a, 10000),
		generations: authCache[string, uint64](a, 10000),
		catalogs:    authCache[string, *workload.CatalogCache](a, 10000)}
}

type sandboxGrant struct {
	provider APIProvider
	deadline time.Time
	expiry   time.Time
}

type hostedSandboxSource interface {
	prepare(context.Context) (sandboxGrant, error)
}

type apiKeySandboxSource struct{ provider *APIKey }

func (s apiKeySandboxSource) prepare(ctx context.Context) (sandboxGrant, error) {
	if _, err := s.provider.checked(ctx); err != nil {
		return sandboxGrant{}, err
	}
	return sandboxGrant{provider: s.provider}, nil
}

type oauthSandboxSource struct {
	provider *OAuth
}

func (s oauthSandboxSource) prepare(ctx context.Context) (sandboxGrant, error) {
	token, err := s.provider.token(ctx)
	if err != nil {
		return sandboxGrant{}, err
	}
	if token.expires.Sub(s.provider.auth.options.Now()) < 180*time.Second {
		s.provider.InvalidateAPI(token.token)
		token, err = s.provider.token(ctx)
		if err != nil {
			return sandboxGrant{}, err
		}
	}
	deadline := earlier(token.origin.until, time.Unix(s.provider.claims.Expires, 0))
	return sandboxGrant{provider: s.provider, deadline: deadline, expiry: token.expires}, nil
}

func (s *hostedSandboxes) access(ctx context.Context, key hostedSandboxKey, source hostedSandboxSource) (SandboxAccess, error) {
	s.mu.Lock()
	generation, exists := s.generations.Get(key.sandbox)
	if !exists {
		s.nextGeneration++
		generation = s.nextGeneration
	}
	// Each use keeps the generation for ten more minutes, so a sandbox in use
	// keeps its tokens until they near their own expiry.
	s.generations.Set(key.sandbox, generation, s.auth.options.Now().Add(10*time.Minute))
	key.generation = generation
	cached, hit := s.tokens.Get(key)
	epoch := s.epoch
	s.mu.Unlock()
	s.auth.observe("sandbox_token", hit)
	if hit {
		return cached, nil
	}
	encoded, err := json.Marshal([]string{hex.EncodeToString(key.apiKey[:]), key.identity.subject,
		key.identity.client, key.identity.organization, key.project, key.sandbox,
		strconv.FormatUint(generation, 10), strconv.FormatUint(epoch, 10)})
	if err != nil {
		return SandboxAccess{}, authUnavailable()
	}
	return s.flights.do(ctx, string(encoded), func(ctx context.Context) (SandboxAccess, error) {
		if cached, ok := s.tokens.Get(key); ok {
			return cached, nil
		}
		grant, err := source.prepare(ctx)
		if err != nil {
			return SandboxAccess{}, err
		}
		if grant.provider.Project().ID != key.project {
			return SandboxAccess{}, authUnavailable()
		}
		// The existing resolver handles home-first/regional lookup and the
		// least-privilege mint. Its per-identity caches live only for this mint.
		resolver := NewSandboxResolver(grant.provider)
		org := grant.provider.Project().OrgID
		s.mu.Lock()
		catalog, exists := s.catalogs.Get(org)
		if !exists {
			catalog = workload.NewCatalogCache()
			s.catalogs.Set(org, catalog, s.auth.options.Now().Add(10*time.Minute))
		}
		s.mu.Unlock()
		// The adapter's call-local caches use its wall clock; retained caches
		// above and below use the configured clock and never extend on hits.
		resolver.catalogs.Set(org, catalog, time.Now().Add(time.Minute))
		route, routed := s.routes.Get(key)
		if routed {
			resolver.routes.Set(key.sandbox, route, time.Now().Add(time.Minute))
		}
		access, err := resolver.Sandbox(ctx, key.sandbox)
		if err != nil {
			s.catalogs.DeleteIf(org, func(current *workload.CatalogCache) bool { return current == catalog })
			return SandboxAccess{}, err
		}
		now := s.auth.options.Now()
		margin := min(5*time.Minute, access.ExpiresAt.Sub(now)/5)
		until := access.ExpiresAt.Add(-margin)
		if !grant.deadline.IsZero() {
			access.ExpiresAt = earlier(access.ExpiresAt, grant.expiry)
			until = earlier(access.ExpiresAt.Add(-time.Minute), grant.deadline)
			access.ExpiresAt = earlier(access.ExpiresAt, grant.deadline)
		}
		if !now.Before(access.ExpiresAt) || !grant.deadline.IsZero() && !now.Before(grant.deadline) {
			return SandboxAccess{}, invalidBearer()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		currentGeneration, current := s.generations.Get(key.sandbox)
		if epoch == s.epoch && current && generation == currentGeneration {
			s.tokens.Set(key, access, until)
			if route, ok := resolver.routes.Get(key.sandbox); ok && !routed {
				s.routes.Set(key, route, now.Add(10*time.Minute))
			}
		}
		return access, nil
	})
}

func (s *hostedSandboxes) invalidate(key hostedSandboxKey, rejected string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	generation, _ := s.generations.Get(key.sandbox)
	key.generation = generation
	current, ok := s.tokens.Get(key)
	if !ok || current.Token == rejected {
		s.epoch++
		s.tokens.Delete(key)
	}
}

func (s *hostedSandboxes) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Switching this sandbox's generation invalidates its routes, tokens and
	// in-flight mints in O(1). Old entries age out of the bounded LRUs.
	s.generations.Delete(id)
}

func (s *hostedSandboxes) dropKey(hash [32]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch++
	deleteHostedEntries(s.tokens, func(key hostedSandboxKey, _ SandboxAccess) bool { return key.apiKey == hash })
	deleteHostedEntries(s.routes, func(key hostedSandboxKey, _ sandboxRoute) bool { return key.apiKey == hash })
}

func deleteHostedEntries[K comparable, V any](cache *Cache[K, V], matches func(K, V) bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for key, element := range cache.items {
		entry, ok := element.Value.(cacheEntry[K, V])
		if ok && matches(key, entry.value) {
			cache.order.Remove(element)
			delete(cache.items, key)
		}
	}
}
