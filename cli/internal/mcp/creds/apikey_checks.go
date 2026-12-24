// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	gen "github.com/daytona/clients/cli/gen/api"
)

type checkedKey struct {
	id          string
	project     Project
	permissions []string
	scope       [32]byte
	until       time.Time
}

type keyCheckEntry struct {
	key      checkedKey
	rejected bool
}

type recentlyValidKey struct {
	project Project
	scope   [32]byte
}

type apiKeyChecks struct {
	auth    *Authenticator
	checks  *Cache[[32]byte, keyCheckEntry]
	first   *Cache[[32]byte, bool]
	recent  *Cache[[32]byte, recentlyValidKey]
	budget  lookupBudget
	flights authFlights[checkedKey]
}

func newAPIKeyChecks(a *Authenticator) *apiKeyChecks {
	return &apiKeyChecks{auth: a,
		checks: authCache[[32]byte, keyCheckEntry](a, 10000),
		first:  authCache[[32]byte, bool](a, 10000),
		recent: authCache[[32]byte, recentlyValidKey](a, 100000),
		budget: lookupBudget{buckets: authCache[netip.Prefix, lookupBucket](a, 100000), now: a.options.Now},
	}
}

func validAPIKey(token string) bool {
	prefix := "dtn_"
	if strings.HasPrefix(token, "dtn1_") {
		prefix = "dtn1_"
	}
	if !strings.HasPrefix(token, prefix) || len(token) <= len(prefix) || len(token) > 256 {
		return false
	}
	for _, c := range token {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func (k *apiKeyChecks) check(ctx context.Context, token string, caller netip.Addr) (checkedKey, error) {
	if !validAPIKey(token) {
		return checkedKey{}, invalidBearer()
	}
	if !caller.IsValid() || caller.Zone() != "" {
		return checkedKey{}, callerUnknown()
	}
	hash := sha256.Sum256([]byte(token))
	entry, hit := k.checks.Get(hash)
	k.auth.observe("api_key", hit)
	if hit {
		if entry.rejected {
			return checkedKey{}, invalidBearer()
		}
		return entry.key, nil
	}
	return k.flights.do(ctx, hex.EncodeToString(hash[:]), func(ctx context.Context) (checkedKey, error) {
		if cached, ok := k.checks.Get(hash); ok {
			if cached.rejected {
				return checkedKey{}, invalidBearer()
			}
			return cached.key, nil
		}
		_, recent := k.recent.Get(hash)
		k.auth.observe("recently_valid", recent)
		if !recent {
			release, err := k.budget.acquire(caller)
			if err != nil {
				return checkedKey{}, err
			}
			defer release()
		}
		lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		client := k.auth.apiClient(lookupCtx, token, k.auth.options.APIBase)
		client.HTTP.Transport = callerTransport{caller: caller.Unmap(), next: client.HTTP.Transport}
		response, err := client.Stream(lookupCtx, http.MethodGet, "/api-keys/current", nil, nil, "")
		if err != nil {
			return checkedKey{}, k.failed(hash, err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return checkedKey{}, authUnavailable()
		}
		var wire gen.ProjectApiKeyWithContext
		body, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		if readErr != nil || len(body) > 64<<10 || json.Unmarshal(body, &wire) != nil || wire.Id == uuid.Nil || wire.ProjectId == uuid.Nil ||
			wire.Context.OrgId == uuid.Nil ||
			wire.ProjectPermissions == nil || slices.Contains(wire.ProjectPermissions, "") {
			return checkedKey{}, authUnavailable()
		}
		permissions := slices.Clone(wire.ProjectPermissions)
		slices.Sort(permissions)
		permissions = slices.Compact(permissions)
		scope, err := json.Marshal(permissions)
		if err != nil {
			return checkedKey{}, authUnavailable()
		}
		now := k.auth.options.Now()
		key := checkedKey{id: wire.Id.String(), project: Project{ID: wire.ProjectId.String(), Name: wire.Context.ProjectName, OrgID: wire.Context.OrgId.String()},
			permissions: permissions, scope: sha256.Sum256(scope), until: now.Add(5 * time.Minute)}
		if wire.ExpiresAt != nil {
			key.until = earlier(key.until, *wire.ExpiresAt)
		}
		if !now.Before(key.until) {
			k.recent.Delete(hash)
			k.auth.sandboxes.dropKey(hash)
			return checkedKey{}, invalidBearer()
		}
		if previous, ok := k.recent.Get(hash); !ok || previous.scope != key.scope || previous.project != key.project {
			k.auth.sandboxes.dropKey(hash)
		}
		k.checks.Set(hash, keyCheckEntry{key: key}, key.until)
		k.first.Delete(hash)
		k.recent.Set(hash, recentlyValidKey{scope: key.scope, project: key.project}, now.Add(time.Hour))
		return key, nil
	})
}

func (k *apiKeyChecks) failed(hash [32]byte, err error) error {
	now := k.auth.options.Now()
	switch statusOf(err) {
	case http.StatusUnauthorized:
		ttl := 15 * time.Second
		if _, second := k.first.Get(hash); second {
			ttl = 10 * time.Minute
		}
		k.first.Set(hash, true, now.Add(10*time.Minute))
		k.checks.Set(hash, keyCheckEntry{rejected: true}, now.Add(ttl))
		return invalidBearer()
	case http.StatusTooManyRequests:
		return authLimited(apiRetryAfter(err))
	default:
		return authUnavailable()
	}
}
